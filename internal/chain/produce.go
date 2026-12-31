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
	"github.com/geanlabs/gean/internal/telemetry"
	"github.com/geanlabs/gean/internal/transition/heze"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/transition/rules"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/fulu"
	"github.com/geanlabs/gean/internal/types/gloas"
	hezetypes "github.com/geanlabs/gean/internal/types/heze"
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
	bids map[bidParent]*versioned.Bid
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
	// parent's payload applied too, and is as Heze has it if the block is of Fulu or Gloas.
	before, state *versioned.State
	operations    *transition.Operations
	blsOperations *heze.Operations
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
			if at, _ := store.Slot(parent.Root); c.forkOf(at) == types.Fulu {
				// Those of its payload were in the block, which leaves none for the next.
				p.requests = &izar.ExecutionRequests{}
			}
		}
		fits := c.fits(p.parentRoot)
		p.operations, p.blsOperations, p.selected = c.pool.Operations(fits), c.blsPool.Operations(slot, fits), time.Now()
		p.forkchoice = c.forkchoiceState(types.Hash32{})
	}); err != nil || refusal != nil {
		return nil, errors.Join(err, refusal)
	}

	var err error
	if p.before, err = c.stateAt(ctx, p.parentRoot, slot); err != nil {
		return nil, err
	}
	run := c.Importer.Rules()
	var ok bool
	if p.proposer, ok = run.ProposerAt(p.before, slot); !ok {
		return nil, fmt.Errorf("no proposer for slot %d", slot)
	}
	var withdrawals []izar.Withdrawal
	p.state, withdrawals, err = run.ForProposal(p.before, p.requests, rules.Verifiers{BLS: c.Importer.VerifyBLS, XMSS: c.Importer.Verify})
	if err != nil {
		return nil, err
	}
	p.forkchoice.Head = p.state.LatestBlockHash()
	preference, _ := c.preference(p.proposer)
	if preference.GasLimit == 0 {
		preference.GasLimit = p.before.GasLimit()
	}
	if preference.GasLimit == 0 {
		preference.GasLimit = defaultGasLimit
	}
	mixes, epoch := p.state.RandaoMixes(), transition.ComputeEpochAtSlot(c.Config, slot)
	p.attributes = execution.PayloadAttributes{
		Timestamp:             p.state.GenesisTime() + uint64(slot)*c.Config.SlotDurationMs/1000,
		PrevRandao:            mixes[uint64(epoch)%c.Config.EpochsPerHistoricalVector],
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
	s, err := c.Importer.State(head.Root)
	if err != nil {
		logger.Error(logger.Chain, "read the head's state: %v", err)
		return
	}
	proposer, known := c.Importer.Rules().ProposerAt(s, slot)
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
	Root types.Root
	// Block and Envelope have no signature yet.
	Block *versioned.Block
	// Value is what the payload pays the proposer, in wei.
	Value *big.Int
	// Envelope is nil if the payload is a builder's, who reveals it, or in the block, which is of Fulu.
	Envelope *versioned.Envelope
	Blobs    execution.BlobsBundle
}

// Reveal is what the proposer of a block reveals for randomness. The fork of the block's slot says which one counts.
type Reveal struct {
	BLS  types.BLSSignature
	Izar izar.VRFProof
}

// contents is a block's body before its bid. Exactly one is set.
type contents struct {
	bls  *hezetypes.BeaconBlockBody
	izar *izar.BeaconBlockBody
}

// emptyContents returns contents without operations.
func (c *Chain) emptyContents(p *proposal, reveal *Reveal, graffiti [32]byte) contents {
	if p.before.Izar != nil {
		return contents{izar: &izar.BeaconBlockBody{RandaoReveal: reveal.Izar, Graffiti: graffiti}}
	}
	return contents{bls: &hezetypes.BeaconBlockBody{
		RandaoReveal: reveal.BLS, Graffiti: graffiti, SyncAggregate: heze.NoSyncAggregate(c.Config),
	}}
}

// Produce makes the block of a slot, whose proposer has the given reveal. Its payload is the node's own or that of the best
// bid, by the terms.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/validator.md#block-and-sidecar-proposal
func (c *Chain) Produce(ctx context.Context, slot types.Slot, reveal Reveal, graffiti [32]byte, terms BidTerms) (*Produced, error) {
	p, err := c.propose(ctx, slot)
	if err != nil {
		return nil, err
	}
	measured := &telemetry.Proposal{Slot: slot, Proposer: p.proposer, Parent: p.parentRoot, Selected: p.selected}
	produced, err := c.produce(ctx, p, &reveal, graffiti, terms, measured)
	if err != nil {
		c.Telemetry.Proposed(measured, types.Root{}, err)
		return nil, err
	}
	c.Telemetry.Proposed(measured, produced.Root, nil)
	c.keep(produced)
	return produced, nil
}

