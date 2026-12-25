package heze

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"

	"github.com/geanlabs/gean/internal/state"
	"github.com/geanlabs/gean/internal/transition"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
)

const (
	builderIndexSelfBuild = types.BuilderIndex(types.FarFutureEpoch) // BUILDER_INDEX_SELF_BUILD
	proposerWeight        = 8
	syncRewardWeight      = 2
)

// infinitySignature is G2_POINT_AT_INFINITY, which stands for no signature.
var infinitySignature = types.BLSSignature{0xc0}

// BlockProcessor applies a block's parts to a state at the block's slot. It keeps what every part of one block sees the
// same: which validators are active, and so their balance and committees, changes only between epochs.
type BlockProcessor struct {
	config *types.Config
	state  *heze.BeaconState
	verify SignatureVerifier
	cache  *CommitteeCache
	active types.Gwei // get_total_active_balance

	committees map[types.Epoch]*committees
	// validators has the index of each public key that was looked up, or -1 if no validator has it.
	validators map[types.BLSPubkey]int
	// registrations has the position in the state's list of the PQ registration of each validator that was looked up, or
	// -1 if it has none.
	registrations map[types.ValidatorIndex]int
	// registeredKeys has how many registrations have each PQ key that was looked up.
	registeredKeys map[pqKey]int
}

// NewBlockProcessor returns a processor for one block.
func NewBlockProcessor(c *types.Config, cache *CommitteeCache, s *heze.BeaconState, verify SignatureVerifier) (*BlockProcessor, error) {
	active, err := getTotalActiveBalance(c, s)
	return &BlockProcessor{
		config: c, state: s, verify: verify, cache: cache, active: active,
		committees: map[types.Epoch]*committees{}, validators: map[types.BLSPubkey]int{},
		registrations: map[types.ValidatorIndex]int{}, registeredKeys: map[pqKey]int{},
	}, err
}

// StateTransition advances the state through the block, and checks the block's signature and state root. An error
// leaves the state partly changed. It runs every slot up to the block's before it checks anything else, so the caller
// must first refuse a block from the future.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#beacon-chain-state-transition-function
func StateTransition(c *types.Config, h *state.HezeHasher, cache *CommitteeCache, s *heze.BeaconState, signed *heze.SignedBeaconBlock,
	verify SignatureVerifier) error {
	if slot := signed.Message.Slot; types.Epoch(uint64(slot)/c.SlotsPerEpoch) >= c.ForkEpoch(types.Izar) {
		return fmt.Errorf("block of slot %d is not of Heze", slot)
	}
	if err := ProcessSlots(c, h, cache, s, signed.Message.Slot); err != nil {
		return err
	}
	return ApplyBlock(c, h, cache, s, signed, verify)
}

// ApplyBlock is StateTransition for a state already at the block's slot, as the upgrade to Heze leaves it for a block in
// Heze's first slot.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#beacon-chain-state-transition-function
func ApplyBlock(c *types.Config, h *state.HezeHasher, cache *CommitteeCache, s *heze.BeaconState, signed *heze.SignedBeaconBlock,
	verify SignatureVerifier) error {
	block := &signed.Message
	root, err := c.SSZ().HashTreeRoot(block)
	if err != nil {
		return err
	}
	body, err := c.SSZ().HashTreeRoot(&block.Body)
	if err != nil {
		return err
	}
	p, err := NewBlockProcessor(c, cache, s, verify)
	if err != nil {
		return err
	}
	if err := p.ProcessBlock(block, root, body, signed.Signature); err != nil {
		return err
	}
	post, err := h.Root(s)
	if err != nil {
		return err
	}
	if block.StateRoot != post {
		return fmt.Errorf("block state root %x, want %x", block.StateRoot, post)
	}
	return nil
}

