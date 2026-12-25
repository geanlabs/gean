package chain

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"reflect"
	"sync"
	"time"

	"github.com/geanlabs/gean/internal/core/logger"
	"github.com/geanlabs/gean/internal/execution"
	"github.com/geanlabs/gean/internal/p2p/validate"
	"github.com/geanlabs/gean/internal/state"
	"github.com/geanlabs/gean/internal/telemetry"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
)

const (
	// buildTime is how long the execution client gets to fill a payload. It starts with an empty one.
	buildTime = 500 * time.Millisecond
	// defaultGasLimit is for a proposer without a preference whose parent has no gas limit either.
	defaultGasLimit = 60_000_000
)

// ErrCannotPropose is of a proposal that the chain, as it stands, has no place for.
var ErrCannotPropose = errors.New("cannot propose")

// ErrOptimistic is of a duty that would sign for payloads the execution client has yet to judge.
var ErrOptimistic = errors.New("the execution client has yet to judge the chain's payloads")

// PayloadPreference is what a proposer wants of its payloads.
type PayloadPreference struct {
	FeeRecipient types.ExecutionAddress
	// GasLimit is what to move the gas limit towards, or zero to leave it as it is.
	GasLimit uint64
}

// proposals is what blocks of this node are made with.
type proposals struct {
	mu          sync.Mutex
	preferences map[types.ValidatorIndex]PayloadPreference

	// building is held while the execution client is asked for a payload.
	building sync.Mutex
	// last is the payload that the execution client was last asked for.
	last *build
	// made has what was made for the last slots with payloads of this node, by block. Its lock is mu.
	made map[types.Root]*Produced
	// bids has the best bid of a builder for each slot and parent. Its lock is mu.
	bids map[bidParent]*izar.SignedExecutionPayloadBid
}

// build is a payload in the making.
type build struct {
	parent     types.Hash32
	attributes execution.PayloadAttributes
	id         execution.PayloadID
	started    time.Time
}

// Prefer sets what the validators of this node want of their payloads. The node starts to build those
// before their slot.
func (c *Chain) Prefer(preferences map[types.ValidatorIndex]PayloadPreference) {
	p := &c.proposals
	p.mu.Lock()
	defer p.mu.Unlock()
	for proposer, preference := range preferences {
		if preference.GasLimit == 0 {
			// The message that has only the fee recipient may come after the one with both.
			preference.GasLimit = p.preferences[proposer].GasLimit
		}
		p.preferences[proposer] = preference
	}
}

func (c *Chain) preference(proposer types.ValidatorIndex) (PayloadPreference, bool) {
	c.proposals.mu.Lock()
	defer c.proposals.mu.Unlock()
	preference, ok := c.proposals.preferences[proposer]
	return preference, ok
}

// proposal is all that decides a payload.
type proposal struct {
	slot       types.Slot
	proposer   types.ValidatorIndex
	parentRoot types.Root
	// requests are of the parent's payload, or nil if the block does not build on it.
	requests *izar.ExecutionRequests
	// before is the state that the block is applied to, and must not be changed. The other one has the
	// parent's payload applied too.
	before, state *izar.BeaconState
	operations    *transition.Operations
	selected      time.Time
	forkchoice    execution.ForkchoiceState
	attributes    execution.PayloadAttributes
}

