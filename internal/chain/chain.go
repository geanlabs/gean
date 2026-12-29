// Package chain runs a chain: one goroutine owns its importer, fork choice and gossip checks, and has
// others do what takes long.
package chain

import (
	"context"
	"errors"
	"maps"
	"runtime"
	"sync/atomic"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/geanlabs/gean/internal/core/clock"
	"github.com/geanlabs/gean/internal/core/lifecycle"
	"github.com/geanlabs/gean/internal/core/logger"
	"github.com/geanlabs/gean/internal/da"
	"github.com/geanlabs/gean/internal/execution"
	"github.com/geanlabs/gean/internal/forkchoice"
	"github.com/geanlabs/gean/internal/importer"
	"github.com/geanlabs/gean/internal/p2p/validate"
	"github.com/geanlabs/gean/internal/pool"
	"github.com/geanlabs/gean/internal/store"
	"github.com/geanlabs/gean/internal/telemetry"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/transition/rules"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
)

// Engine is the execution client.
type Engine interface {
	NewPayload(context.Context, *izar.NewPayloadRequest) (execution.PayloadStatus, error)
	ForkchoiceUpdated(context.Context, execution.ForkchoiceState, *execution.PayloadAttributes, *[16]byte) (
		execution.PayloadStatus, *execution.PayloadID, error)
	GetPayload(context.Context, execution.PayloadID, types.Slot) (*execution.BuiltPayload, error)
	GetColumns(context.Context, []types.VersionedHash, []types.ColumnIndex) ([]*izar.DataColumnSidecar, error)
	GetBlobs(context.Context, []types.VersionedHash) (blobs [][]byte, proofs []types.KZGProof, err error)
}

// Options is what a chain is made of.
type Options struct {
	Config *types.Config
	// Importer and Store belong to the chain from New on, though anyone may read the store.
	Importer *importer.Importer
	Store    *store.Store
	Engine   Engine
	Clock    clock.Clock
	// GenesisRoot is the genesis validators root.
	GenesisRoot   types.Root
	GenesisTimeMs uint64
	// Sampled has the columns that a block's data has to have, and Custody what peers are told of them.
	Sampled []types.ColumnIndex
	Custody Custody
	// Wanted is called with each block and payload that something from a peer was found to need. It must
	// not wait.
	Wanted func(from peer.ID, missing validate.Missing)
	// Submit has a column that the execution client had checked, taken by the chain and gossiped, like one from a peer.
	Submit func(ctx context.Context, column any) error
	// Telemetry may be nil.
	Telemetry *telemetry.Recorder
}

// Chain is a running chain. Its exported methods may be called from any goroutine, except Receive and
// Missing.
type Chain struct {
	Options

	ctx   context.Context
	calls chan func()
	group lifecycle.Group

	checker *validate.Checker
	columns *da.Tracker
	parked  parking
	votes   map[izar.AttestationData][]types.ValidatorIndex
	// live has the validators that sent a message of the current or the previous epoch.
	live map[types.Epoch]map[types.ValidatorIndex]bool
	// watching is the first epoch all of which this node was up for.
	watching types.Epoch
	pool     *pool.Pool
	blsPool  *pool.BLS
	// blocks and payloads are being imported.
	blocks   map[types.Root]*blockImport
	payloads map[types.Root]*payloadImport
	// timely has the blocks whose payload came in time.
	timely map[types.Root]bool
	// transitions and engine each do one thing at a time, in order.
	transitions, engine queue
	// verifying has a place for each parked message whose signatures are being verified.
	verifying chan struct{}

	// sent is what the execution client was last told, or zero if that has to be repeated.
	sent execution.ForkchoiceState
	view atomic.Pointer[view]
	// custody is changed by the chain's goroutine only.
	custody atomic.Pointer[custody]
	// engineAway is set while the execution client does not answer.
	engineAway atomic.Bool
	states     states
	proposals  proposals
	events     events
	// preparing is set while a state is advanced to the next epoch.
	preparing bool
}

