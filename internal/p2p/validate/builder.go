package validate

import (
	"errors"
	"fmt"
	"slices"

	"github.com/geanlabs/gean/internal/transition/heze"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
)

// ExecutionPayloadBid checks a message of the execution_payload_bid topic.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/p2p-interface.md#new-execution_payload_bid
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/p2p-interface.md#modified-execution_payload_bid
func (c *Checker) ExecutionPayloadBid(signed *versioned.Bid, nowMs uint64) (*Pending, error) {
	bid := signed.Message()
	store := c.chain.ForkChoice()
	parentKey := bidParent{bid.Slot, bid.ParentBlockHash, bid.ParentBlockRoot}
	countKey := builderBids{parentKey, bid.BuilderIndex}
	if err := c.beatsBest(parentKey, bid.Value); err != nil {
		return nil, err
	}
	if !c.within(bid.Slot, 1, nowMs) && (bid.Slot == 0 || !c.within(bid.Slot-1, 1, nowMs)) {
		return nil, fmt.Errorf("bid for slot %d is not for the current or the next one", bid.Slot)
	}
	if nowMs+c.config.SlotDurationMs < store.SlotStartMs(bid.Slot)+store.DueMs(c.config.PayloadAttestationDueBPS) {
		return nil, errors.New("bid came before the payload attestations it should follow")
	}
	epoch := transition.ComputeEpochAtSlot(c.config, bid.Slot)
	switch {
	case (c.config.ForkAt(epoch) == types.Izar) != (signed.Izar != nil):
		return nil, reject("bid for slot %d is of another fork", bid.Slot)
	case bid.ExecutionPayment != 0:
		return nil, reject("bid has an execution payment")
	case bid.BlockHash == bid.ParentBlockHash:
		return nil, reject("bid's block hash is its parent's")
	case uint64(len(bid.BlobKZGCommitments)) > c.config.GetBlobParameters(epoch).MaxBlobsPerBlock:
		return nil, reject("bid has %d blobs, over the limit", len(bid.BlobKZGCommitments))
	}
	// Unlike for other messages, an invalid block is no reason to reject.
	if c.chain.Invalid(bid.ParentBlockRoot) {
		return nil, fmt.Errorf("bid's parent %x is invalid", bid.ParentBlockRoot)
	}
	parent, err := c.block(bid.ParentBlockRoot)
	if err != nil {
		return nil, err
	}
	parentEpoch := transition.ComputeEpochAtSlot(c.config, parent.Slot())
	if slot, _ := store.Slot(bid.ParentBlockRoot); bid.Slot <= slot {
		return nil, reject("bid for slot %d on a block of slot %d", bid.Slot, slot)
	}
	if epoch > parentEpoch+types.Epoch(c.config.MinSeedLookahead) {
		return nil, errors.New("bid's parent is too old to know the proposer")
	}
	if !store.BidFitsHead(bid) {
		return nil, errors.New("bid does not build on the head")
	}
	if err := c.checkPreferences(bid, parent, epoch); err != nil {
		return nil, err
	}
	if bid.PrevRandao != parent.RandaoMixes()[uint64(parentEpoch)%c.config.EpochsPerHistoricalVector] {
		return nil, reject("bid's prev_randao is not the parent's mix")
	}
	// Few blocks get here, as the bid fits the head. Within an epoch no slot changes a builder.
	s, err := c.chain.EpochState(bid.ParentBlockRoot, epoch)
	if err != nil {
		return nil, err
	}
	if err := c.rules.CheckBuilder(s, bid.BuilderIndex); err != nil {
		return nil, rejection{err}
	}
	limit, err := c.rules.BuilderBidLimit(s, bid.BuilderIndex)
	if err != nil {
		return nil, err
	}
	if c.bidCounts[countKey] >= limit {
		return nil, fmt.Errorf("builder %d has made its %d bids", bid.BuilderIndex, limit)
	}
	covered, err := c.rules.CanBuilderCoverBid(s, bid.BuilderIndex, bid.Value)
	if err != nil {
		return nil, err
	}
	if !covered {
		return nil, fmt.Errorf("builder %d cannot cover its bid of %d", bid.BuilderIndex, bid.Value)
	}
	if requests := c.chain.ExecutionRequests(bid.ParentBlockRoot); requests != nil && parent.Fulu == nil &&
		bid.ParentBlockHash == parent.LatestBid().BlockHash {
		if slices.ContainsFunc(requests.BuilderExits, func(r izar.BuilderExitRequest) bool {
			return c.rules.NamesBuilder(s, &r, bid.BuilderIndex)
		}) {
			return nil, fmt.Errorf("builder %d may exit", bid.BuilderIndex)
		}
	}
	return &Pending{
		Verify: func() error { return c.rules.VerifyBid(s, signed, c.verify) },
		Accept: func() error {
			if err := c.beatsBest(parentKey, bid.Value); err != nil {
				return err
			}
			c.bestBids[parentKey] = bid.Value
			c.bidCounts[countKey]++
			return nil
		},
	}, nil
}

func (c *Checker) beatsBest(parent bidParent, value types.Gwei) error {
	if best, ok := c.bestBids[parent]; ok && value <= best {
		return fmt.Errorf("bid of %d does not beat %d", value, best)
	}
	return nil
}