// propose finds what a block of a slot builds on.
func (c *Chain) propose(ctx context.Context, slot types.Slot) (*proposal, error) {
	p := &proposal{slot: slot}
	var refusal error
	if err := c.Do(ctx, func(*validate.Checker) {
		c.advance()
		c.updateHead()
		store := c.Importer.ForkChoice()
		if current := store.CurrentSlot(); slot < current || slot > current+1 {
			refusal = fmt.Errorf("%w: slot %d at slot %d", ErrCannotPropose, slot, current)
			return
		}
		parent := store.ProposerHead(store.Head(), slot)
		if parentSlot, _ := store.Slot(parent.Root); parentSlot >= slot {
			refusal = fmt.Errorf("%w: the head is of slot %d already", ErrCannotPropose, parentSlot)
			return
		}
		if store.Optimistic(parent) {
			refusal = ErrOptimistic
			return
		}
		p.parentRoot = parent.Root
		if store.ShouldBuildOnFull(parent, slot) {
			p.requests = c.Importer.ExecutionRequests(parent.Root)
		}
		p.operations, p.selected = c.pool.Operations(), time.Now()
		p.forkchoice = c.forkchoiceState(types.Hash32{})
	}); err != nil || refusal != nil {
		return nil, errors.Join(err, refusal)
	}

	var err error
	if p.before, err = versioned.IzarState(c.stateAt(ctx, p.parentRoot, slot)); err != nil {
		return nil, err
	}
	var ok bool
	if p.proposer, ok = transition.ProposerAt(c.Config, p.before, slot); !ok {
		return nil, fmt.Errorf("no proposer for slot %d", slot)
	}
	p.state = state.Copy(p.before)
	withdrawals := p.state.PayloadExpectedWithdrawals
	if p.requests != nil {
		if withdrawals, err = transition.ApplyParentPayload(c.Config, p.state, p.requests); err != nil {
			return nil, err
		}
	}
	p.forkchoice.Head = p.state.LatestBlockHash
	preference, _ := c.preference(p.proposer)
	if preference.GasLimit == 0 {
		preference.GasLimit = p.state.LatestExecutionPayloadBid.GasLimit
	}
	if preference.GasLimit == 0 {
		preference.GasLimit = defaultGasLimit
	}
	p.attributes = execution.PayloadAttributes{
		Timestamp:             p.state.GenesisTime + uint64(slot)*c.Config.SlotDurationMs/1000,
		PrevRandao:            transition.GetRandaoMix(c.Config, p.state, transition.ComputeEpochAtSlot(c.Config, slot)),
		SuggestedFeeRecipient: preference.FeeRecipient, Withdrawals: withdrawals, ParentBeaconBlockRoot: p.parentRoot,
		SlotNumber: slot, TargetGasLimit: preference.GasLimit,
	}
	return p, nil
}

// startBuild has the execution client build the payload of a proposal, unless it already does.
func (c *Chain) startBuild(ctx context.Context, p *proposal) (*build, error) {
	c.proposals.building.Lock()
	defer c.proposals.building.Unlock()
	if last := c.proposals.last; last != nil && last.parent == p.forkchoice.Head && reflect.DeepEqual(last.attributes, p.attributes) {
		return last, nil
	}
	status, id, err := c.Engine.ForkchoiceUpdated(ctx, p.forkchoice, &p.attributes, c.sampling())
	if err != nil {
		return nil, fmt.Errorf("start a payload: %w", err)
	}
	if id == nil {
		return nil, fmt.Errorf("the execution client started no payload on %x: %s", p.forkchoice.Head, status.Reason)
	}
	c.proposals.last = &build{p.forkchoice.Head, p.attributes, *id, c.Clock.Now()}
	return c.proposals.last, nil
}

// buildAhead starts the payload of a slot if its proposer is one of this node's.
func (c *Chain) buildAhead(slot types.Slot) {
	head := c.Importer.ForkChoice().Head()
	s, err := versioned.IzarState(c.Importer.State(head.Root))
	if err != nil {
		logger.Error(logger.Chain, "read the head's state: %v", err)
		return
	}
	proposer, known := transition.ProposerAt(c.Config, s, slot)
	if _, ours := c.preference(proposer); !known || !ours {
		return
	}
	c.group.Go(func() {
		p, err := c.propose(c.ctx, slot)
		if err == nil {
			_, err = c.startBuild(c.ctx, p)
		}
		if err != nil && c.ctx.Err() == nil {
			logger.Warn(logger.Chain, "start the payload of slot %d early: %v", slot, err)
		}
	})
}

// Produced is a block for its proposer to sign, and the payload to reveal after it.
type Produced struct {
	Root  types.Root
	Block *izar.BeaconBlock
	// Value is what the payload pays the proposer, in wei.
	Value *big.Int
	// Envelope is nil if the payload is a builder's, who reveals it.
	Envelope *izar.ExecutionPayloadEnvelope
	Blobs    execution.BlobsBundle
}