// New returns a chain that Run starts. It stops when ctx is done.
func New(ctx context.Context, o Options) (*Chain, error) {
	c := &Chain{
		Options: o, ctx: ctx, calls: make(chan func()),
		checker:   validate.New(o.Config, o.Importer, rules.Verifiers{BLS: o.Importer.VerifyBLS, XMSS: o.Importer.Verify}),
		columns:   da.NewTracker(),
		parked:    parking{},
		votes:     map[izar.AttestationData][]types.ValidatorIndex{},
		live:      map[types.Epoch]map[types.ValidatorIndex]bool{},
		pool:      pool.New(o.Config),
		blsPool:   pool.NewBLS(o.Config),
		blocks:    map[types.Root]*blockImport{},
		payloads:  map[types.Root]*payloadImport{},
		timely:    map[types.Root]bool{},
		verifying: make(chan struct{}, runtime.GOMAXPROCS(0)),
	}
	c.transitions.chain, c.engine.chain = c, c
	c.custody.Store(&custody{Custody: o.Custody, sampled: o.Sampled})
	if slot := c.CurrentSlot(); slot > 0 {
		c.watching = transition.ComputeEpochAtSlot(o.Config, slot) + 1
	}
	o.Importer.Voted = func(voters []types.ValidatorIndex, slot types.Slot) {
		for _, voter := range voters {
			c.seen(voter, slot)
		}
	}
	c.states.rules = rules.New(o.Config)
	c.proposals.preferences = map[types.ValidatorIndex]PayloadPreference{}
	c.proposals.made = map[types.Root]*Produced{}
	c.proposals.bids = map[bidParent]*versioned.Bid{}
	c.events.subscribers = map[chan any]bool{}
	return c, c.updateView()
}

// Run runs the chain until its context is done, and returns when all its goroutines have.
func (c *Chain) Run() {
	defer c.group.Close()
	timer := c.Clock.NewTimer(c.untilSlotAfter(c.onSlot()))
	defer timer.Stop()
	for {
		select {
		case <-c.ctx.Done():
			return
		case call := <-c.calls:
			call()
		case <-timer.C():
			// A slot that starts while this is under way is due at once.
			timer.Reset(c.untilSlotAfter(c.onSlot()))
		}
	}
}

// post has the chain's goroutine call f, unless the chain stops first.
func (c *Chain) post(f func()) bool {
	select {
	case c.calls <- f:
		return true
	case <-c.ctx.Done():
		return false
	}
}

// Do has the chain's goroutine call f, and returns when it has. An error means that f was not called.
func (c *Chain) Do(ctx context.Context, f func(*validate.Checker)) error {
	done := make(chan struct{})
	select {
	case c.calls <- func() { defer close(done); f(c.checker) }:
		<-done
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-c.ctx.Done():
		return c.ctx.Err()
	}
}

// queue does jobs one after another on another goroutine. Each returns what the chain's goroutine is to
// do with its result.
type queue struct {
	chain *Chain
	busy  bool
	jobs  []func() func()
}

func (q *queue) add(job func() func()) {
	q.jobs = append(q.jobs, job)
	q.next()
}

func (q *queue) next() {
	if q.busy || len(q.jobs) == 0 {
		return
	}
	job := q.jobs[0]
	q.jobs = q.jobs[1:]
	q.busy = true
	q.chain.group.Go(func() {
		finish := job()
		q.chain.post(func() {
			q.busy = false
			finish()
			q.next()
		})
	})
}

func (c *Chain) nowMs() uint64 { return clock.UnixMilli(c.Clock) }

// CurrentSlot returns the slot it is.
func (c *Chain) CurrentSlot() types.Slot {
	now := c.nowMs()
	return types.Slot((now - min(now, c.GenesisTimeMs)) / c.Config.SlotDurationMs)
}

// advance brings the chain's time up to now, which it returns.
func (c *Chain) advance() uint64 {
	now := c.nowMs()
	if err := c.Importer.OnTick(now); err != nil {
		logger.Error(logger.Chain, "advance the clock: %v", err)
	}
	return now
}

