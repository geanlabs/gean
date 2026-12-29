// Package rules applies the rules of whichever fork a state is of, and takes states from one fork to the next.
package rules

import (
	"errors"
	"fmt"
	"slices"
	"sync"
	"weak"

	"github.com/geanlabs/gean/internal/core/crypto/xmss"
	"github.com/geanlabs/gean/internal/state"
	"github.com/geanlabs/gean/internal/transition"
	"github.com/geanlabs/gean/internal/transition/fulu"
	"github.com/geanlabs/gean/internal/transition/gloas"
	"github.com/geanlabs/gean/internal/transition/heze"
	"github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	gloastypes "github.com/geanlabs/gean/internal/types/gloas"
	hezetypes "github.com/geanlabs/gean/internal/types/heze"
	izartypes "github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
)

// Verifiers check the signatures of each kind.
type Verifiers struct {
	BLS  heze.SignatureVerifier // up to Izar
	XMSS izar.SignatureVerifier
}

// Trusting takes the signatures of what was verified before.
var Trusting = Verifiers{
	BLS:  func([]types.BLSPubkey, types.Root, types.BLSSignature) error { return nil },
	XMSS: func(xmss.PublicKey, xmss.Message, xmss.Signature) error { return nil },
}

// Rules keeps what makes the rules faster from one state to the next. It is safe for concurrent use.
type Rules struct {
	config     *types.Config
	hashers    *state.Hashers
	committees heze.CommitteeCache // of the forks before Izar

	mu sync.Mutex
	// recent has the committees that were asked for last, by state: to find them in the cache takes a pass over all
	// validators, which is too long for each attestation.
	recent []stateCommittees
}

type stateCommittees struct {
	state      weak.Pointer[versioned.State]
	epoch      types.Epoch
	committees *heze.Committees
}

// recentCommittees has room for the votes of two epochs on a few branches.
const recentCommittees = 8

// committeesOf returns the committees of a state from before Izar, which must not change any more.
func (r *Rules) committeesOf(s *versioned.State, epoch types.Epoch) *heze.Committees {
	key := weak.Make(s)
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, known := range r.recent {
		if known.state == key && known.epoch == epoch {
			return known.committees
		}
	}
	committees := r.committees.Get(r.config, s.AsHeze(), epoch)
	if len(r.recent) == recentCommittees {
		r.recent = slices.Delete(r.recent, 0, 1)
	}
	r.recent = append(r.recent, stateCommittees{key, epoch, committees})
	return committees
}

// New returns the rules of a network.
func New(c *types.Config) *Rules { return &Rules{config: c, hashers: state.NewHashers(c)} }

func copyState(s *versioned.State) *versioned.State {
	switch {
	case s.Fulu != nil:
		return &versioned.State{Fulu: state.Copy(s.Fulu)}
	case s.Gloas != nil:
		return &versioned.State{Gloas: state.Copy(s.Gloas)}
	case s.Heze != nil:
		return &versioned.State{Heze: state.Copy(s.Heze)}
	}
	return &versioned.State{Izar: state.Copy(s.Izar)}
}

// Share makes s hold the lists of from that it has too, if both are of one fork. Neither may be changed afterwards.
func Share(s, from *versioned.State) {
	switch {
	case s.Fulu != nil && from.Fulu != nil:
		state.Share(s.Fulu, from.Fulu)
	case s.Gloas != nil && from.Gloas != nil:
		state.Share(s.Gloas, from.Gloas)
	case s.Heze != nil && from.Heze != nil:
		state.Share(s.Heze, from.Heze)
	case s.Izar != nil && from.Izar != nil:
		state.Share(s.Izar, from.Izar)
	}
}