// Produce makes the block of a slot, whose proposer has the given reveal. Its payload is the node's own or that of the best
// bid, by the terms.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/validator.md#block-and-sidecar-proposal
func (c *Chain) Produce(ctx context.Context, slot types.Slot, reveal izar.VRFProof, graffiti [32]byte, terms BidTerms) (*Produced, error) {
	p, err := c.propose(ctx, slot)
	if err != nil {
		return nil, err
	}
	measured := &telemetry.Proposal{Slot: slot, Proposer: p.proposer, Parent: p.parentRoot, Selected: p.selected}
	produced, err := c.produce(ctx, p, reveal, graffiti, terms, measured)
	if err != nil {
		c.Telemetry.Proposed(measured, types.Root{}, err)
		return nil, err
	}
	c.Telemetry.Proposed(measured, produced.Root, nil)
	c.keep(produced)
	return produced, nil
}

// produce makes the block of a proposal, and fills in how packing it went.
func (c *Chain) produce(ctx context.Context, p *proposal, reveal izar.VRFProof, graffiti [32]byte, terms BidTerms,
	measured *telemetry.Proposal) (*Produced, error) {
	built, buildErr := c.build(ctx, p)
	bid := c.bidFor(p, terms)
	if buildErr != nil {
		if bid == nil || ctx.Err() != nil {
			return nil, buildErr
		}
		logger.Warn(logger.Chain, "only a builder has a payload for slot %d: %v", p.slot, buildErr)
	}
	body := izar.BeaconBlockBody{RandaoReveal: reveal, Graffiti: graffiti}
	measured.Started = time.Now()
	measured.Packed, measured.PackErr = transition.Pack(c.Config, p.state, &body, p.operations)
	measured.Finished = time.Now()
	if measured.PackErr != nil {
		return nil, measured.PackErr
	}
	own := func(body izar.BeaconBlockBody) (*Produced, error) { return c.assemble(p, body, built) }
	builders := func(body izar.BeaconBlockBody) (*Produced, error) { return c.assembleWithBid(p, body, bid) }
	switch {
	case bid == nil:
		return c.assembleAnyway(p, body, own)
	case built == nil:
		return c.assembleAnyway(p, body, builders)
	}
	first, second := own, builders
	if preferBid(bid, terms, built) {
		first, second = builders, own
	}
	produced, err := c.assembleAnyway(p, body, first)
	if err != nil {
		logger.Error(logger.Chain, "slot %d gets its other payload, of the node and builder %d: %v", p.slot, bid.Message.BuilderIndex, err)
		produced, err = c.assembleAnyway(p, body, second)
	}
	return produced, err
}