// onSlot does what is due at the start of a slot, and returns the time that it took it to be.
func (c *Chain) onSlot() uint64 {
	now := c.advance()
	slot := c.Importer.ForkChoice().CurrentSlot()
	c.checker.Prune()
	store := c.Importer.ForkChoice()
	c.columns.Prune(func(block types.Root, of types.Slot) bool {
		return of+types.Slot(2*c.Config.SlotsPerEpoch) >= slot || c.payloads[block] != nil || store.Contains(block) && !store.PayloadVerified(block)
	})
	c.parked.prune(slot)
	maps.DeleteFunc(c.timely, func(block types.Root, _ bool) bool { return !store.Contains(block) })
	if uint64(slot)%c.Config.SlotsPerEpoch == 0 {
		if finalized, err := c.Importer.State(store.Finalized().Root); err != nil {
			logger.Error(logger.Chain, "read the finalized state: %v", err)
		} else {
			epoch := transition.ComputeEpochAtSlot(c.Config, slot)
			if finalized.Izar != nil {
				c.pool.Prune(epoch, finalized.Izar)
			}
			c.blsPool.Prune(epoch, finalized.AsHeze())
		}
	}
	for root, p := range c.payloads {
		switch {
		case p.block == nil && !store.Contains(root),
			p.block != nil && p.block.applied && p.slot <= transition.ComputeStartSlotAtEpoch(c.Config, store.Finalized().Epoch):
			c.endPayload(root, errors.New("another chain was finalized"))
		case p.failed:
			// The execution client may have been away.
			c.judge(root, p)
		}
	}
	// It may also have restarted.
	c.sent = execution.ForkchoiceState{}
	c.updateHead()
	ahead := time.Duration(c.Config.SlotDurationMs*2/3) * time.Millisecond //nolint:gosec // A slot is short.
	c.after(ahead, func() {
		// This slot may have no block, or a late one.
		c.prepareEpoch(slot + 1)
		c.buildAhead(slot + 1)
	})
	return now
}

// prepareEpoch has the head's state advanced to the epoch that starts with a slot, if one does. On a large network that is
// most of the work to import the epoch's first block, which would otherwise be done too late for that block's votes.
func (c *Chain) prepareEpoch(slot types.Slot) {
	if uint64(slot)%c.Config.SlotsPerEpoch != 0 || c.CurrentSlot() > slot || c.preparing {
		return
	}
	store, epoch := c.Importer.ForkChoice(), transition.ComputeEpochAtSlot(c.Config, slot)
	head := store.Head().Root
	// A node that syncs would do this for many epochs, on heads that soon change.
	if of, _ := store.Slot(head); transition.ComputeEpochAtSlot(c.Config, of)+1 != epoch {
		return
	}
	prepare, err := c.Importer.PrepareEpoch(head, epoch)
	if err != nil {
		logger.Error(logger.Chain, "read the head's state: %v", err)
		return
	}
	if prepare == nil {
		return
	}
	c.preparing = true
	c.group.Go(func() {
		if err := prepare(); err != nil {
			logger.Warn(logger.Chain, "prepare epoch %d: %v", epoch, err)
		}
		c.post(func() {
			c.preparing = false
			// The head may have changed in the meantime.
			c.prepareEpoch(slot)
		})
	})
}

// untilSlotAfter returns how long it is until the first start of a slot after ms, which may be over.
func (c *Chain) untilSlotAfter(ms uint64) time.Duration {
	next := c.GenesisTimeMs
	if ms >= next {
		next += ((ms-next)/c.Config.SlotDurationMs + 1) * c.Config.SlotDurationMs
	}
	return time.UnixMilli(int64(next)).Sub(c.Clock.Now()) //nolint:gosec // It is a time not far from now.
}