// Advance returns the state brought forward to slot, through the forks that start on the way, a fork at slot included. It
// leaves s as it is, and returns it if it is at slot or later.
func (r *Rules) Advance(s *versioned.State, slot types.Slot) (*versioned.State, error) {
	if s.Slot() >= slot {
		return s, nil
	}
	s = copyState(s)
	for {
		start := types.FarFutureEpoch
		// A fork that the network leaves out is gone through where the one after it starts.
		for fork := s.Fork() + 1; fork <= types.Izar; fork++ {
			start = min(start, r.config.ForkEpoch(fork))
		}
		to, upgrade := slot, false
		// The epoch is compared, as the first slot of a fork that never starts is too high to compute.
		if types.Epoch(uint64(slot)/r.config.SlotsPerEpoch) >= start {
			to, upgrade = types.Slot(uint64(start)*r.config.SlotsPerEpoch), true
		}
		if s.Slot() < to {
			if err := r.processSlots(s, to); err != nil {
				return nil, err
			}
		}
		if !upgrade {
			return s, nil
		}
		var err error
		if s, err = r.upgrade(s); err != nil {
			return nil, err
		}
	}
}

// upgrade returns the first state of the next fork. It shares memory with s, which must not be used after. If the network
// leaves that fork out, the state still says it is of the fork before, which signatures from then are for.
func (r *Rules) upgrade(s *versioned.State) (*versioned.State, error) {
	switch {
	case s.Fulu != nil:
		post, err := gloas.UpgradeToGloas(r.config, &r.committees, s.Fulu)
		if err != nil {
			return nil, err
		}
		if r.config.ForkEpoch(types.Gloas) == types.FarFutureEpoch {
			post.Fork = s.Fulu.Fork
		}
		return &versioned.State{Gloas: post}, nil
	case s.Gloas != nil:
		before := s.Gloas.Fork
		post := heze.UpgradeToHeze(r.config, s.Gloas)
		if r.config.ForkEpoch(types.Heze) == types.FarFutureEpoch {
			post.Fork = before
		}
		return &versioned.State{Heze: post}, nil
	}
	post, err := izar.UpgradeToIzar(r.config, s.Heze)
	if err != nil {
		return nil, err
	}
	return &versioned.State{Izar: post}, nil
}

// processSlots changes s, and stays in its fork.
func (r *Rules) processSlots(s *versioned.State, slot types.Slot) error {
	switch {
	case s.Fulu != nil:
		return fulu.ProcessSlots(r.config, r.hashers.Fulu, &r.committees, s.Fulu, slot)
	case s.Gloas != nil:
		return gloas.ProcessSlots(r.config, r.hashers.Gloas, &r.committees, s.Gloas, slot)
	case s.Heze != nil:
		return heze.ProcessSlots(r.config, r.hashers.Heze, &r.committees, s.Heze, slot)
	}
	return izar.ProcessSlots(r.config, r.hashers.Izar, s.Izar, slot)
}

// Root returns the state's hash tree root.
func (r *Rules) Root(s *versioned.State) (types.Root, error) {
	switch {
	case s.Fulu != nil:
		return r.hashers.Fulu.Root(s.Fulu)
	case s.Gloas != nil:
		return r.hashers.Gloas.Root(s.Gloas)
	case s.Heze != nil:
		return r.hashers.Heze.Root(s.Heze)
	}
	return r.hashers.Izar.Root(s.Izar)
}

// Branches returns the root of a state from before Izar, and for each index of a field the hashes that lead to it from the
// field's root, the lowest first.
func (r *Rules) Branches(s *versioned.State, indices ...int) (types.Root, [][]types.Root, error) {
	switch {
	case s.Fulu != nil:
		return r.hashers.Fulu.Branches(s.Fulu, indices...)
	case s.Gloas != nil:
		return r.hashers.Gloas.Branches(s.Gloas, indices...)
	}
	return r.hashers.Heze.Branches(s.Heze, indices...)
}

// VerifyProposer checks a block's signature against its parent's post state, and its proposer as far as that state knows
// it. It spares running every slot between the two, and the upgrades, for a block that its proposer did not sign.
func (r *Rules) VerifyProposer(parent *versioned.State, b *versioned.Block, v Verifiers) error {
	if of := r.config.ForkAt(types.Epoch(uint64(b.Slot()) / r.config.SlotsPerEpoch)); of != b.Fork() || of < parent.Fork() {
		return fmt.Errorf("block of slot %d is of %s, on a state of %s", b.Slot(), b.Fork(), parent.Fork())
	}
	if b.Izar != nil && parent.Izar == nil {
		return izar.VerifyFirstProposer(r.config, parent.AsHeze(), b.Izar, v.XMSS)
	}
	if b.Izar != nil {
		return izar.VerifyProposer(r.config, parent.Izar, b.Izar, v.XMSS)
	}
	root, err := r.config.SSZ().HashTreeRoot(b.Message())
	if err != nil {
		return err
	}
	var signature types.BLSSignature
	switch {
	case b.Fulu != nil:
		signature = b.Fulu.Signature
	case b.Gloas != nil:
		signature = b.Gloas.Signature
	default:
		signature = b.Heze.Signature
	}
	header := b.Header()
	return heze.VerifyProposer(r.config, parent.AsHeze(), header.Slot, header.ProposerIndex, root, signature, v.BLS)
}

