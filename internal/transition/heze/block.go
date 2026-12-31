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
	// Rewards is what the block has paid its proposer so far.
	Rewards transition.BlockRewards

	committees map[types.Epoch]*Committees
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
		committees: map[types.Epoch]*Committees{}, validators: map[types.BLSPubkey]int{},
		registrations: map[types.ValidatorIndex]int{}, registeredKeys: map[pqKey]int{},
	}, err
}

// ApplyBlock applies a block to its parent's post state advanced to the block's slot, and checks the block's signature and
// state root. An error leaves the state partly changed.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/phase0/beacon-chain.md#beacon-chain-state-transition-function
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

// SelfBuiltBid returns the bid of a proposer for its own payload, which nobody signs.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/validator.md#signed-execution-payload-bid
func SelfBuiltBid(message izar.ExecutionPayloadBid) *heze.SignedExecutionPayloadBid {
	return &heze.SignedExecutionPayloadBid{Message: message, Signature: infinitySignature}
}

// Seal applies a block that has no signature yet to its parent's post state advanced to the block's slot, and gives the
// block its state root.
func Seal(c *types.Config, h *state.HezeHasher, cache *CommitteeCache, s *heze.BeaconState, block *heze.BeaconBlock, verify SignatureVerifier) error {
	body, err := c.SSZ().HashTreeRoot(&block.Body)
	if err != nil {
		return err
	}
	p, err := NewBlockProcessor(c, cache, s, verify)
	if err != nil {
		return err
	}
	if err := p.ProcessUnsigned(block, body); err != nil {
		return err
	}
	block.StateRoot, err = h.Root(s)
	return err
}

// ProcessBlock is process_block after a check of the block's signature. It takes the roots of the block and of its body,
// as a block of Gloas has other roots than what Heze's rules see of it.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/heze/beacon-chain.md#modified-process_block
func (p *BlockProcessor) ProcessBlock(block *heze.BeaconBlock, root, body types.Root, signature types.BLSSignature) error {
	if err := p.VerifyBlockSignature(block.ProposerIndex, root, signature); err != nil {
		return err
	}
	return p.ProcessUnsigned(block, body)
}

// VerifyBlockSignature takes the root of the block.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/phase0/beacon-chain.md#beacon-chain-state-transition-function
func (p *BlockProcessor) VerifyBlockSignature(proposer types.ValidatorIndex, root types.Root, signature types.BLSSignature) error {
	if uint64(proposer) >= uint64(len(p.state.Validators)) {
		return fmt.Errorf("unknown proposer %d", proposer)
	}
	message := signingRoot(root, getDomain(p.state, domainBeaconProposer, getCurrentEpoch(p.config, p.state)))
	if err := p.verify([]types.BLSPubkey{p.state.Validators[proposer].Pubkey}, message, signature); err != nil {
		return fmt.Errorf("block signature: %w", err)
	}
	return nil
}

// ProcessUnsigned is process_block, for a block without a signature. It takes the root of the block's body.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/heze/beacon-chain.md#modified-process_block
func (p *BlockProcessor) ProcessUnsigned(block *heze.BeaconBlock, body types.Root) error {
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
	if err := p.ProcessRandao(&block.Body); err != nil {
		return err
	}
	if err := p.ProcessOperations(&block.Body, parentSlot); err != nil {
		return err
	}
	if err := p.ProcessSyncAggregate(&block.Body.SyncAggregate); err != nil {
		return fmt.Errorf("sync aggregate: %w", err)
	}
	return nil
}

// ProcessBlockHeader takes the root of the block's body.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/phase0/beacon-chain.md#block-header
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

// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/fulu/beacon-chain.md#modified-get_beacon_proposer_index
func getBeaconProposerIndex(c *types.Config, s *heze.BeaconState) types.ValidatorIndex {
	return s.ProposerLookahead[uint64(s.Slot)%c.SlotsPerEpoch]
}

// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/beacon-chain.md#new-process_execution_payload_bid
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
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/beacon-chain.md#new-process_execution_payload_bid
func (p *BlockProcessor) checkBuilderBid(signed *heze.SignedExecutionPayloadBid) error {
	index := signed.Message.BuilderIndex
	if err := CheckBuilder(p.state, index); err != nil {
		return err
	}
	covered, err := CanBuilderCoverBid(p.config, p.state, index, signed.Message.Value)
	if err != nil {
		return err
	}
	if !covered {
		return fmt.Errorf("builder %d cannot cover its bid of %d", index, signed.Message.Value)
	}
	return VerifyExecutionPayloadBidSignature(p.config, p.state, signed, p.verify)
}