// updateHead counts the votes that have come due, and tells the execution client and peers of the head.
func (c *Chain) updateHead() {
	store := c.Importer.ForkChoice()
	for data, voters := range c.votes {
		if data.Slot >= store.CurrentSlot() {
			continue
		}
		if err := c.Importer.OnVotes(&data, voters); err != nil {
			logger.Warn(logger.Chain, "%d votes of slot %d: %v", len(voters), data.Slot, err)
		}
		delete(c.votes, data)
	}
	c.confirm()
	if err := c.updateView(); err != nil {
		logger.Error(logger.Chain, "read the store: %v", err)
	}
	c.tellEngine()
}

// confirm runs the fast confirmation rule, which does so once a slot. It leaves it out if votes may not have come in time:
// after the slot's attestations are due, and while the node syncs. The rule then starts over.
func (c *Chain) confirm() {
	store, rule := c.Importer.ForkChoice(), c.Importer.FastConfirmation()
	slot := store.CurrentSlot()
	head, _ := store.Slot(store.Head().Root)
	if rule.RanIn(slot) || head+types.Slot(c.Config.SlotsPerEpoch) < slot ||
		c.nowMs() >= store.SlotStartMs(slot)+store.AttestationDueMs(slot) {
		return
	}
	if err := rule.Run(); err != nil {
		logger.Warn(logger.Chain, "fast confirmation of slot %d starts over: %v", slot, err)
		return
	}
	safe := rule.Safe()
	of, _ := store.Slot(safe)
	c.events.send(ConfirmedEvent{Slot: of, Root: safe, CurrentSlot: slot})
}

// tellEngine tells the execution client of the head, if that has changed and it has nothing else to do.
func (c *Chain) tellEngine() {
	if c.engine.busy || len(c.engine.jobs) > 0 {
		return
	}
	store := c.Importer.ForkChoice()
	head, ok := store.ExecutionHash(store.Head())
	// The genesis block of Fulu has no payload, and there is nothing to tell until another has.
	if !ok || head == (types.Hash32{}) {
		return
	}
	state := c.forkchoiceState(head)
	if state == c.sent {
		return
	}
	c.sent = state
	c.engine.add(func() func() {
		status, _, err := c.Engine.ForkchoiceUpdated(c.ctx, state, nil, c.sampling())
		return func() {
			c.onHeadStatus(head, status, err)
			// The head may have changed in the meantime.
			c.tellEngine()
		}
	})
}

// forkchoiceState returns what to tell the execution client if head is the last payload.
func (c *Chain) forkchoiceState(head types.Hash32) execution.ForkchoiceState {
	store := c.Importer.ForkChoice()
	// The safe and finalized blocks are only known to be on the payloads that they build on.
	//
	// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/fast-confirmation.md#modified-get_safe_execution_block_hash
	safe, _ := store.ExecutionHash(forkchoice.Node{Root: c.Importer.FastConfirmation().Safe(), Status: forkchoice.Empty})
	finalized, _ := store.ExecutionHash(forkchoice.Node{Root: store.Finalized().Root, Status: forkchoice.Empty})
	slot, _ := store.Slot(store.Head().Root)
	return execution.ForkchoiceState{Head: head, Safe: safe, Finalized: finalized, Slot: slot}
}

// sampling returns the sampled columns as a bitmap.
func (c *Chain) sampling() *[16]byte { return execution.ColumnMask(c.custody.Load().sampled) }

func (c *Chain) onHeadStatus(head types.Hash32, status execution.PayloadStatus, err error) {
	store := c.Importer.ForkChoice()
	c.engineAway.Store(err != nil)
	switch {
	case err != nil:
		logger.Warn(logger.Chain, "tell the execution client the head: %v", err)
	case status.Validity == execution.Valid:
		store.ValidatePayload(head)
	case status.Validity == execution.Invalid:
		logger.Warn(logger.Chain, "head payload %x is invalid: %s", head, status.Reason)
		if err := store.InvalidatePayload(head, status.LatestValidHash); err != nil {
			logger.Error(logger.Chain, "%v", err)
		}
		c.updateHead()
	}
}