// Apply returns the post state of a block. It leaves the parent's as it is, which may be advanced up to the block's slot.
// It runs every slot up to the block's before it checks anything else, so the caller must first refuse a block from the
// future.
func (r *Rules) Apply(parent *versioned.State, b *versioned.Block, v Verifiers) (*versioned.State, error) {
	s, err := r.advancedCopy(parent, b)
	if err != nil {
		return nil, err
	}
	switch {
	case b.Fulu != nil:
		err = fulu.ApplyBlock(r.config, r.hashers.Fulu, &r.committees, s.Fulu, b.Fulu, v.BLS)
	case b.Gloas != nil:
		err = gloas.ApplyBlock(r.config, r.hashers.Gloas, &r.committees, s.Gloas, b.Gloas, v.BLS)
	case b.Heze != nil:
		err = heze.ApplyBlock(r.config, r.hashers.Heze, &r.committees, s.Heze, b.Heze, v.BLS)
	default:
		err = izar.ApplyBlock(r.config, r.hashers.Izar, s.Izar, b.Izar, v.XMSS)
	}
	if err != nil {
		return nil, err
	}
	Share(s, parent)
	return s, nil
}

// Seal gives a block that has no signature yet its state root, and returns the block's post state. It takes the parent's
// post state advanced to the block's slot, and leaves it as it is.
func (r *Rules) Seal(before *versioned.State, b *versioned.Block, v Verifiers) (*versioned.State, error) {
	if b.Fork() != before.Fork() {
		return nil, fmt.Errorf("block of slot %d is of %s, on a state of %s", b.Slot(), b.Fork(), before.Fork())
	}
	s := copyState(before)
	var err error
	switch {
	case b.Fulu != nil:
		err = fulu.Seal(r.config, r.hashers.Fulu, &r.committees, s.Fulu, &b.Fulu.Message, v.BLS)
	case b.Gloas != nil:
		err = gloas.Seal(r.config, r.hashers.Gloas, &r.committees, s.Gloas, &b.Gloas.Message, v.BLS)
	case b.Heze != nil:
		err = heze.Seal(r.config, r.hashers.Heze, &r.committees, s.Heze, &b.Heze.Message, v.BLS)
	default:
		if _, err = izar.ProcessBlock(r.config, s.Izar, &b.Izar.Message, v.XMSS); err == nil {
			b.Izar.Message.StateRoot, err = r.hashers.Izar.Root(s.Izar)
		}
	}
	return s, err
}

// BlockRewards returns what a valid block paid its proposer. It takes the post state of the block's parent, and leaves it
// as it is.
func (r *Rules) BlockRewards(parent *versioned.State, b *versioned.Block) (transition.BlockRewards, error) {
	s, err := r.advancedCopy(parent, b)
	if err != nil {
		return transition.BlockRewards{}, err
	}
	if b.Izar != nil {
		return izar.ProcessBlock(r.config, s.Izar, &b.Izar.Message, Trusting.XMSS)
	}
	if b.Fulu != nil {
		p, err := fulu.ProcessUnsigned(r.config, &r.committees, s.Fulu, &b.Fulu.Message, Trusting.BLS)
		if err != nil {
			return transition.BlockRewards{}, err
		}
		return p.Rewards, nil
	}
	p, block, err := r.processor(s, b)
	if err != nil {
		return transition.BlockRewards{}, err
	}
	// Only the next block reads the root of this one's body.
	err = p.ProcessUnsigned(block, types.Root{})
	return p.Rewards, err
}

