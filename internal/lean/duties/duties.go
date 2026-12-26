// Package duties does at each interval of a slot what is due: it moves the chain on, votes, proposes blocks
// and makes proofs of votes.
package duties

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/geanlabs/gean/internal/core/clock"
	"github.com/geanlabs/gean/internal/core/lifecycle"
	"github.com/geanlabs/gean/internal/core/logger"
	"github.com/geanlabs/gean/internal/lean/chain"
	"github.com/geanlabs/gean/internal/lean/keys"
	"github.com/geanlabs/gean/internal/lean/transition"
	"github.com/geanlabs/gean/internal/lean/types"
)

// The intervals of a slot in which the node has something to do.
const (
	voteInterval  = 1
	proveInterval = 2
	// buildInterval is when to start on the next slot's block, for it to be done when that slot starts.
	buildInterval = 4
)

// Publisher sends to other nodes.
type Publisher interface {
	PublishBlock(ctx context.Context, b *types.SignedBlock) error
	PublishVote(ctx context.Context, v *types.SignedAttestation) error
	PublishProof(ctx context.Context, p *types.SignedAggregatedAttestation) error
}

// Options is all that Duties needs. Every field without a comment is required.
type Options struct {
	Chain     *chain.Chain
	Signer    *keys.Signer
	Publisher Publisher
	Clock     clock.Clock
	Slots     types.SlotClock
	// Validators is how many the network has.
	Validators int
	// NetworkHead returns the slot of the highest head of peers that the chain lacks, or 0.
	NetworkHead func() (types.Slot, error)
	// MaxProofs is how many proofs of votes to put in a block at most. Each takes about a second more to make
	// it, so there are fewer on a machine that is too slow for them.
	MaxProofs int
	// Committees is how the work of making proofs is shared.
	Committees chain.Subnets
	// Subnets are those whose votes the node gets.
	Subnets []uint64
	// Ungated has validators vote and propose while the node syncs.
	Ungated bool
}

// Duties does what is due. Its methods are safe for concurrent use.
type Duties struct {
	Options
	aggregator atomic.Bool
	syncing    atomic.Bool
	gate       gate
	group      lifecycle.Group
	// prove has a slot to make proofs at.
	prove chan types.Slot
	// prover is held by whoever makes a proof. One uses all of the machine, so two at once are both late.
	prover chan struct{}
	// proofs is how many proofs of votes the next block may have. Whoever holds prover may use it.
	proofs  int
	metrics metrics
	// inTime are the voters of the last slot's proofs that came before they counted for the head.
	inTime voters
}

// New returns duties that Run does. An aggregator makes proofs of votes.
func New(o Options, aggregator bool) *Duties {
	d := &Duties{Options: o, prove: make(chan types.Slot, 1), prover: make(chan struct{}, 1), proofs: o.MaxProofs, metrics: newMetrics()}
	d.aggregator.Store(aggregator)
	return d
}

// Aggregator reports whether the node makes proofs of votes.
func (d *Duties) Aggregator() bool { return d.aggregator.Load() }

// SetAggregator has the node make proofs of votes from now on, or stop doing so. It returns what it did before.
func (d *Duties) SetAggregator(on bool) (before bool) { return d.aggregator.Swap(on) }

// Syncing reports whether validators do nothing for now as the node is behind.
func (d *Duties) Syncing() bool { return d.syncing.Load() }

// KeepsVote reports whether the signature of a validator's vote is of use, for a proof.
func (d *Duties) KeepsVote(types.ValidatorIndex) bool { return d.Aggregator() }

// Run does what is due until ctx is done, and returns when all its goroutines have.
func (d *Duties) Run(ctx context.Context) {
	defer d.group.Close()
	d.group.Go(func() { d.proveSlots(ctx) })
	genesis := clock.FromUnixMilli(d.Slots.StartOf(0))
	if !d.sleepUntil(ctx, genesis) {
		return
	}
	for next := uint64(0); ; {
		// The clock may have been set back. What was done is not done again.
		if now := d.Slots.Intervals(clock.UnixMilli(d.Clock)); now >= next {
			d.do(ctx, now)
			next = now + 1
		}
		if !d.sleepUntil(ctx, clock.FromUnixMilli(d.Slots.StartOf(next))) {
			return
		}
	}
}

// sleepUntil reports whether ctx was not done before a time.
func (d *Duties) sleepUntil(ctx context.Context, until time.Time) bool {
	timer := d.Clock.NewTimer(until.Sub(d.Clock.Now()))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C():
		return true
	}
}

// do does what is due at an interval since genesis.
func (d *Duties) do(ctx context.Context, intervals uint64) {
	slot := types.Slot(intervals / types.IntervalsPerSlot)
	if intervals%types.IntervalsPerSlot == buildInterval {
		// From now on they count.
		d.inTime = votersOf(d.Chain.Fresh(), func(s types.Slot) bool { return s == slot })
	}
	if err := d.Chain.Tick(intervals); err != nil {
		logger.Error(logger.Chain, "move on to interval %d: %v", intervals, err)
	}
	switch intervals % types.IntervalsPerSlot {
	case 0:
		d.checkSync(slot)
	case voteInterval:
		if d.mayAct() {
			d.vote(ctx, slot)
		}
		if d.Aggregator() {
			select {
			case d.prove <- slot:
			default: // The last proof is taking that long.
			}
		}
		if slot > 0 {
			d.reportSlot(slot-1, d.inTime)
			d.inTime = nil
		}
		// All that is signed at this slot is.
		d.group.Go(func() {
			if err := d.Signer.Prepare(slot+1, transition.Proposer(slot+1, d.Validators)); err != nil {
				logger.Warn(logger.Validator, "prepare the keys for slot %d: %v", slot+1, err)
			}
		})
	case buildInterval:
		if d.mayAct() && d.proposes(slot+1) {
			d.group.Go(func() { d.propose(ctx, slot+1) })
		}
	}
}