// produce makes the block of a proposal, and fills in how packing it went.
func (c *Chain) produce(ctx context.Context, p *proposal, reveal *Reveal, graffiti [32]byte, terms BidTerms,
	measured *telemetry.Proposal) (*Produced, error) {
	built, buildErr := c.build(ctx, p)
	bid := c.bidFor(p, terms)
	if buildErr != nil {
		if bid == nil || ctx.Err() != nil {
			return nil, buildErr
		}
		logger.Warn(logger.Chain, "only a builder has a payload for slot %d: %v", p.slot, buildErr)
	}
	packed := c.emptyContents(p, reveal, graffiti)
	if err := c.pack(p, packed, measured); err != nil {
		return nil, err
	}
	// A block without operations is worth more than none.
	either := func(assemble func(contents) (*Produced, error)) (*Produced, error) {
		produced, err := assemble(packed)
		if err != nil {
			logger.Error(logger.Chain, "a block of slot %d with its operations is invalid: %v", p.slot, err)
			produced, err = assemble(c.emptyContents(p, reveal, graffiti))
		}
		return produced, err
	}
	own := func(body contents) (*Produced, error) { return c.assemble(p, body, built) }
	builders := func(body contents) (*Produced, error) { return c.assembleWithBid(p, body, bid) }
	switch {
	case bid == nil:
		return either(own)
	case built == nil:
		return either(builders)
	}
	first, second := own, builders
	if preferBid(bid, terms, built) {
		first, second = builders, own
	}
	produced, err := either(first)
	if err != nil {
		logger.Error(logger.Chain, "slot %d gets its other payload, of the node and builder %d: %v", p.slot, bid.Message().BuilderIndex, err)
		produced, err = either(second)
	}
	return produced, err
}

// pack fills a block's contents with operations.
func (c *Chain) pack(p *proposal, body contents, measured *telemetry.Proposal) error {
	if body.bls != nil {
		return c.Importer.Rules().Pack(p.state.Heze, p.parentRoot, body.bls, p.blsOperations)
	}
	measured.Started = time.Now()
	measured.Packed, measured.PackErr = transition.Pack(c.Config, p.state.Izar, body.izar, p.operations)
	measured.Finished = time.Now()
	return measured.PackErr
}