// SyncCommitteeRewards returns what a block from before Izar paid the members of the sync committee, or cost them. It
// takes the post state of the block's parent, and leaves it as it is.
func (r *Rules) SyncCommitteeRewards(parent *versioned.State, b *versioned.Block) (map[types.ValidatorIndex]int64, error) {
	s, err := r.advancedCopy(parent, b)
	if err != nil {
		return nil, err
	}
	p, block, err := r.processor(s, b)
	if err != nil {
		return nil, err
	}
	return p.SyncCommitteeRewards(&block.Body.SyncAggregate)
}

// AttestationRewards returns the rewards for the votes of the epoch before the state's, which is at the last slot of its
// own. The formulas are those of the state's fork.
func (r *Rules) AttestationRewards(s *versioned.State) (*transition.AttestationRewards, error) {
	if s.Izar != nil {
		return izar.AttestationRewards(r.config, s.Izar)
	}
	return heze.AttestationRewards(r.config, s.AsHeze())
}

// advancedCopy returns a copy of the state of a block's parent at the block's slot.
func (r *Rules) advancedCopy(parent *versioned.State, b *versioned.Block) (*versioned.State, error) {
	s, err := r.Advance(parent, b.Slot())
	if err != nil {
		return nil, err
	}
	if s == parent {
		s = copyState(s)
	}
	if b.Fork() != s.Fork() {
		return nil, fmt.Errorf("block of slot %d is of %s, on a state of %s", b.Slot(), b.Fork(), s.Fork())
	}
	return s, nil
}

// processor returns what applies a block from before Izar to a state, and the block as Heze has it.
func (r *Rules) processor(s *versioned.State, b *versioned.Block) (*heze.BlockProcessor, *hezetypes.BeaconBlock, error) {
	var block *hezetypes.BeaconBlock
	switch {
	case b.Fulu != nil:
		block = b.Fulu.Message.Heze()
	case b.Gloas != nil:
		block = b.Gloas.Message.Heze()
	default:
		block = &b.Heze.Message
	}
	p, err := heze.NewBlockProcessor(r.config, &r.committees, s.AsHeze(), Trusting.BLS)
	return p, block, err
}

// ForProposal returns a state to choose a block's contents by, given the parent's post state advanced to the block's
// slot, and the withdrawals that the block's payload has to have. The requests are of the parent's payload, or nil if the
// block does not build on it. The state is a copy, and as Heze has it if it is of Fulu or Gloas.
func (r *Rules) ForProposal(before *versioned.State, requests *izartypes.ExecutionRequests, v Verifiers) (*versioned.State, []izartypes.Withdrawal, error) {
	s := copyState(before)
	if s.Fulu != nil {
		s = &versioned.State{Heze: s.Fulu.Heze()}
		p, err := heze.NewBlockProcessor(r.config, &r.committees, s.Heze, v.BLS)
		if err != nil {
			return nil, nil, err
		}
		withdrawals, err := p.Withdraw()
		return s, withdrawals, err
	}
	if s.Gloas != nil {
		s = &versioned.State{Heze: s.Gloas.Heze()}
	}
	if s.Izar != nil {
		withdrawals := s.Izar.PayloadExpectedWithdrawals
		var err error
		if requests != nil {
			withdrawals, err = izar.ApplyParentPayload(r.config, s.Izar, requests)
		}
		return s, withdrawals, err
	}
	withdrawals := s.Heze.PayloadExpectedWithdrawals
	var err error
	if requests != nil {
		withdrawals, err = heze.ApplyParentPayload(r.config, &r.committees, s.Heze, requests, v.BLS)
	}
	return s, withdrawals, err
}

// SelfBuiltBid returns the bid of a proposer for its own payload, whose requests are given.
func (r *Rules) SelfBuiltBid(fork types.Fork, message izartypes.ExecutionPayloadBid, requests *izartypes.ExecutionRequests) (*versioned.Bid, error) {
	var hashed any = requests
	if fork == types.Gloas {
		hashed = gloastypes.NewExecutionRequests(requests)
	}
	root, err := r.config.SSZ().HashTreeRoot(hashed)
	if err != nil {
		return nil, err
	}
	message.BuilderIndex, message.ExecutionRequestsRoot = izar.BuilderIndexSelfBuild, root
	if fork == types.Izar {
		return &versioned.Bid{Izar: &izartypes.SignedExecutionPayloadBid{Message: message}}, nil
	}
	return &versioned.Bid{BLS: heze.SelfBuiltBid(message)}, nil
}