func (d *Duties) mayAct() bool { return d.Ungated || !d.Syncing() }

func (d *Duties) checkSync(slot types.Slot) {
	network, err := d.NetworkHead()
	if err != nil {
		logger.Error(logger.Sync, "look for the heads of peers: %v", err)
		return
	}
	d.syncing.Store(d.gate.update(slot, d.Chain.Status().Head.Slot, network))
}

// proposes reports whether the proposer of a slot is one of the node's validators.
func (d *Duties) proposes(slot types.Slot) bool {
	return d.Signer.Has(transition.Proposer(slot, d.Validators))
}

func (d *Duties) vote(ctx context.Context, slot types.Slot) {
	if len(d.Signer.Validators()) == 0 {
		return
	}
	data, err := d.Chain.Vote(slot)
	if err != nil {
		logger.Error(logger.Validator, "find what to vote for at slot %d: %v", slot, err)
		return
	}
	votes, err := d.Signer.Attest(data)
	if err != nil {
		logger.Error(logger.Validator, "sign votes at slot %d: %v", slot, err)
	}
	for i := range votes {
		v := &votes[i]
		// Gossip does not bring back what the node itself sent.
		if err := d.Chain.AddVote(v, d.KeepsVote(v.ValidatorIndex)); err != nil {
			logger.Error(logger.Validator, "take the vote of validator %d at slot %d: %v", v.ValidatorIndex, slot, err)
			continue
		}
		if err := d.Publisher.PublishVote(ctx, v); err != nil && ctx.Err() == nil {
			logger.Error(logger.Validator, "publish the vote of validator %d at slot %d: %v", v.ValidatorIndex, slot, err)
		}
	}
	logger.Info(logger.Validator, "%d votes at slot %d for block %x of slot %d", len(votes), slot, data.Head.Root[:4], data.Head.Slot)
}

// propose makes the block of a slot that is about to start, and publishes it once it has.
func (d *Duties) propose(ctx context.Context, slot types.Slot) {
	if !d.holdProver(ctx) {
		return
	}
	// The one before may have taken that long, and then others go on without this one.
	if d.Slots.Slot(clock.UnixMilli(d.Clock)) > slot {
		<-d.prover
		logger.Warn(logger.Validator, "no time left to make the block of slot %d", slot)
		return
	}
	start := time.Now()
	b, err := d.build(slot)
	if err == nil {
		d.proofs = d.fit(len(b.Block.Body.Attestations), time.Since(start))
	}
	<-d.prover
	if err != nil {
		d.metrics.failed.Inc()
		logger.Error(logger.Validator, "make the block of slot %d: %v", slot, err)
		return
	}
	took := time.Since(start)
	d.metrics.built.Inc()
	d.metrics.buildTime.Observe(took.Seconds())
	inBlock := voters{}
	for _, a := range b.Block.Body.Attestations {
		inBlock.add(a.AggregationBits)
	}
	d.report(proposed, inBlock)
	if !d.sleepUntil(ctx, clock.FromUnixMilli(d.Slots.StartOf(uint64(slot)*types.IntervalsPerSlot))) {
		return
	}
	if err := d.Chain.AddOwnBlock(b); err != nil {
		logger.Error(logger.Validator, "take the block of slot %d: %v", slot, err)
		return
	}
	if err := d.Publisher.PublishBlock(ctx, b); err != nil {
		if ctx.Err() == nil {
			logger.Error(logger.Validator, "publish the block of slot %d: %v", slot, err)
		}
		return
	}
	logger.Info(logger.Validator, "proposed the block of slot %d by validator %d, with %d votes, made in %s",
		slot, b.Block.ProposerIndex, len(b.Block.Body.Attestations), took.Round(time.Millisecond))
}

// holdProver waits until no proof is being made, and reports whether ctx was not done before. The caller
// takes from d.prover once it is done.
func (d *Duties) holdProver(ctx context.Context) bool {
	select {
	case d.prover <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

// fit returns how many proofs the next block may have, after one with some of them took so long to make. It
// has to be there when others vote.
func (d *Duties) fit(proofs int, took time.Duration) int {
	limit := time.Duration(d.Slots.StartOf(types.IntervalsPerSlot+voteInterval)-d.Slots.StartOf(buildInterval)) * time.Millisecond //nolint:gosec // less than a slot
	switch {
	case took > limit:
		return max(1, d.proofs-1)
	case proofs == d.proofs && took*time.Duration(proofs+1) <= limit*time.Duration(proofs):
		return min(d.MaxProofs, d.proofs+1)
	default:
		return d.proofs
	}
}

func (d *Duties) build(slot types.Slot) (*types.SignedBlock, error) {
	p, err := d.Chain.Propose(slot, d.proofs)
	if err != nil {
		return nil, err
	}
	signature, err := d.Signer.Propose(p.Block.ProposerIndex, slot, p.Root)
	if err != nil {
		return nil, err
	}
	return p.Finish(signature)
}