// CheckBuilder checks that index is a builder whose bids for payloads count.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/beacon-chain.md#new-process_execution_payload_bid
func CheckBuilder(s *heze.BeaconState, index types.BuilderIndex) error {
	if uint64(index) >= uint64(len(s.Builders)) {
		return fmt.Errorf("unknown builder %d", index)
	}
	if builder := &s.Builders[index]; !isActiveBuilder(s, builder) || builder.Version != payloadBuilderVersion {
		return fmt.Errorf("builder %d is not active, or not a payload builder", index)
	}
	return nil
}

// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/beacon-chain.md#new-can_builder_cover_bid
func CanBuilderCoverBid(c *types.Config, s *heze.BeaconState, index types.BuilderIndex, amount types.Gwei) (bool, error) {
	pending, err := getPendingBalanceToWithdrawForBuilder(s, index)
	if err != nil {
		return false, err
	}
	kept, err := transition.CheckedAdd(c.MinDepositAmount, pending, "builder's minimum balance")
	if err != nil {
		return false, err
	}
	balance := s.Builders[index].Balance
	return balance >= kept && balance-kept >= amount, nil
}

// BuilderBidLimit returns the number of bids that a builder may submit for each slot and parent.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/p2p-interface.md#new-get_builder_bid_limit
func BuilderBidLimit(s *heze.BeaconState, index types.BuilderIndex) (uint64, error) {
	pending, err := getPendingBalanceToWithdrawForBuilder(s, index)
	if err != nil {
		return 0, err
	}
	const ethToGwei = 1_000_000_000
	balance := s.Builders[index].Balance
	return uint64(balance-min(balance, pending)) / ethToGwei, nil
}

// VerifyExecutionPayloadBidSignature verifies the signature of a bid of a builder that the state has.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/beacon-chain.md#new-verify_execution_payload_bid_signature
func VerifyExecutionPayloadBidSignature(c *types.Config, s *heze.BeaconState, signed *heze.SignedExecutionPayloadBid, verify SignatureVerifier) error {
	domain := getDomain(s, domainBeaconBuilder, getCurrentEpoch(c, s))
	return reader(c, s, verify).verifyOne(s.Builders[signed.Message.BuilderIndex].Pubkey, &signed.Message, domain, signed.Signature)
}

// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/phase0/beacon-chain.md#randao
func (p *BlockProcessor) ProcessRandao(body *heze.BeaconBlockBody) error {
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

// ProcessOperations takes the slot of the block's parent, which only the rules of Gloas and later forks read.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/beacon-chain.md#modified-process_operations
func (p *BlockProcessor) ProcessOperations(body *heze.BeaconBlockBody, parentSlot types.Slot) error {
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

// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/phase0/beacon-chain.md#proposer-slashings
func (p *BlockProcessor) ProcessProposerSlashing(slashing *heze.ProposerSlashing) error {
	if err := CheckProposerSlashing(p.config, p.state, slashing); err != nil {
		return err
	}
	if err := VerifyProposerSlashingSignatures(p.config, p.state, slashing, p.verify); err != nil {
		return err
	}
	return p.slashValidator(slashing.SignedHeader1.Message.ProposerIndex, &p.Rewards.ProposerSlashings)
}

// CheckProposerSlashing makes process_proposer_slashing's checks that need no signature.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/phase0/beacon-chain.md#proposer-slashings
func CheckProposerSlashing(c *types.Config, s *heze.BeaconState, slashing *heze.ProposerSlashing) error {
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
	return nil
}

// VerifyProposerSlashingSignatures verifies the signatures of a slashing that CheckProposerSlashing accepted.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/phase0/beacon-chain.md#proposer-slashings
func VerifyProposerSlashingSignatures(c *types.Config, s *heze.BeaconState, slashing *heze.ProposerSlashing, verify SignatureVerifier) error {
	header := &slashing.SignedHeader1.Message
	domain := getDomain(s, domainBeaconProposer, computeEpochAtSlot(c, header.Slot))
	for _, signed := range []*heze.SignedBeaconBlockHeader{&slashing.SignedHeader1, &slashing.SignedHeader2} {
		if err := reader(c, s, verify).verifyOne(s.Validators[header.ProposerIndex].Pubkey, &signed.Message, domain, signed.Signature); err != nil {
			return err
		}
	}
	return nil
}

// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/phase0/beacon-chain.md#attester-slashings
func (p *BlockProcessor) ProcessAttesterSlashing(slashing *heze.AttesterSlashing) error {
	slashable, err := CheckAttesterSlashing(p.config, p.state, slashing)
	if err != nil {
		return err
	}
	if err := VerifyAttesterSlashingSignatures(p.config, p.state, slashing, p.verify); err != nil {
		return err
	}
	return each(slashable, func(index *types.ValidatorIndex) error { return p.slashValidator(*index, &p.Rewards.AttesterSlashings) })
}

// CheckAttesterSlashing makes process_attester_slashing's checks that need no signature, and returns the validators it
// slashes.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/phase0/beacon-chain.md#attester-slashings
func CheckAttesterSlashing(c *types.Config, s *heze.BeaconState, slashing *heze.AttesterSlashing) ([]types.ValidatorIndex, error) {
	first, second := &slashing.Attestation1, &slashing.Attestation2
	if !isSlashableAttestationData(&first.Data, &second.Data) {
		return nil, errors.New("attestations are not slashable")
	}
	for _, attestation := range []*heze.IndexedAttestation{first, second} {
		if err := checkAttestingIndices(s, attestation.AttestingIndices); err != nil {
			return nil, err
		}
	}
	var slashable []types.ValidatorIndex
	for _, index := range first.AttestingIndices {
		if _, both := slices.BinarySearch(second.AttestingIndices, index); both && isSlashableValidator(&s.Validators[index], getCurrentEpoch(c, s)) {
			slashable = append(slashable, index)
		}
	}
	if len(slashable) == 0 {
		return nil, errors.New("no attester is slashable")
	}
	return slashable, nil
}

// VerifyAttesterSlashingSignatures verifies the signatures of a slashing that CheckAttesterSlashing accepted.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/phase0/beacon-chain.md#attester-slashings
func VerifyAttesterSlashingSignatures(c *types.Config, s *heze.BeaconState, slashing *heze.AttesterSlashing, verify SignatureVerifier) error {
	for _, attestation := range []*heze.IndexedAttestation{&slashing.Attestation1, &slashing.Attestation2} {
		if err := VerifyIndexedAttestation(c, s, attestation, verify); err != nil {
			return err
		}
	}
	return nil
}

// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/phase0/beacon-chain.md#is_slashable_validator
func isSlashableValidator(v *heze.Validator, epoch types.Epoch) bool {
	return !v.Slashed && v.ActivationEpoch <= epoch && epoch < v.WithdrawableEpoch
}

// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/phase0/beacon-chain.md#is_slashable_attestation_data
func isSlashableAttestationData(first, second *izar.AttestationData) bool {
	doubleVote := *first != *second && first.Target.Epoch == second.Target.Epoch
	surroundVote := first.Source.Epoch < second.Source.Epoch && second.Target.Epoch < first.Target.Epoch
	return doubleVote || surroundVote
}

// slashValidator rewards the proposer as the whistleblower too, as every caller in the spec does.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/beacon-chain.md#modified-slash_validator
func (p *BlockProcessor) slashValidator(slashed types.ValidatorIndex, rewards *types.Gwei) error {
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
	*rewards += reward
	// A slashed proposer's blocks pay no builder.
	for i := range s.BuilderPendingPayments {
		if s.BuilderPendingPayments[i].ProposerIndex == slashed {
			s.BuilderPendingPayments[i] = izar.BuilderPendingPayment{}
		}
	}
	return nil
}

// checkAttestingIndices checks that indices are those of an indexed attestation: of validators, sorted, and each once.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/phase0/beacon-chain.md#is_valid_indexed_attestation
func checkAttestingIndices(s *heze.BeaconState, indices []types.ValidatorIndex) error {
	for i, index := range indices {
		if i > 0 && index <= indices[i-1] {
			return errors.New("attesting indices are not sorted, or not unique")
		}
		if uint64(index) >= uint64(len(s.Validators)) {
			return fmt.Errorf("unknown validator %d", index)
		}
	}
	return nil
}

// getCommittees returns the committees of the previous or the current epoch.
func (p *BlockProcessor) getCommittees(epoch types.Epoch) *Committees {
	if p.committees[epoch] == nil {
		p.committees[epoch] = p.cache.Get(p.config, p.state, epoch)
	}
	return p.committees[epoch]
}

// GetAttestingIndices returns the attesters in index order, given the committees of the target epoch. It also makes
// process_attestation's checks on the committees and on the length of the aggregation bits.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/electra/beacon-chain.md#modified-get_attesting_indices
func (cs *Committees) GetAttestingIndices(attestation *heze.Attestation) ([]types.ValidatorIndex, error) {
	length := transition.BitlistLen(attestation.AggregationBits)
	var attesters []types.ValidatorIndex
	offset := uint64(0)
	for index := range uint64(len(attestation.CommitteeBits)) * 8 {
		if !transition.Bit(attestation.CommitteeBits, index) {
			continue
		}
		if index >= cs.perSlot {
			return nil, fmt.Errorf("attestation of committee %d, but a slot has %d", index, cs.perSlot)
		}
		committee, before := cs.get(attestation.Data.Slot, index), len(attesters)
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
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/beacon-chain.md#new-is_attestation_same_slot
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

// getAttestationParticipationFlags is get_attestation_participation_flag_indices, but returns the flags as one mask. In
// Fulu a vote is for a block and its payload at once.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/beacon-chain.md#modified-get_attestation_participation_flag_indices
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
	payloadMatches, votesOnPayload := true, !beforeGloas(c, s)
	if sameSlot && data.Index != 0 {
		return 0, fmt.Errorf("same-slot attestation has index %d, want 0", data.Index)
	} else if votesOnPayload && !sameSlot {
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
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/beacon-chain.md#modified-process_attestation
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
	case data.Index >= 2 || data.Index == 1 && beforeGloas(c, s):
		return fmt.Errorf("attestation has index %d", data.Index)
	}
	attesters, err := p.getCommittees(attestation.Data.Target.Epoch).GetAttestingIndices(attestation)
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
	if err := VerifyIndexedAttestation(c, s, &heze.IndexedAttestation{AttestingIndices: attesters, Data: *data, Signature: attestation.Signature}, p.verify); err != nil {
		return err
	}

	participation, slot := s.PreviousEpochParticipation, uint64(data.Slot)%c.SlotsPerEpoch
	if data.Target.Epoch == current {
		participation, slot = s.CurrentEpochParticipation, slot+c.SlotsPerEpoch
	}
	// The builder that a vote for the block of its own slot counts for. States of Fulu have none.
	var payment *izar.BuilderPendingPayment
	if sameSlot && !beforeGloas(c, s) && s.BuilderPendingPayments[slot].Withdrawal.Amount > 0 {
		payment = &s.BuilderPendingPayments[slot]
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
		if before == 0 && flags != 0 && payment != nil {
			payment.Weight += balance
		}
	}
	const denominator = (weightDenominator - proposerWeight) * weightDenominator / proposerWeight
	p.Rewards.Attestations += numerator / denominator
	return increaseBalance(s, getBeaconProposerIndex(c, s), numerator/denominator)
}

// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/electra/beacon-chain.md#modified-process_voluntary_exit
func (p *BlockProcessor) ProcessVoluntaryExit(signed *heze.SignedVoluntaryExit) error {
	c, s, exit := p.config, p.state, &signed.Message
	if uint64(exit.ValidatorIndex) >= uint64(len(s.Validators)) {
		return fmt.Errorf("unknown validator %d", exit.ValidatorIndex)
	}
	v, epoch := &s.Validators[exit.ValidatorIndex], getCurrentEpoch(c, s)
	if !canExit(c, v, epoch) || epoch < exit.Epoch {
		return fmt.Errorf("validator %d cannot exit yet, or has already", exit.ValidatorIndex)
	}
	pending, err := GetPendingBalanceToWithdraw(s, exit.ValidatorIndex)
	if err != nil {
		return err
	}
	if pending != 0 {
		return fmt.Errorf("validator %d has pending withdrawals", exit.ValidatorIndex)
	}
	if err := VerifyVoluntaryExitSignature(c, s, signed, p.verify); err != nil {
		return err
	}
	return initiateValidatorExit(c, s, p.active, exit.ValidatorIndex)
}

// VerifyVoluntaryExitSignature verifies the signature of an exit of a validator that the state has.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/deneb/beacon-chain.md#modified-process_voluntary_exit
func VerifyVoluntaryExitSignature(c *types.Config, s *heze.BeaconState, signed *heze.SignedVoluntaryExit, verify SignatureVerifier) error {
	// Exits stay valid in later forks, so their domain is always of Capella.
	domain := transition.ComputeDomain(domainVoluntaryExit, c.ForkVersion(types.Capella), s.GenesisValidatorsRoot)
	return reader(c, s, verify).verifyOne(s.Validators[signed.Message.ValidatorIndex].Pubkey, &signed.Message, domain, signed.Signature)
}

// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/capella/beacon-chain.md#new-process_bls_to_execution_change
func (p *BlockProcessor) ProcessBLSToExecutionChange(signed *heze.SignedBLSToExecutionChange) error {
	change := &signed.Message
	if err := CheckBLSToExecutionChange(p.state, change); err != nil {
		return err
	}
	if err := VerifyBLSToExecutionChangeSignature(p.config, p.state, signed, p.verify); err != nil {
		return err
	}
	credentials := &p.state.Validators[change.ValidatorIndex].WithdrawalCredentials
	*credentials = [32]byte{eth1WithdrawalPrefix}
	copy(credentials[12:], change.ToExecutionAddress[:])
	return nil
}

// CheckBLSToExecutionChange makes process_bls_to_execution_change's checks that need no signature.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/capella/beacon-chain.md#new-process_bls_to_execution_change
func CheckBLSToExecutionChange(s *heze.BeaconState, change *heze.BLSToExecutionChange) error {
	if uint64(change.ValidatorIndex) >= uint64(len(s.Validators)) {
		return fmt.Errorf("unknown validator %d", change.ValidatorIndex)
	}
	want := sha256.Sum256(change.FromBLSPubkey[:])
	want[0] = blsWithdrawalPrefix
	if s.Validators[change.ValidatorIndex].WithdrawalCredentials != want {
		return fmt.Errorf("validator %d does not withdraw with this BLS key", change.ValidatorIndex)
	}
	return nil
}

// VerifyBLSToExecutionChangeSignature verifies the signature of a change.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/capella/beacon-chain.md#new-process_bls_to_execution_change
func VerifyBLSToExecutionChangeSignature(c *types.Config, s *heze.BeaconState, signed *heze.SignedBLSToExecutionChange, verify SignatureVerifier) error {
	// The changes are valid in every fork, so their domain is of the first.
	domain := transition.ComputeDomain(domainBLSToExecutionChange, c.ForkVersion(types.Phase0), s.GenesisValidatorsRoot)
	return reader(c, s, verify).verifyOne(signed.Message.FromBLSPubkey, &signed.Message, domain, signed.Signature)
}

// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/beacon-chain.md#new-process_payload_attestation
func (p *BlockProcessor) ProcessPayloadAttestation(attestation *heze.PayloadAttestation) error {
	c, s, data := p.config, p.state, &attestation.Data
	if data.BeaconBlockRoot != s.LatestBlockHeader.ParentRoot {
		return errors.New("payload attestation is not for the parent block")
	}
	if s.Slot == 0 || data.Slot != s.Slot-1 {
		return fmt.Errorf("payload attestation of slot %d at slot %d", data.Slot, s.Slot)
	}
	epoch := computeEpochAtSlot(c, data.Slot)
	committee, ok := PTC(c, s, data.Slot)
	if !ok {
		return fmt.Errorf("payload attestation of slot %d, before there were any", data.Slot)
	}
	// A validator that has more than one seat signs once for each.
	var attesters []types.ValidatorIndex
	for seat, index := range committee {
		if transition.Bit(attestation.AggregationBits, uint64(seat)) {
			attesters = append(attesters, index)
		}
	}
	return p.verifyAll(attesters, data, domainPTCAttester, epoch, attestation.Signature)
}

// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/altair/beacon-chain.md#sync-aggregate-processing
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

	participantReward := p.syncReward()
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
		p.Rewards.SyncAggregate += proposerReward
	}
	return nil
}

// syncReward is what a sync committee member gets for a slot, or loses if it does not take part.
func (p *BlockProcessor) syncReward() types.Gwei {
	c := p.config
	totalBaseRewards := getBaseRewardPerIncrement(c, p.active) * (p.active / c.EffectiveBalanceIncrement)
	perSlot := totalBaseRewards * syncRewardWeight / weightDenominator / types.Gwei(c.SlotsPerEpoch)
	return perSlot / types.Gwei(c.SyncCommitteeSize)
}

// SyncCommitteeRewards returns what a sync aggregate pays each member of the committee, which is negative if it costs the
// member. A validator may have several places, which add up. The proposer's share is not in it.
func (p *BlockProcessor) SyncCommitteeRewards(aggregate *heze.SyncAggregate) (map[types.ValidatorIndex]int64, error) {
	committee, reward := p.state.CurrentSyncCommittee.Pubkeys, int64(p.syncReward()) //nolint:gosec // It is far less than there is ether.
	p.lookUp(committee)
	rewards := map[types.ValidatorIndex]int64{}
	for i, pubkey := range committee {
		index, ok := p.findValidator(pubkey)
		if !ok {
			return nil, fmt.Errorf("sync committee member %x is not a validator", pubkey)
		}
		if transition.Bit(aggregate.SyncCommitteeBits, uint64(i)) {
			rewards[index] += reward
		} else {
			rewards[index] -= reward
		}
	}
	return rewards, nil
}