// checkPreferences checks a bid against what the slot's proposer asked for.
func (c *Checker) checkPreferences(bid *izar.ExecutionPayloadBid, parent *versioned.State, epoch types.Epoch) error {
	dependent, _ := c.chain.ForkChoice().DependentRoot(bid.ParentBlockRoot, epoch)
	signed := c.preferences[preferencesKey{bid.Slot, dependent}]
	if signed == nil {
		return fmt.Errorf("no preferences for slot %d", bid.Slot)
	}
	preferences := signed.Message()
	if bid.FeeRecipient != preferences.FeeRecipient {
		return fmt.Errorf("bid pays %x, not %x", bid.FeeRecipient, preferences.FeeRecipient)
	}
	parentLimit, err := c.parentGasLimit(bid, parent)
	if err != nil {
		return err
	}
	// This is the spec's is_gas_limit_target_compatible: the limit moves toward the target as far as
	// one block may.
	change := maxGasLimitChange(parentLimit)
	if want := min(max(preferences.TargetGasLimit, parentLimit-change), parentLimit+change); bid.GasLimit != want {
		return fmt.Errorf("bid has gas limit %d, want %d", bid.GasLimit, want)
	}
	return nil
}

// parentGasLimit returns the gas limit of the payload that a bid builds on, which has to be verified. A bid that fits the
// head builds on the payload of its parent block, whose post state is given, or on the last one before it.
func (c *Checker) parentGasLimit(bid *izar.ExecutionPayloadBid, parent *versioned.State) (uint64, error) {
	store, root, s := c.chain.ForkChoice(), bid.ParentBlockRoot, parent
	if own := s.LatestBid(); own != nil && own.BlockHash != bid.ParentBlockHash {
		var ok bool
		if root, ok = store.PayloadParent(root); !ok {
			return 0, fmt.Errorf("bid builds on payload %x, which is older than the finalized block", bid.ParentBlockHash)
		}
		var err error
		if s, err = c.chain.State(root); err != nil {
			return 0, err
		}
	}
	// A state of Fulu has no bid. The spec does not count the payloads of its blocks here.
	if own := s.LatestBid(); own == nil || own.BlockHash != bid.ParentBlockHash || !store.PayloadVerified(root) {
		return 0, fmt.Errorf("bid builds on payload %x, which is not verified", bid.ParentBlockHash)
	}
	return s.GasLimit(), nil
}

// KnownPreferences returns the preferences that were accepted for a slot and later ones.
func (c *Checker) KnownPreferences(from types.Slot) (all []*versioned.Preferences) {
	for key, signed := range c.preferences {
		if key.slot >= from {
			all = append(all, signed)
		}
	}
	return all
}

// ProposerPreferences checks a message of the proposer_preferences topic.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/p2p-interface.md#new-proposer_preferences
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/p2p-interface.md#modified-proposer_preferences
func (c *Checker) ProposerPreferences(signed *versioned.Preferences, nowMs uint64) (*Pending, error) {
	preferences := signed.Message()
	slot, dependent := preferences.ProposalSlot, preferences.DependentRoot
	store := c.chain.ForkChoice()
	key := preferencesKey{slot, dependent}
	if c.preferences[key] != nil {
		return nil, ErrSeen
	}
	epoch := transition.ComputeEpochAtSlot(c.config, slot)
	known := transition.ComputeShufflingLookaheadStartSlot(c.config, epoch)
	switch {
	case !c.hasStarted(known, nowMs):
		return nil, fmt.Errorf("proposer of slot %d is not known yet", slot)
	case nowMs > store.SlotStartMs(slot)+c.config.MaximumGossipClockDisparity:
		return nil, fmt.Errorf("slot %d has started", slot)
	case signed.Izar != nil && (c.config.ForkAt(epoch) != types.Izar || epoch > 0 && c.config.ForkAt(epoch-1) != types.Izar):
		return nil, fmt.Errorf("epoch %d is not after the upgrade", epoch)
	case signed.Izar == nil && (c.config.ForkAt(epoch) < types.Gloas || c.config.ForkAt(epoch) == types.Izar):
		return nil, fmt.Errorf("epoch %d has no preferences signed with BLS", epoch)
	}
	at, ok := store.Slot(dependent)
	if !ok {
		return nil, fmt.Errorf("dependent block %x is not known", dependent)
	}
	dependentSlot := transition.ComputeShufflingDependentSlot(c.config, epoch)
	if at > dependentSlot {
		return nil, reject("dependent block of slot %d is after slot %d", at, dependentSlot)
	}
	// This also keeps the blocks that a state is advanced for to a few.
	if !store.CouldBeDependentRoot(dependent, dependentSlot) {
		return nil, fmt.Errorf("no chain has %x as its dependent block", dependent)
	}
	s, err := c.chain.EpochState(dependent, transition.ComputeEpochAtSlot(c.config, known))
	if err != nil {
		return nil, err
	}
	if want, ok := c.rules.ProposerAt(s, slot); !ok || preferences.ValidatorIndex != want {
		return nil, reject("validator %d does not propose at slot %d", preferences.ValidatorIndex, slot)
	}
	return &Pending{
		Verify: func() error {
			if signed.Izar != nil {
				return transition.VerifyProposerPreferencesSignature(c.config, s.Izar, signed.Izar, c.verify.XMSS)
			}
			return heze.VerifyProposerPreferencesSignature(c.config, s.AsHeze(), signed.BLS, c.verify.BLS)
		},
		Accept: func() error {
			if c.preferences[key] != nil {
				return ErrSeen
			}
			c.preferences[key] = signed
			return nil
		},
	}, nil
}