// build has the execution client build the payload of a proposal, and waits for it.
func (c *Chain) build(ctx context.Context, p *proposal) (*execution.BuiltPayload, error) {
	started, err := c.startBuild(ctx, p)
	if err != nil {
		return nil, err
	}
	timer := c.Clock.NewTimer(started.started.Add(buildTime).Sub(c.Clock.Now()))
	defer timer.Stop()
	select {
	case <-timer.C():
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	built, err := c.Engine.GetPayload(ctx, started.id)
	if err != nil {
		return nil, fmt.Errorf("get the payload: %w", err)
	}
	return built, nil
}

// assembleAnyway completes a block, without its operations if they make it invalid.
func (c *Chain) assembleAnyway(p *proposal, body izar.BeaconBlockBody, assemble func(izar.BeaconBlockBody) (*Produced, error)) (*Produced, error) {
	produced, err := assemble(body)
	if err != nil && len(body.ProposerSlashings)+len(body.AttesterSlashings)+len(body.Attestations) > 0 {
		// A block without operations is worth more than none.
		logger.Error(logger.Chain, "a block of slot %d with its operations is invalid: %v", p.slot, err)
		produced, err = assemble(izar.BeaconBlockBody{RandaoReveal: body.RandaoReveal, Graffiti: body.Graffiti})
	}
	return produced, err
}

func (c *Chain) keep(produced *Produced) {
	c.Telemetry.Built(produced.Root, produced.Block.Slot, produced.Block.ProposerIndex)
	if produced.Envelope == nil {
		return
	}
	c.proposals.mu.Lock()
	defer c.proposals.mu.Unlock()
	maps.DeleteFunc(c.proposals.made, func(_ types.Root, old *Produced) bool { return old.Block.Slot+1 < produced.Block.Slot })
	c.proposals.made[produced.Root] = produced
}

// Made returns what Produce returned for a block of the last slots, or nil. It is nil too if the payload is a builder's.
func (c *Chain) Made(block types.Root) *Produced {
	c.proposals.mu.Lock()
	defer c.proposals.mu.Unlock()
	return c.proposals.made[block]
}

// finish completes a block that has its bid, and checks it as peers will. It also returns the block's post state.
func (c *Chain) finish(p *proposal, body izar.BeaconBlockBody) (*Produced, *izar.BeaconState, error) {
	if p.requests != nil {
		body.ParentExecutionRequests = *p.requests
	}
	block := &izar.BeaconBlock{Slot: p.slot, ProposerIndex: p.proposer, ParentRoot: p.parentRoot, Body: body}
	post := state.Copy(p.before)
	if err := c.Importer.SideBySide(func(verify transition.SignatureVerifier) error {
		return transition.ProcessBlock(c.Config, post, block, verify)
	}); err != nil {
		return nil, nil, err
	}
	var err error
	if block.StateRoot, err = c.states.rules.Root(&versioned.State{Izar: post}); err != nil {
		return nil, nil, err
	}
	root, err := c.Config.SSZ().HashTreeRoot(block)
	return &Produced{Root: root, Block: block}, post, err
}

// assembleWithBid completes a block whose payload a builder has.
func (c *Chain) assembleWithBid(p *proposal, body izar.BeaconBlockBody, bid *izar.SignedExecutionPayloadBid) (*Produced, error) {
	body.SignedExecutionPayloadBid = *bid
	produced, _, err := c.finish(p, body)
	if err != nil {
		return nil, err
	}
	produced.Value = inWei(bid.Message.Value)
	return produced, nil
}

// assemble completes a block around a payload, and checks both as peers will.
func (c *Chain) assemble(p *proposal, body izar.BeaconBlockBody, built *execution.BuiltPayload) (*Produced, error) {
	requestsRoot, err := c.Config.SSZ().HashTreeRoot(&built.Requests)
	if err != nil {
		return nil, err
	}
	payload := &built.Payload
	body.SignedExecutionPayloadBid.Message = izar.ExecutionPayloadBid{
		ParentBlockHash: payload.ParentHash, ParentBlockRoot: p.parentRoot, BlockHash: payload.BlockHash,
		PrevRandao: payload.PrevRandao, FeeRecipient: payload.FeeRecipient, GasLimit: payload.GasLimit,
		BuilderIndex: transition.BuilderIndexSelfBuild, Slot: p.slot, BlobKZGCommitments: built.Blobs.Commitments,
		ExecutionRequestsRoot: requestsRoot,
	}
	produced, post, err := c.finish(p, body)
	if err != nil {
		return nil, err
	}
	envelope := &izar.ExecutionPayloadEnvelope{
		Payload: *payload, ExecutionRequests: built.Requests, BuilderIndex: transition.BuilderIndexSelfBuild,
		ParentBeaconBlockRoot: p.parentRoot, BeaconBlockRoot: produced.Root,
	}
	if err := transition.CheckExecutionPayloadEnvelope(c.Config, post, envelope); err != nil {
		return nil, fmt.Errorf("payload: %w", err)
	}
	hash, err := execution.BlockHash(c.Config, envelope)
	if err != nil {
		return nil, err
	}
	if hash != payload.BlockHash {
		return nil, fmt.Errorf("the execution client says the payload's hash is %x, not %x", payload.BlockHash, hash)
	}
	produced.Value, produced.Envelope, produced.Blobs = built.Value, envelope, built.Blobs
	return produced, nil
}