// Pack is heze.Pack.
func (r *Rules) Pack(s *hezetypes.BeaconState, parent types.Root, body *hezetypes.BeaconBlockBody, operations *heze.Operations) error {
	return heze.Pack(r.config, &r.committees, s, parent, body, operations)
}

// ProposerAt returns the proposer of a slot in the state's epoch or the next, or false if the state does not know it. A
// state from before Izar knows none in it, as the upgrade draws them anew.
func (r *Rules) ProposerAt(s *versioned.State, slot types.Slot) (types.ValidatorIndex, bool) {
	if s.Izar != nil {
		return izar.ProposerAt(r.config, s.Izar, slot)
	}
	if r.config.ForkAt(types.Epoch(uint64(slot)/r.config.SlotsPerEpoch)) == types.Izar {
		return 0, false
	}
	return heze.ProposerAt(r.config, s.AsHeze(), slot)
}

// Committees returns the committees of a slot, which are not to be changed.
func (r *Rules) Committees(s *versioned.State, slot types.Slot) ([][]types.ValidatorIndex, error) {
	if s.Izar != nil {
		return izar.GetBeaconCommittees(r.config, s.Izar, slot)
	}
	return r.committeesOf(s, types.Epoch(uint64(slot)/r.config.SlotsPerEpoch)).OfSlot(slot), nil
}

// PTC returns the payload timeliness committee of a slot in the state's epoch, the one before or the next, or false.
func (r *Rules) PTC(s *versioned.State, slot types.Slot) ([]types.ValidatorIndex, bool) {
	if s.Fulu != nil {
		return nil, false
	}
	if s.Izar != nil {
		return izar.PTC(r.config, s.Izar, slot)
	}
	return heze.PTC(r.config, s.AsHeze(), slot)
}

// WithinWeakSubjectivityPeriod reports whether a node may still trust a finalized state in epoch.
func (r *Rules) WithinWeakSubjectivityPeriod(s *versioned.State, epoch types.Epoch) (bool, error) {
	if s.Izar != nil {
		return izar.WithinWeakSubjectivityPeriod(r.config, s.Izar, epoch)
	}
	return heze.WithinWeakSubjectivityPeriod(r.config, s.AsHeze(), epoch)
}

// Unrealized returns the checkpoints that the state would have if its epoch ended now.
func (r *Rules) Unrealized(s *versioned.State) (justified, finalized izartypes.Checkpoint, err error) {
	// The justification fields are all that this changes, and none is shared through a slice.
	if s.Izar != nil {
		pulledUp := *s.Izar
		err = izar.ProcessJustificationAndFinalization(r.config, &pulledUp)
		return pulledUp.CurrentJustifiedCheckpoint, pulledUp.FinalizedCheckpoint, err
	}
	pulledUp := *s.AsHeze()
	err = heze.ProcessJustificationAndFinalization(r.config, &pulledUp)
	return pulledUp.CurrentJustifiedCheckpoint, pulledUp.FinalizedCheckpoint, err
}

var errOtherFork = errors.New("the message is of another fork than its state")