// ProcessBlock is process_block after a check of the block's signature. It takes the roots of the block and of its body,
// as a block of Gloas has other roots than what Heze's rules see of it.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/heze/beacon-chain.md#modified-process_block
func (p *BlockProcessor) ProcessBlock(block *heze.BeaconBlock, root, body types.Root, signature types.BLSSignature) error {
	if uint64(block.ProposerIndex) >= uint64(len(p.state.Validators)) {
		return fmt.Errorf("unknown proposer %d", block.ProposerIndex)
	}
	message := signingRoot(root, getDomain(p.state, domainBeaconProposer, getCurrentEpoch(p.config, p.state)))
	if err := p.verify([]types.BLSPubkey{p.state.Validators[block.ProposerIndex].Pubkey}, message, signature); err != nil {
		return fmt.Errorf("block signature: %w", err)
	}
	parentSlot := p.state.LatestBlockHeader.Slot
	if err := p.ProcessParentExecutionPayload(block); err != nil {
		return fmt.Errorf("parent execution payload: %w", err)
	}
	if err := p.ProcessBlockHeader(block, body); err != nil {
		return err
	}
	if err := ProcessWithdrawals(p.config, p.state); err != nil {
		return fmt.Errorf("withdrawals: %w", err)
	}
	if err := p.ProcessExecutionPayloadBid(&block.Body.SignedExecutionPayloadBid); err != nil {
		return fmt.Errorf("execution payload bid: %w", err)
	}
	if err := p.processRandao(&block.Body); err != nil {
		return err
	}
	if err := p.processOperations(&block.Body, parentSlot); err != nil {
		return err
	}
	if err := p.ProcessSyncAggregate(&block.Body.SyncAggregate); err != nil {
		return fmt.Errorf("sync aggregate: %w", err)
	}
	return nil
}