// build has the execution client build the payload of a proposal, and waits for it.
func (c *Chain) build(ctx context.Context, p *proposal) (*execution.BuiltPayload, error) {
	started, err := c.startBuild(ctx, p)
	if err != nil {
		return nil, err
	}
	timer := c.Clock.TimerAt(started.started.Add(buildTime))
	defer timer.Stop()
	select {
	case <-timer.C():
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	built, err := c.Engine.GetPayload(ctx, started.id, p.slot)
	if err != nil {
		return nil, fmt.Errorf("get the payload: %w", err)
	}
	return built, nil
}

func (c *Chain) keep(produced *Produced) {
	block := produced.Block.Header()
	c.Telemetry.Built(produced.Root, block.Slot, block.ProposerIndex)
	if produced.Envelope == nil && produced.Block.Fulu == nil {
		return
	}
	c.proposals.mu.Lock()
	defer c.proposals.mu.Unlock()
	maps.DeleteFunc(c.proposals.made, func(_ types.Root, old *Produced) bool { return old.Block.Slot()+1 < block.Slot })
	c.proposals.made[produced.Root] = produced
}

// Made returns what Produce returned for a block of the last slots, or nil. It is nil too if the payload is a builder's.
func (c *Chain) Made(block types.Root) *Produced {
	c.proposals.mu.Lock()
	defer c.proposals.mu.Unlock()
	return c.proposals.made[block]
}

// block returns the block of a proposal, without its state root. It is not of Fulu.
func (p *proposal) block(body contents, bid *versioned.Bid) *versioned.Block {
	requests := p.requests
	if requests == nil {
		requests = &izar.ExecutionRequests{}
	}
	if body.izar != nil {
		full := *body.izar
		full.SignedExecutionPayloadBid, full.ParentExecutionRequests = *bid.Izar, *requests
		return &versioned.Block{Izar: &izar.SignedBeaconBlock{
			Message: izar.BeaconBlock{Slot: p.slot, ProposerIndex: p.proposer, ParentRoot: p.parentRoot, Body: full},
		}}
	}
	full := *body.bls
	full.SignedExecutionPayloadBid, full.ParentExecutionRequests = *bid.BLS, *requests
	block := &hezetypes.BeaconBlock{Slot: p.slot, ProposerIndex: p.proposer, ParentRoot: p.parentRoot, Body: full}
	if s := p.before.Gloas; s != nil {
		return &versioned.Block{Gloas: &gloas.SignedBeaconBlock{Message: *gloas.NewBeaconBlock(block, s.Eth1Data)}}
	}
	return &versioned.Block{Heze: &hezetypes.SignedBeaconBlock{Message: *block}}
}

// finish completes a block, and checks it as peers will. It also returns the block's post state.
func (c *Chain) finish(p *proposal, body contents, bid *versioned.Bid) (*Produced, *versioned.State, error) {
	return c.seal(p, p.block(body, bid))
}

func (c *Chain) seal(p *proposal, block *versioned.Block) (*Produced, *versioned.State, error) {
	var post *versioned.State
	if err := c.Importer.SideBySide(func(verify rules.Verifiers) (err error) {
		post, err = c.states.rules.Seal(p.before, block, verify)
		return err
	}); err != nil {
		return nil, nil, err
	}
	root, err := c.Config.SSZ().HashTreeRoot(block.Message())
	return &Produced{Root: root, Block: block}, post, err
}

// assembleWithBid completes a block whose payload a builder has.
func (c *Chain) assembleWithBid(p *proposal, body contents, bid *versioned.Bid) (*Produced, error) {
	produced, _, err := c.finish(p, body, bid)
	if err != nil {
		return nil, err
	}
	produced.Value = inWei(bid.Message().Value)
	return produced, nil
}

// assemble completes a block around a payload, and checks both as peers will.
func (c *Chain) assemble(p *proposal, body contents, built *execution.BuiltPayload) (*Produced, error) {
	if p.before.Fulu != nil {
		return c.assembleFulu(p, body, built)
	}
	run, fork, payload := c.Importer.Rules(), p.before.Fork(), &built.Payload
	bid, err := run.SelfBuiltBid(fork, izar.ExecutionPayloadBid{
		ParentBlockHash: payload.ParentHash, ParentBlockRoot: p.parentRoot, BlockHash: payload.BlockHash,
		PrevRandao: payload.PrevRandao, FeeRecipient: payload.FeeRecipient, GasLimit: payload.GasLimit,
		Slot: p.slot, BlobKZGCommitments: built.Blobs.Commitments,
	}, &built.Requests)
	if err != nil {
		return nil, err
	}
	produced, post, err := c.finish(p, body, bid)
	if err != nil {
		return nil, err
	}
	message := &izar.ExecutionPayloadEnvelope{
		Payload: *payload, ExecutionRequests: built.Requests, BuilderIndex: transition.BuilderIndexSelfBuild,
		ParentBeaconBlockRoot: p.parentRoot, BeaconBlockRoot: produced.Root,
	}
	envelope, err := versioned.UnsignedEnvelope(fork, message)
	if err != nil {
		return nil, err
	}
	if err := run.CheckEnvelope(post, envelope, nil); err != nil {
		return nil, fmt.Errorf("payload: %w", err)
	}
	if err := c.checkHash(message); err != nil {
		return nil, err
	}
	produced.Value, produced.Envelope, produced.Blobs = built.Value, envelope, built.Blobs
	return produced, nil
}

// assembleFulu is assemble for a block that has its payload in it.
func (c *Chain) assembleFulu(p *proposal, body contents, built *execution.BuiltPayload) (*Produced, error) {
	block := &hezetypes.BeaconBlock{Slot: p.slot, ProposerIndex: p.proposer, ParentRoot: p.parentRoot, Body: *body.bls}
	signed := &fulu.SignedBeaconBlock{
		Message: *fulu.NewBeaconBlock(block, p.before.Fulu.Eth1Data, &built.Payload, &built.Requests, built.Blobs.Commitments),
	}
	produced, _, err := c.seal(p, &versioned.Block{Fulu: signed})
	if err != nil {
		return nil, err
	}
	if err := c.checkHash(&izar.ExecutionPayloadEnvelope{
		Payload: built.Payload, ExecutionRequests: built.Requests, ParentBeaconBlockRoot: p.parentRoot,
	}); err != nil {
		return nil, err
	}
	produced.Value, produced.Blobs = built.Value, built.Blobs
	return produced, nil
}

func (c *Chain) checkHash(envelope *izar.ExecutionPayloadEnvelope) error {
	hash, err := execution.BlockHash(c.Config, envelope)
	if err == nil && hash != envelope.Payload.BlockHash {
		err = fmt.Errorf("the execution client says the payload's hash is %x, not %x", envelope.Payload.BlockHash, hash)
	}
	return err
}

func (c *Chain) forkOf(slot types.Slot) types.Fork {
	return c.Config.ForkAt(transition.ComputeEpochAtSlot(c.Config, slot))
}