// CheckAttestation returns who attests, in index order. It verifies no signature if v is nil.
func (r *Rules) CheckAttestation(s *versioned.State, a *versioned.Attestation, v *Verifiers) ([]types.ValidatorIndex, error) {
	if (s.Izar == nil) != (a.Izar == nil) {
		return nil, errOtherFork
	}
	if a.Izar != nil {
		if len(a.Izar.Signature) == 0 {
			return nil, errors.New("attestation has no signature")
		}
		attesters, err := izar.GetAttestingIndices(r.config, s.Izar, a.Izar)
		if err != nil {
			return nil, err
		}
		indexed := &izartypes.IndexedAttestation{AttestingIndices: attesters, Data: a.Izar.Data, Signature: a.Izar.Signature}
		return attesters, r.checkIzarAttestation(s.Izar, indexed, v)
	}
	attesters, err := r.committeesOf(s, a.BLS.Data.Target.Epoch).GetAttestingIndices(a.BLS)
	if err != nil {
		return nil, err
	}
	if len(attesters) == 0 {
		return nil, errors.New("attestation has no attester")
	}
	if v == nil {
		return attesters, nil
	}
	indexed := &hezetypes.IndexedAttestation{AttestingIndices: attesters, Data: a.BLS.Data, Signature: a.BLS.Signature}
	return attesters, heze.VerifyIndexedAttestation(r.config, s.AsHeze(), indexed, v.BLS)
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#modified-is_valid_indexed_attestation
func (r *Rules) checkIzarAttestation(s *izartypes.BeaconState, indexed *izartypes.IndexedAttestation, v *Verifiers) error {
	if err := izar.CheckIndexedAttestation(s, indexed); err != nil || v == nil {
		return err
	}
	return izar.VerifyAttestationSignatures(r.config, s, indexed, v.XMSS)
}

// CheckAttesterSlashing returns the validators that both attestations have, and an error if the two do not conflict or
// one is not valid.
func (r *Rules) CheckAttesterSlashing(s *versioned.State, slashing *versioned.AttesterSlashing, v Verifiers) ([]types.ValidatorIndex, error) {
	if (s.Izar == nil) != (slashing.Izar == nil) {
		return nil, errOtherFork
	}
	conflict := errors.New("attester slashing's votes do not conflict")
	if slashing.Izar != nil {
		first, second := &slashing.Izar.Attestation1, &slashing.Izar.Attestation2
		if !izar.IsSlashableAttestationData(&first.Data, &second.Data) {
			return nil, conflict
		}
		for _, indexed := range []*izartypes.IndexedAttestation{first, second} {
			if err := r.checkIzarAttestation(s.Izar, indexed, &v); err != nil {
				return nil, err
			}
		}
		return common(first.AttestingIndices, second.AttestingIndices), nil
	}
	first, second := &slashing.BLS.Attestation1, &slashing.BLS.Attestation2
	if !izar.IsSlashableAttestationData(&first.Data, &second.Data) {
		return nil, conflict
	}
	view := s.AsHeze()
	for _, indexed := range []*hezetypes.IndexedAttestation{first, second} {
		if err := heze.VerifyIndexedAttestation(r.config, view, indexed, v.BLS); err != nil {
			return nil, err
		}
	}
	return common(first.AttestingIndices, second.AttestingIndices), nil
}

// common returns what two sorted lists have in common.
func common(first, second []types.ValidatorIndex) []types.ValidatorIndex {
	var both []types.ValidatorIndex
	for _, index := range first {
		if _, ok := slices.BinarySearch(second, index); ok {
			both = append(both, index)
		}
	}
	return both
}

// CheckEnvelope checks a payload envelope against the post state of its block, and leaves the payload itself to the
// execution engine. It verifies no signature if v is nil.
func (r *Rules) CheckEnvelope(s *versioned.State, e *versioned.Envelope, v *Verifiers) error {
	if e.Fork() != s.Fork() {
		return errOtherFork
	}
	if e.Izar != nil {
		if v == nil {
			return izar.CheckExecutionPayloadEnvelope(r.config, s.Izar, &e.Izar.Message)
		}
		return izar.VerifyExecutionPayloadEnvelope(r.config, s.Izar, e.Izar, v.XMSS)
	}
	root, requestsRoot, signature, err := r.blsEnvelope(e)
	if err != nil {
		return err
	}
	var verify heze.SignatureVerifier
	if v != nil {
		verify = v.BLS
	}
	return heze.VerifyExecutionPayloadEnvelope(r.config, s.AsHeze(), e.Message(), root, requestsRoot, signature, verify)
}

// VerifyPayloadVote verifies the signature of a payload vote.
func (r *Rules) VerifyPayloadVote(s *versioned.State, m *versioned.PayloadAttestationMessage, v Verifiers) error {
	if (s.Izar == nil) != (m.Izar == nil) {
		return errOtherFork
	}
	if m.Izar != nil {
		return izar.VerifyPayloadAttestationMessage(r.config, s.Izar, m.Izar, v.XMSS)
	}
	return heze.VerifyPayloadAttestationMessage(r.config, s.AsHeze(), m.BLS, v.BLS)
}

// blsEnvelope returns the roots of an envelope from before Izar and of its requests, and its signature.
func (r *Rules) blsEnvelope(e *versioned.Envelope) (root, requestsRoot types.Root, signature types.BLSSignature, err error) {
	var envelope, requests any
	if e.Gloas != nil {
		envelope, requests, signature = &e.Gloas.Message, &e.Gloas.Message.ExecutionRequests, e.Gloas.Signature
	} else {
		envelope, requests, signature = &e.Heze.Message, &e.Heze.Message.ExecutionRequests, e.Heze.Signature
	}
	if root, err = r.config.SSZ().HashTreeRoot(envelope); err != nil {
		return root, requestsRoot, signature, err
	}
	requestsRoot, err = r.config.SSZ().HashTreeRoot(requests)
	return root, requestsRoot, signature, err
}

// CheckBackfilledEnvelope checks the envelope of a block from before the node's first state, except for the payload's
// hash. It verifies the signature if s, a later state, has the signer's key. One of Izar has none from before.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/p2p-interface.md#modified-verify_backfilled_execution_payload_envelope_signature
func (r *Rules) CheckBackfilledEnvelope(s *versioned.State, b *versioned.Block, e *versioned.Envelope, v Verifiers) error {
	if e.Fork() != b.Fork() || s.Fork() < b.Fork() {
		return errOtherFork
	}
	if b.Izar != nil {
		if err := izar.CheckBackfilledEnvelope(r.config, &b.Izar.Message, &e.Izar.Message); err != nil {
			return err
		}
		return izar.VerifyBackfilledEnvelopeSignature(r.config, s.Izar, &b.Izar.Message, e.Izar, v.XMSS)
	}
	root, requestsRoot, signature, err := r.blsEnvelope(e)
	if err != nil {
		return err
	}
	block, bid := b.Header(), b.Bid()
	if err := transition.CheckEnvelopeMatchesBlock(e.Message(), requestsRoot, block.Slot, block.ParentRoot, bid.ParentBlockHash, bid); err != nil {
		return err
	}
	if s.Izar != nil {
		return nil
	}
	return heze.VerifyBackfilledEnvelope(r.config, s.AsHeze(), block.Slot, block.ProposerIndex, bid.BuilderIndex, root, signature, v.BLS)
}

// CheckBuilder checks that index is a builder whose bids for payloads count.
func (r *Rules) CheckBuilder(s *versioned.State, index types.BuilderIndex) error {
	if s.Izar != nil {
		return izar.CheckBuilder(s.Izar, index)
	}
	return heze.CheckBuilder(s.AsHeze(), index)
}

// The functions below are of a builder that CheckBuilder accepts.

// BuilderBidLimit returns the number of bids that a builder may submit for each slot and parent.
func (r *Rules) BuilderBidLimit(s *versioned.State, index types.BuilderIndex) (uint64, error) {
	if s.Izar != nil {
		return izar.BuilderBidLimit(s.Izar, index)
	}
	return heze.BuilderBidLimit(s.AsHeze(), index)
}

func (r *Rules) CanBuilderCoverBid(s *versioned.State, index types.BuilderIndex, amount types.Gwei) (bool, error) {
	if s.Izar != nil {
		return izar.CanBuilderCoverBid(r.config, s.Izar, index, amount)
	}
	return heze.CanBuilderCoverBid(r.config, s.AsHeze(), index, amount)
}

// NamesBuilder reports whether an exit request is one that the builder's owner can make.
func (r *Rules) NamesBuilder(s *versioned.State, request *izartypes.BuilderExitRequest, index types.BuilderIndex) bool {
	if s.Izar != nil {
		return izar.NamesBuilder(request, &s.Izar.Builders[index])
	}
	builder := &s.AsHeze().Builders[index]
	return request.Pubkey == builder.Pubkey && request.SourceAddress == builder.ExecutionAddress
}

// VerifyBid verifies the signature of a bid.
func (r *Rules) VerifyBid(s *versioned.State, b *versioned.Bid, v Verifiers) error {
	if (s.Izar == nil) != (b.Izar == nil) {
		return errOtherFork
	}
	if b.Izar != nil {
		return izar.VerifyExecutionPayloadBidSignature(r.config, s.Izar, b.Izar, v.XMSS)
	}
	return heze.VerifyExecutionPayloadBidSignature(r.config, s.AsHeze(), b.BLS, v.BLS)
}