// ProcessBlockHeader takes the root of the block's body.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#block-header
func (p *BlockProcessor) ProcessBlockHeader(block *heze.BeaconBlock, body types.Root) error {
	c, s := p.config, p.state
	parent, err := c.SSZ().HashTreeRoot(&s.LatestBlockHeader)
	if err != nil {
		return err
	}
	proposer := getBeaconProposerIndex(c, s)
	switch {
	case block.Slot != s.Slot:
		return fmt.Errorf("block of slot %d at slot %d", block.Slot, s.Slot)
	case block.Slot <= s.LatestBlockHeader.Slot:
		return fmt.Errorf("block of slot %d after the block of slot %d", block.Slot, s.LatestBlockHeader.Slot)
	case block.ProposerIndex != proposer:
		return fmt.Errorf("block of proposer %d, want %d", block.ProposerIndex, proposer)
	case block.ParentRoot != parent:
		return fmt.Errorf("block's parent root %x, want %x", block.ParentRoot, parent)
	case s.Validators[proposer].Slashed:
		return fmt.Errorf("proposer %d is slashed", proposer)
	}
	// The next slot sets the state root.
	s.LatestBlockHeader = izar.BeaconBlockHeader{
		Slot: block.Slot, ProposerIndex: block.ProposerIndex, ParentRoot: block.ParentRoot, BodyRoot: body,
	}
	return nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/fulu/beacon-chain.md#modified-get_beacon_proposer_index
func getBeaconProposerIndex(c *types.Config, s *heze.BeaconState) types.ValidatorIndex {
	return s.ProposerLookahead[uint64(s.Slot)%c.SlotsPerEpoch]
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/beacon-chain.md#new-process_execution_payload_bid
func (p *BlockProcessor) ProcessExecutionPayloadBid(signed *heze.SignedExecutionPayloadBid) error {
	c, s, bid := p.config, p.state, &signed.Message
	epoch := getCurrentEpoch(c, s)
	mix := s.RandaoMixes[uint64(epoch)%c.EpochsPerHistoricalVector]
	switch {
	case s.Slot == 0 || bid.Slot != s.Slot:
		return fmt.Errorf("bid for slot %d at slot %d", bid.Slot, s.Slot)
	case uint64(len(bid.BlobKZGCommitments)) > c.GetBlobParameters(epoch).MaxBlobsPerBlock:
		return fmt.Errorf("bid has %d blobs, over the limit", len(bid.BlobKZGCommitments))
	case bid.ParentBlockHash != s.LatestBlockHash:
		return fmt.Errorf("bid's parent block hash %x, want %x", bid.ParentBlockHash, s.LatestBlockHash)
	case bid.BlockHash == bid.ParentBlockHash:
		return errors.New("bid's block hash is its parent's")
	case bid.PrevRandao != mix:
		return errors.New("bid's prev_randao is not the epoch's mix")
	}
	parentRoot, err := getBlockRootAtSlot(c, s, s.Slot-1)
	if err != nil {
		return err
	}
	if bid.ParentBlockRoot != parentRoot {
		return fmt.Errorf("bid's parent block root %x, want %x", bid.ParentBlockRoot, parentRoot)
	}
	if bid.BuilderIndex != builderIndexSelfBuild {
		if err := p.checkBuilderBid(signed); err != nil {
			return err
		}
	} else if bid.Value != 0 || signed.Signature != infinitySignature {
		return errors.New("self-built bid has a value or a signature")
	}

	if bid.Value > 0 {
		s.BuilderPendingPayments[c.SlotsPerEpoch+uint64(bid.Slot)%c.SlotsPerEpoch] = izar.BuilderPendingPayment{
			Withdrawal:    izar.BuilderPendingWithdrawal{FeeRecipient: bid.FeeRecipient, Amount: bid.Value, BuilderIndex: bid.BuilderIndex},
			ProposerIndex: getBeaconProposerIndex(c, s),
		}
	}
	s.LatestExecutionPayloadBid = *bid
	// The state outlives the block, so it takes its own copy of the one slice in the bid.
	s.LatestExecutionPayloadBid.BlobKZGCommitments = slices.Clone(bid.BlobKZGCommitments)
	return nil
}

// checkBuilderBid checks a bid that a builder, not the proposer, made.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/beacon-chain.md#new-process_execution_payload_bid
func (p *BlockProcessor) checkBuilderBid(signed *heze.SignedExecutionPayloadBid) error {
	c, s, index := p.config, p.state, signed.Message.BuilderIndex
	if uint64(index) >= uint64(len(s.Builders)) {
		return fmt.Errorf("unknown builder %d", index)
	}
	builder := &s.Builders[index]
	if !isActiveBuilder(s, builder) || builder.Version != payloadBuilderVersion {
		return fmt.Errorf("builder %d is not active, or not a payload builder", index)
	}
	pending, err := getPendingBalanceToWithdrawForBuilder(s, index)
	if err != nil {
		return err
	}
	// This is the spec's can_builder_cover_bid.
	kept, err := transition.CheckedAdd(c.MinDepositAmount, pending, "builder's minimum balance")
	if err != nil {
		return err
	}
	if builder.Balance < kept || builder.Balance-kept < signed.Message.Value {
		return fmt.Errorf("builder %d cannot cover its bid of %d", index, signed.Message.Value)
	}
	return p.verifyOne(builder.Pubkey, &signed.Message, getDomain(s, domainBeaconBuilder, getCurrentEpoch(c, s)), signed.Signature)
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#randao
func (p *BlockProcessor) processRandao(body *heze.BeaconBlockBody) error {
	c, s := p.config, p.state
	epoch := getCurrentEpoch(c, s)
	proposer := s.Validators[getBeaconProposerIndex(c, s)].Pubkey
	if err := p.verifyOne(proposer, &epoch, getDomain(s, domainRandao, epoch), body.RandaoReveal); err != nil {
		return fmt.Errorf("randao reveal: %w", err)
	}
	mix := &s.RandaoMixes[uint64(epoch)%c.EpochsPerHistoricalVector]
	for i, b := range sha256.Sum256(body.RandaoReveal[:]) {
		mix[i] ^= b
	}
	return nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/beacon-chain.md#modified-process_operations
func (p *BlockProcessor) processOperations(body *heze.BeaconBlockBody, parentSlot types.Slot) error {
	for _, process := range []func() error{
		func() error { return each(body.ProposerSlashings, p.ProcessProposerSlashing) },
		func() error { return each(body.AttesterSlashings, p.ProcessAttesterSlashing) },
		func() error {
			return each(body.Attestations, func(a *heze.Attestation) error { return p.ProcessAttestation(a, parentSlot) })
		},
		func() error { return each(body.VoluntaryExits, p.ProcessVoluntaryExit) },
		func() error { return each(body.BLSToExecutionChanges, p.ProcessBLSToExecutionChange) },
		func() error { return each(body.PayloadAttestations, p.ProcessPayloadAttestation) },
	} {
		if err := process(); err != nil {
			return err
		}
	}
	return nil
}

// each applies process to each of a block's operations of one kind, up to the first that is not valid.
func each[T any](operations []T, process func(*T) error) error {
	for i := range operations {
		if err := process(&operations[i]); err != nil {
			return fmt.Errorf("%T %d: %w", operations[i], i, err)
		}
	}
	return nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#proposer-slashings
func (p *BlockProcessor) ProcessProposerSlashing(slashing *heze.ProposerSlashing) error {
	c, s := p.config, p.state
	header1, header2 := &slashing.SignedHeader1.Message, &slashing.SignedHeader2.Message
	proposer := header1.ProposerIndex
	switch {
	case header1.Slot != header2.Slot:
		return errors.New("headers are for different slots")
	case proposer != header2.ProposerIndex:
		return errors.New("headers have different proposers")
	case *header1 == *header2:
		return errors.New("headers are the same")
	case uint64(proposer) >= uint64(len(s.Validators)):
		return fmt.Errorf("unknown proposer %d", proposer)
	case !isSlashableValidator(&s.Validators[proposer], getCurrentEpoch(c, s)):
		return fmt.Errorf("proposer %d is not slashable", proposer)
	}
	domain := getDomain(s, domainBeaconProposer, computeEpochAtSlot(c, header1.Slot))
	for _, signed := range []*heze.SignedBeaconBlockHeader{&slashing.SignedHeader1, &slashing.SignedHeader2} {
		if err := p.verifyOne(s.Validators[proposer].Pubkey, &signed.Message, domain, signed.Signature); err != nil {
			return err
		}
	}
	return p.slashValidator(proposer)
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#attester-slashings
func (p *BlockProcessor) ProcessAttesterSlashing(slashing *heze.AttesterSlashing) error {
	first, second := &slashing.Attestation1, &slashing.Attestation2
	if !isSlashableAttestationData(&first.Data, &second.Data) {
		return errors.New("attestations are not slashable")
	}
	for _, attestation := range []*heze.IndexedAttestation{first, second} {
		if err := p.checkIndexedAttestation(attestation); err != nil {
			return err
		}
	}
	slashed, epoch := false, getCurrentEpoch(p.config, p.state)
	for _, index := range first.AttestingIndices {
		_, both := slices.BinarySearch(second.AttestingIndices, index)
		if !both || !isSlashableValidator(&p.state.Validators[index], epoch) {
			continue
		}
		if err := p.slashValidator(index); err != nil {
			return err
		}
		slashed = true
	}
	if !slashed {
		return errors.New("no attester is slashable")
	}
	return nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#is_slashable_validator
func isSlashableValidator(v *heze.Validator, epoch types.Epoch) bool {
	return !v.Slashed && v.ActivationEpoch <= epoch && epoch < v.WithdrawableEpoch
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#is_slashable_attestation_data
func isSlashableAttestationData(first, second *izar.AttestationData) bool {
	doubleVote := *first != *second && first.Target.Epoch == second.Target.Epoch
	surroundVote := first.Source.Epoch < second.Source.Epoch && second.Target.Epoch < first.Target.Epoch
	return doubleVote || surroundVote
}

// slashValidator rewards the proposer as the whistleblower too, as every caller in the spec does.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/beacon-chain.md#modified-slash_validator
func (p *BlockProcessor) slashValidator(slashed types.ValidatorIndex) error {
	c, s := p.config, p.state
	if err := initiateValidatorExit(c, s, p.active, slashed); err != nil {
		return err
	}
	v, epoch := &s.Validators[slashed], getCurrentEpoch(c, s)
	v.Slashed = true
	v.WithdrawableEpoch = max(v.WithdrawableEpoch, epoch+types.Epoch(c.EpochsPerSlashingsVector))
	sum, err := transition.CheckedAdd(s.Slashings[uint64(epoch)%c.EpochsPerSlashingsVector], v.EffectiveBalance, "slashings")
	if err != nil {
		return err
	}
	s.Slashings[uint64(epoch)%c.EpochsPerSlashingsVector] = sum
	decreaseBalance(s, slashed, v.EffectiveBalance/types.Gwei(c.MinSlashingPenaltyQuotientElectra))
	reward := v.EffectiveBalance / types.Gwei(c.WhistleblowerRewardQuotientElectra)
	if err := increaseBalance(s, getBeaconProposerIndex(c, s), reward); err != nil {
		return err
	}
	// A slashed proposer's blocks pay no builder.
	for i := range s.BuilderPendingPayments {
		if s.BuilderPendingPayments[i].ProposerIndex == slashed {
			s.BuilderPendingPayments[i] = izar.BuilderPendingPayment{}
		}
	}
	return nil
}

// checkIndexedAttestation is is_valid_indexed_attestation.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#is_valid_indexed_attestation
func (p *BlockProcessor) checkIndexedAttestation(attestation *heze.IndexedAttestation) error {
	indices := attestation.AttestingIndices
	for i := range indices {
		if i > 0 && indices[i] <= indices[i-1] {
			return errors.New("attesting indices are not sorted, or not unique")
		}
	}
	return p.verifyAll(indices, &attestation.Data, domainBeaconAttester, attestation.Data.Target.Epoch, attestation.Signature)
}

// getCommittees returns the committees of the previous or the current epoch.
func (p *BlockProcessor) getCommittees(epoch types.Epoch) *committees {
	if p.committees[epoch] == nil {
		p.committees[epoch] = p.cache.get(p.config, p.state, epoch)
	}
	return p.committees[epoch]
}

// getAttestingIndices returns the attesters in index order. It also makes process_attestation's checks on the
// committees and on the length of the aggregation bits.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/electra/beacon-chain.md#modified-get_attesting_indices
func (p *BlockProcessor) getAttestingIndices(attestation *heze.Attestation) ([]types.ValidatorIndex, error) {
	committees := p.getCommittees(attestation.Data.Target.Epoch)
	length := transition.BitlistLen(attestation.AggregationBits)
	var attesters []types.ValidatorIndex
	offset := uint64(0)
	for index := range uint64(len(attestation.CommitteeBits)) * 8 {
		if !transition.Bit(attestation.CommitteeBits, index) {
			continue
		}
		if index >= committees.perSlot {
			return nil, fmt.Errorf("attestation of committee %d, but a slot has %d", index, committees.perSlot)
		}
		committee, before := committees.get(attestation.Data.Slot, index), len(attesters)
		if offset+uint64(len(committee)) > length {
			return nil, fmt.Errorf("attestation has %d aggregation bits, too few for its committees", length)
		}
		for i, attester := range committee {
			if transition.Bit(attestation.AggregationBits, offset+uint64(i)) {
				attesters = append(attesters, attester)
			}
		}
		if len(attesters) == before {
			return nil, fmt.Errorf("attestation has no attester in committee %d", index)
		}
		offset += uint64(len(committee))
	}
	if length != offset {
		return nil, fmt.Errorf("attestation has %d aggregation bits, but its committees have %d members", length, offset)
	}
	slices.Sort(attesters)
	return attesters, nil
}

// isAttestationSameSlot reports whether the vote is for the block of its own slot.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/beacon-chain.md#new-is_attestation_same_slot
func isAttestationSameSlot(c *types.Config, s *heze.BeaconState, data *izar.AttestationData) (bool, error) {
	if data.Slot == 0 {
		return true, nil
	}
	root, err := getBlockRootAtSlot(c, s, data.Slot)
	if err != nil {
		return false, err
	}
	previous, err := getBlockRootAtSlot(c, s, data.Slot-1)
	return data.BeaconBlockRoot == root && data.BeaconBlockRoot != previous, err
}

// getAttestationParticipationFlags is get_attestation_participation_flag_indices, but returns the flags as one mask.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/beacon-chain.md#modified-get_attestation_participation_flag_indices
func getAttestationParticipationFlags(c *types.Config, s *heze.BeaconState, data *izar.AttestationData, sameSlot bool,
	parentSlot types.Slot) (types.ParticipationFlags, error) {
	justified := s.PreviousJustifiedCheckpoint
	if data.Target.Epoch == getCurrentEpoch(c, s) {
		justified = s.CurrentJustifiedCheckpoint
	}
	if data.Source != justified {
		return 0, errors.New("attestation source is not the justified checkpoint")
	}
	target, err := getBlockRoot(c, s, data.Target.Epoch)
	if err != nil {
		return 0, err
	}
	head, err := getBlockRootAtSlot(c, s, data.Slot)
	if err != nil {
		return 0, err
	}
	payloadMatches := true
	if sameSlot && data.Index != 0 {
		return 0, fmt.Errorf("same-slot attestation has index %d, want 0", data.Index)
	} else if !sameSlot {
		available := transition.Bit(s.ExecutionPayloadAvailability, uint64(parentSlot)%c.SlotsPerHistoricalRoot)
		payloadMatches = (data.Index == 1) == available
	}

	var flags types.ParticipationFlags
	delay := uint64(s.Slot - data.Slot)
	if delay <= transition.IntegerSquareroot(c.SlotsPerEpoch) {
		flags |= 1 << TimelySourceFlagIndex
	}
	if data.Target.Root == target {
		flags |= 1 << TimelyTargetFlagIndex
		if data.BeaconBlockRoot == head && payloadMatches && delay == c.MinAttestationInclusionDelay {
			flags |= 1 << TimelyHeadFlagIndex
		}
	}
	return flags, nil
}

// ProcessAttestation takes the slot of the block's parent.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/beacon-chain.md#modified-process_attestation
func (p *BlockProcessor) ProcessAttestation(attestation *heze.Attestation, parentSlot types.Slot) error {
	c, s, data := p.config, p.state, &attestation.Data
	current := getCurrentEpoch(c, s)
	switch {
	case data.Target.Epoch != getPreviousEpoch(c, s) && data.Target.Epoch != current:
		return fmt.Errorf("attestation's target epoch %d is not the previous or the current", data.Target.Epoch)
	case data.Target.Epoch != computeEpochAtSlot(c, data.Slot):
		return fmt.Errorf("attestation's target epoch %d does not have its slot %d", data.Target.Epoch, data.Slot)
	// The target epoch is at most the current one, so the slot is too low to overflow.
	case uint64(data.Slot)+c.MinAttestationInclusionDelay > uint64(s.Slot):
		return fmt.Errorf("attestation of slot %d at slot %d, too early", data.Slot, s.Slot)
	case data.Index >= 2:
		return fmt.Errorf("attestation has index %d, want 0 or 1", data.Index)
	}
	attesters, err := p.getAttestingIndices(attestation)
	if err != nil {
		return err
	}
	sameSlot, err := isAttestationSameSlot(c, s, data)
	if err != nil {
		return err
	}
	flags, err := getAttestationParticipationFlags(c, s, data, sameSlot, parentSlot)
	if err != nil {
		return err
	}
	if err := p.checkIndexedAttestation(&heze.IndexedAttestation{AttestingIndices: attesters, Data: *data, Signature: attestation.Signature}); err != nil {
		return err
	}

	participation, payment := s.PreviousEpochParticipation, &s.BuilderPendingPayments[uint64(data.Slot)%c.SlotsPerEpoch]
	if data.Target.Epoch == current {
		participation = s.CurrentEpochParticipation
		payment = &s.BuilderPendingPayments[c.SlotsPerEpoch+uint64(data.Slot)%c.SlotsPerEpoch]
	}
	perIncrement := getBaseRewardPerIncrement(c, p.active)
	var numerator types.Gwei
	for _, index := range attesters {
		before, balance := participation[index], s.Validators[index].EffectiveBalance
		participation[index] |= flags
		for flag, weight := range participationFlagWeights {
			if (flags&^before)>>flag&1 == 1 {
				numerator += balance / c.EffectiveBalanceIncrement * perIncrement * weight
			}
		}
		if before == 0 && flags != 0 && sameSlot && payment.Withdrawal.Amount > 0 {
			payment.Weight += balance
		}
	}
	const denominator = (weightDenominator - proposerWeight) * weightDenominator / proposerWeight
	return increaseBalance(s, getBeaconProposerIndex(c, s), numerator/denominator)
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/electra/beacon-chain.md#modified-process_voluntary_exit
func (p *BlockProcessor) ProcessVoluntaryExit(signed *heze.SignedVoluntaryExit) error {
	c, s, exit := p.config, p.state, &signed.Message
	if uint64(exit.ValidatorIndex) >= uint64(len(s.Validators)) {
		return fmt.Errorf("unknown validator %d", exit.ValidatorIndex)
	}
	v, epoch := &s.Validators[exit.ValidatorIndex], getCurrentEpoch(c, s)
	if !canExit(c, v, epoch) || epoch < exit.Epoch {
		return fmt.Errorf("validator %d cannot exit yet, or has already", exit.ValidatorIndex)
	}
	pending, err := getPendingBalanceToWithdraw(s, exit.ValidatorIndex)
	if err != nil {
		return err
	}
	if pending != 0 {
		return fmt.Errorf("validator %d has pending withdrawals", exit.ValidatorIndex)
	}
	// Exits stay valid in later forks, so their domain is always of Capella.
	domain := transition.ComputeDomain(domainVoluntaryExit, c.ForkVersion(types.Capella), s.GenesisValidatorsRoot)
	if err := p.verifyOne(v.Pubkey, exit, domain, signed.Signature); err != nil {
		return err
	}
	return initiateValidatorExit(c, s, p.active, exit.ValidatorIndex)
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/capella/beacon-chain.md#new-process_bls_to_execution_change
func (p *BlockProcessor) ProcessBLSToExecutionChange(signed *heze.SignedBLSToExecutionChange) error {
	c, s, change := p.config, p.state, &signed.Message
	if uint64(change.ValidatorIndex) >= uint64(len(s.Validators)) {
		return fmt.Errorf("unknown validator %d", change.ValidatorIndex)
	}
	credentials := &s.Validators[change.ValidatorIndex].WithdrawalCredentials
	want := sha256.Sum256(change.FromBLSPubkey[:])
	want[0] = blsWithdrawalPrefix
	if *credentials != want {
		return fmt.Errorf("validator %d does not withdraw with this BLS key", change.ValidatorIndex)
	}
	// The changes are valid in every fork, so their domain is of the first.
	domain := transition.ComputeDomain(domainBLSToExecutionChange, c.ForkVersion(types.Phase0), s.GenesisValidatorsRoot)
	if err := p.verifyOne(change.FromBLSPubkey, change, domain, signed.Signature); err != nil {
		return err
	}
	*credentials = [32]byte{eth1WithdrawalPrefix}
	copy(credentials[12:], change.ToExecutionAddress[:])
	return nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/beacon-chain.md#new-process_payload_attestation
func (p *BlockProcessor) ProcessPayloadAttestation(attestation *heze.PayloadAttestation) error {
	c, s, data := p.config, p.state, &attestation.Data
	if data.BeaconBlockRoot != s.LatestBlockHeader.ParentRoot {
		return errors.New("payload attestation is not for the parent block")
	}
	if s.Slot == 0 || data.Slot != s.Slot-1 {
		return fmt.Errorf("payload attestation of slot %d at slot %d", data.Slot, s.Slot)
	}
	// This is the spec's get_ptc. The window starts at the previous epoch.
	epoch := computeEpochAtSlot(c, data.Slot)
	if epoch < c.ForkEpoch(types.Gloas) {
		return fmt.Errorf("payload attestation of slot %d, before there were any", data.Slot)
	}
	committee := s.PTCWindow[uint64(epoch+1-getCurrentEpoch(c, s))*c.SlotsPerEpoch+uint64(data.Slot)%c.SlotsPerEpoch]
	// A validator that has more than one seat signs once for each.
	var attesters []types.ValidatorIndex
	for seat, index := range committee {
		if transition.Bit(attestation.AggregationBits, uint64(seat)) {
			attesters = append(attesters, index)
		}
	}
	return p.verifyAll(attesters, data, domainPTCAttester, epoch, attestation.Signature)
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/altair/beacon-chain.md#sync-aggregate-processing
func (p *BlockProcessor) ProcessSyncAggregate(aggregate *heze.SyncAggregate) error {
	c, s := p.config, p.state
	committee := s.CurrentSyncCommittee.Pubkeys
	var participants []types.BLSPubkey
	for i, pubkey := range committee {
		if transition.Bit(aggregate.SyncCommitteeBits, uint64(i)) {
			participants = append(participants, pubkey)
		}
	}
	slot := max(s.Slot, 1) - 1
	root, err := getBlockRootAtSlot(c, s, slot)
	if err != nil {
		return err
	}
	message := signingRoot(root, getDomain(s, domainSyncCommittee, computeEpochAtSlot(c, slot)))
	if err := VerifySyncAggregate(p.verify, participants, message, aggregate.SyncCommitteeSignature); err != nil {
		return err
	}

	totalBaseRewards := getBaseRewardPerIncrement(c, p.active) * (p.active / c.EffectiveBalanceIncrement)
	perSlot := totalBaseRewards * syncRewardWeight / weightDenominator / types.Gwei(c.SlotsPerEpoch)
	participantReward := perSlot / types.Gwei(c.SyncCommitteeSize)
	proposerReward := participantReward * proposerWeight / (weightDenominator - proposerWeight)
	p.lookUp(committee)
	proposer := getBeaconProposerIndex(c, s)
	for i, pubkey := range committee {
		index, ok := p.findValidator(pubkey)
		if !ok {
			return fmt.Errorf("sync committee member %x is not a validator", pubkey)
		}
		if !transition.Bit(aggregate.SyncCommitteeBits, uint64(i)) {
			decreaseBalance(s, index, participantReward)
			continue
		}
		if err := increaseBalance(s, index, participantReward); err != nil {
			return err
		}
		if err := increaseBalance(s, proposer, proposerReward); err != nil {
			return err
		}
	}
	return nil
}
