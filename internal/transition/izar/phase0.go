// Package izar is the Izar fork's state transition. Izar builds on every fork before it, so each file
// holds the functions of the fork that last changed them at the pinned spec, in their latest form:
// a function from altair.go that calls one Bellatrix changed calls Bellatrix's.
package izar

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"slices"

	"github.com/geanlabs/gean/internal/state"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

const genesisEpoch types.Epoch = 0

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#integer_squareroot
func integerSquareroot(n uint64) uint64 {
	if n == math.MaxUint64 {
		return math.MaxUint32
	}
	x := n
	y := (x + 1) / 2
	for y < x {
		x = y
		y = (x + n/x) / 2
	}
	return x
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#compute_epoch_at_slot
func ComputeEpochAtSlot(c *types.Config, slot types.Slot) types.Epoch {
	return types.Epoch(uint64(slot) / c.SlotsPerEpoch)
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#compute_start_slot_at_epoch
func ComputeStartSlotAtEpoch(c *types.Config, epoch types.Epoch) types.Slot {
	return types.Slot(uint64(epoch) * c.SlotsPerEpoch)
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#compute_activation_exit_epoch
func computeActivationExitEpoch(c *types.Config, epoch types.Epoch) types.Epoch {
	return epoch + 1 + types.Epoch(c.MaxSeedLookahead)
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#get_current_epoch
func getCurrentEpoch(c *types.Config, s *izar.BeaconState) types.Epoch {
	return ComputeEpochAtSlot(c, s.Slot)
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#get_previous_epoch
func getPreviousEpoch(c *types.Config, s *izar.BeaconState) types.Epoch {
	current := getCurrentEpoch(c, s)
	if current == genesisEpoch {
		return genesisEpoch
	}
	return current - 1
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#get_block_root
func getBlockRoot(c *types.Config, s *izar.BeaconState, epoch types.Epoch) (types.Root, error) {
	return getBlockRootAtSlot(c, s, ComputeStartSlotAtEpoch(c, epoch))
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#get_block_root_at_slot
func getBlockRootAtSlot(c *types.Config, s *izar.BeaconState, slot types.Slot) (types.Root, error) {
	if slot >= s.Slot || uint64(s.Slot) > uint64(slot)+c.SlotsPerHistoricalRoot {
		return types.Root{}, fmt.Errorf("no block root for slot %d at slot %d", slot, s.Slot)
	}
	return s.BlockRoots[uint64(slot)%c.SlotsPerHistoricalRoot], nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#is_active_validator
func isActiveValidator(v *izar.Validator, epoch types.Epoch) bool {
	return v.ActivationEpoch <= epoch && epoch < v.ExitEpoch
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#is_eligible_for_activation
func isEligibleForActivation(s *izar.BeaconState, v *izar.Validator) bool {
	return v.ActivationEligibilityEpoch <= s.FinalizedCheckpoint.Epoch &&
		v.ActivationEpoch == types.FarFutureEpoch
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#get_total_balance
func getTotalBalance(c *types.Config, s *izar.BeaconState, indices []types.ValidatorIndex) (types.Gwei, error) {
	var total types.Gwei
	for _, index := range indices {
		var err error
		if total, err = checkedAdd(total, s.Validators[index].EffectiveBalance, "total balance"); err != nil {
			return 0, err
		}
	}
	return max(c.EffectiveBalanceIncrement, total), nil
}

// getTotalActiveBalance is the balance of the current epoch's attesting set, which is what Izar's
// get_active_validator_indices returns. getTotalActiveStake counts every active validator.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#get_total_active_balance
func getTotalActiveBalance(c *types.Config, s *izar.BeaconState) (types.Gwei, error) {
	set, err := GetAttestingSet(s, getCurrentEpoch(c, s))
	if err != nil {
		return 0, err
	}
	// A sum needs no order. Every exit asks for this one, so it skips sorting the set.
	return getTotalBalance(c, s, slices.Concat(set.Core, set.Orbit))
}

// getCommitteeCountPerSlot takes the size of the epoch's attesting set.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#get_committee_count_per_slot
func getCommitteeCountPerSlot(c *types.Config, active uint64) uint64 {
	return max(1, min(c.MaxCommitteesPerSlot, active/c.SlotsPerEpoch/c.TargetCommitteeSize))
}

// GetBeaconCommittees returns get_beacon_committee for each committee of slot, in order, so the
// epoch's attesting set and seed are read once.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#get_beacon_committee
func GetBeaconCommittees(c *types.Config, s *izar.BeaconState, slot types.Slot) ([][]types.ValidatorIndex, error) {
	epoch := ComputeEpochAtSlot(c, slot)
	indices, err := getActiveValidatorIndices(s, epoch)
	if err != nil {
		return nil, err
	}
	seed := getSeed(c, s, epoch, domainBeaconAttester)
	perSlot := getCommitteeCountPerSlot(c, uint64(len(indices)))
	shuffle := newShuffler(c, uint64(len(indices)), seed)
	committees := make([][]types.ValidatorIndex, perSlot)
	for i := range committees {
		committees[i] = computeCommittee(shuffle, indices,
			uint64(slot)%c.SlotsPerEpoch*perSlot+uint64(i), perSlot*c.SlotsPerEpoch)
	}
	return committees, nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#increase_balance
func increaseBalance(s *izar.BeaconState, index types.ValidatorIndex, delta types.Gwei) {
	s.Balances[index] += delta
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#decrease_balance
func decreaseBalance(s *izar.BeaconState, index types.ValidatorIndex, delta types.Gwei) {
	s.Balances[index] -= min(delta, s.Balances[index])
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#helpers-2
func getFinalityDelay(c *types.Config, s *izar.BeaconState) (types.Epoch, error) {
	previous := getPreviousEpoch(c, s)
	if s.FinalizedCheckpoint.Epoch > previous {
		return 0, fmt.Errorf("finalized epoch %d is after the previous epoch %d",
			s.FinalizedCheckpoint.Epoch, previous)
	}
	return previous - s.FinalizedCheckpoint.Epoch, nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#helpers-2
func isInInactivityLeak(c *types.Config, s *izar.BeaconState) (bool, error) {
	delay, err := getFinalityDelay(c, s)
	if err != nil {
		return false, err
	}
	return uint64(delay) > c.MinEpochsToInactivityPenalty, nil
}

// The justification bits, as bit masks: bit i is the epoch i epochs before the current one.
const (
	bitsPrevious3 = 0b1110 // bits[1:4]
	bitsPrevious2 = 0b0110 // bits[1:3]
	bitsCurrent3  = 0b0111 // bits[0:3]
	bitsCurrent2  = 0b0011 // bits[0:2]
)

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#justification-and-finalization
func weighJustificationAndFinalization(c *types.Config, s *izar.BeaconState, totalActiveBalance,
	previousEpochTargetBalance, currentEpochTargetBalance types.Gwei) error {
	previousEpoch := getPreviousEpoch(c, s)
	currentEpoch := getCurrentEpoch(c, s)
	oldPreviousJustified := s.PreviousJustifiedCheckpoint
	oldCurrentJustified := s.CurrentJustifiedCheckpoint

	s.PreviousJustifiedCheckpoint = s.CurrentJustifiedCheckpoint
	bits := (s.JustificationBits[0] << 1) & 0b1111
	if previousEpochTargetBalance*3 >= totalActiveBalance*2 {
		root, err := getBlockRoot(c, s, previousEpoch)
		if err != nil {
			return err
		}
		s.CurrentJustifiedCheckpoint = izar.Checkpoint{Epoch: previousEpoch, Root: root}
		bits |= 0b0010
	}
	if currentEpochTargetBalance*3 >= totalActiveBalance*2 {
		root, err := getBlockRoot(c, s, currentEpoch)
		if err != nil {
			return err
		}
		s.CurrentJustifiedCheckpoint = izar.Checkpoint{Epoch: currentEpoch, Root: root}
		bits |= 0b0001
	}
	s.JustificationBits[0] = bits

	if bits&bitsPrevious3 == bitsPrevious3 && oldPreviousJustified.Epoch+3 == currentEpoch {
		s.FinalizedCheckpoint = oldPreviousJustified
	}
	if bits&bitsPrevious2 == bitsPrevious2 && oldPreviousJustified.Epoch+2 == currentEpoch {
		s.FinalizedCheckpoint = oldPreviousJustified
	}
	if bits&bitsCurrent3 == bitsCurrent3 && oldCurrentJustified.Epoch+2 == currentEpoch {
		s.FinalizedCheckpoint = oldCurrentJustified
	}
	if bits&bitsCurrent2 == bitsCurrent2 && oldCurrentJustified.Epoch+1 == currentEpoch {
		s.FinalizedCheckpoint = oldCurrentJustified
	}
	return nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#slashings-balances-updates
func ProcessSlashingsReset(c *types.Config, s *izar.BeaconState) error {
	nextEpoch := uint64(getCurrentEpoch(c, s)) + 1
	s.Slashings[nextEpoch%c.EpochsPerSlashingsVector] = 0
	return nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#randao-mixes-updates
func ProcessRandaoMixesReset(c *types.Config, s *izar.BeaconState) error {
	currentEpoch := getCurrentEpoch(c, s)
	nextEpoch := uint64(currentEpoch) + 1
	s.RandaoMixes[nextEpoch%c.EpochsPerHistoricalVector] = GetRandaoMix(c, s, currentEpoch)
	return nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#get_randao_mix
func GetRandaoMix(c *types.Config, s *izar.BeaconState, epoch types.Epoch) [32]byte {
	return s.RandaoMixes[uint64(epoch)%c.EpochsPerHistoricalVector]
}

var (
	domainBeaconProposer = [4]byte{0x00, 0x00, 0x00, 0x00}
	domainBeaconAttester = [4]byte{0x01, 0x00, 0x00, 0x00}
)

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#get_seed
func getSeed(c *types.Config, s *izar.BeaconState, epoch types.Epoch, domain [4]byte) [32]byte {
	// Adding EPOCHS_PER_HISTORICAL_VECTOR keeps the subtraction from underflowing near genesis.
	mix := GetRandaoMix(c, s, epoch+types.Epoch(c.EpochsPerHistoricalVector-c.MinSeedLookahead-1))
	var input [4 + 8 + 32]byte
	copy(input[:4], domain[:])
	binary.LittleEndian.PutUint64(input[4:12], uint64(epoch))
	copy(input[12:], mix[:])
	return sha256.Sum256(input[:])
}

// shuffler computes shuffled indices of one list, keeping the hashes that one index shares with the
// others. An empty list has no index to shuffle.
type shuffler struct {
	count  uint64
	input  [32 + 1 + 8]byte
	rounds []shuffleRound
}

type shuffleRound struct {
	number byte
	pivot  uint64
	// sources holds the hash of each bucket of 256 positions once it is needed.
	sources []*[32]byte
}

func newShuffler(c *types.Config, count uint64, seed [32]byte) *shuffler {
	if count == 0 {
		return &shuffler{}
	}
	s := &shuffler{count: count, rounds: make([]shuffleRound, c.ShuffleRoundCount)}
	copy(s.input[:32], seed[:])
	for n := range c.ShuffleRoundCount {
		s.input[32] = byte(n)
		hash := sha256.Sum256(s.input[:33])
		s.rounds[n] = shuffleRound{
			number:  byte(n),
			pivot:   binary.LittleEndian.Uint64(hash[:8]) % count,
			sources: make([]*[32]byte, (count+255)/256),
		}
	}
	return s
}

// shuffledIndex runs the swap-or-not rounds on index alone. The spec writes it as one entry
// of compute_shuffled_permutation, which gives the same position but shuffles every index to find
// it. Callers pass an index below the count, as the spec asserts.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#compute_shuffled_index
func (s *shuffler) shuffledIndex(index uint64) uint64 {
	for i := range s.rounds {
		round := &s.rounds[i]
		flip := (round.pivot + s.count - index) % s.count
		position := max(index, flip)
		source := s.source(round, position/256)
		if source[(position%256)/8]>>(position%8)&1 == 1 {
			index = flip
		}
	}
	return index
}

func (s *shuffler) source(round *shuffleRound, bucket uint64) *[32]byte {
	hash := &round.sources[bucket]
	if *hash == nil {
		s.input[32] = round.number
		// The hash takes the bucket as 4 bytes. Positions are below VALIDATOR_REGISTRY_LIMIT,
		// 2**40, so the bucket fits; it is written as 8 bytes and the low 4 hashed.
		binary.LittleEndian.PutUint64(s.input[33:], bucket)
		sum := sha256.Sum256(s.input[:37])
		*hash = &sum
	}
	return *hash
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#compute_committee
func computeCommittee(shuffle *shuffler, indices []types.ValidatorIndex, index, count uint64) []types.ValidatorIndex {
	n := uint64(len(indices))
	start := n * index / count
	end := n * (index + 1) / count
	committee := make([]types.ValidatorIndex, 0, end-start)
	for i := start; i < end; i++ {
		committee = append(committee, indices[shuffle.shuffledIndex(i)])
	}
	return committee
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#block-header
func ProcessBlockHeader(c *types.Config, s *izar.BeaconState, block *izar.BeaconBlock) error {
	if block.Slot != s.Slot {
		return fmt.Errorf("block slot %d at state slot %d", block.Slot, s.Slot)
	}
	if block.Slot <= s.LatestBlockHeader.Slot {
		return fmt.Errorf("block slot %d is not after the latest block's %d", block.Slot, s.LatestBlockHeader.Slot)
	}
	if proposer := getBeaconProposerIndex(c, s); block.ProposerIndex != proposer {
		return fmt.Errorf("block proposer %d, want %d", block.ProposerIndex, proposer)
	}
	parentRoot, err := c.SSZ().HashTreeRoot(&s.LatestBlockHeader)
	if err != nil {
		return err
	}
	if block.ParentRoot != parentRoot {
		return fmt.Errorf("block parent root %x, want %x", block.ParentRoot, parentRoot)
	}
	bodyRoot, err := c.SSZ().HashTreeRoot(&block.Body)
	if err != nil {
		return err
	}
	// The state root stays zero until the next process_slot fills it in, as a state cannot contain
	// its own root.
	s.LatestBlockHeader = izar.BeaconBlockHeader{
		Slot:          block.Slot,
		ProposerIndex: block.ProposerIndex,
		ParentRoot:    block.ParentRoot,
		BodyRoot:      bodyRoot,
	}
	if s.Validators[block.ProposerIndex].Slashed {
		return fmt.Errorf("proposer %d is slashed", block.ProposerIndex)
	}
	return nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#get_domain
func getDomain(s *izar.BeaconState, domainType [4]byte, epoch types.Epoch) types.Domain {
	version := s.Fork.CurrentVersion
	if epoch < s.Fork.Epoch {
		version = s.Fork.PreviousVersion
	}
	return computeDomain(domainType, version, s.GenesisValidatorsRoot)
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#compute_domain
func computeDomain(domainType [4]byte, version types.Version, genesisValidatorsRoot types.Root) types.Domain {
	root := types.ComputeForkDataRoot(version, genesisValidatorsRoot)
	var domain types.Domain
	copy(domain[:4], domainType[:])
	copy(domain[4:], root[:28])
	return domain
}

// ProcessSlots advances the state to slot, running epoch processing at each epoch's last slot.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#beacon-chain-state-transition-function
func ProcessSlots(c *types.Config, h *state.Hasher, s *izar.BeaconState, slot types.Slot) error {
	if s.Slot >= slot {
		return fmt.Errorf("process slots to %d from slot %d", slot, s.Slot)
	}
	for s.Slot < slot {
		if err := processSlot(c, h, s); err != nil {
			return err
		}
		if (uint64(s.Slot)+1)%c.SlotsPerEpoch == 0 {
			if err := processEpoch(c, s); err != nil {
				return fmt.Errorf("epoch %d: %w", getCurrentEpoch(c, s), err)
			}
		}
		s.Slot++
	}
	return nil
}

// StateTransition applies a block to its parent's post state, checking the block's signature and
// state root. The state is only valid if it returns nil: an error leaves it partly changed.
//
// It runs every slot up to the block's before it checks anything else, so the caller must first
// refuse a block from the future.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#beacon-chain-state-transition-function
func StateTransition(c *types.Config, h *state.Hasher, s *izar.BeaconState, signed *izar.SignedBeaconBlock, verify SignatureVerifier) error {
	block := &signed.Message
	if err := ProcessSlots(c, h, s, block.Slot); err != nil {
		return err
	}
	if err := verifyBlockSignature(c, s, signed, verify); err != nil {
		return err
	}
	if err := ProcessBlock(c, s, block, verify); err != nil {
		return err
	}
	root, err := h.Root(s)
	if err != nil {
		return err
	}
	if block.StateRoot != root {
		return fmt.Errorf("block state root %x, want %x", block.StateRoot, root)
	}
	return nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#is_slashable_validator
func isSlashableValidator(v *izar.Validator, epoch types.Epoch) bool {
	return !v.Slashed && v.ActivationEpoch <= epoch && epoch < v.WithdrawableEpoch
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#is_slashable_attestation_data
func IsSlashableAttestationData(data1, data2 *izar.AttestationData) bool {
	doubleVote := *data1 != *data2 && data1.Target.Epoch == data2.Target.Epoch
	surroundVote := data1.Source.Epoch < data2.Source.Epoch && data2.Target.Epoch < data1.Target.Epoch
	return doubleVote || surroundVote
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#attester-slashings
func ProcessAttesterSlashing(c *types.Config, s *izar.BeaconState, slashing *izar.AttesterSlashing, verify SignatureVerifier) error {
	slashable, err := CheckAttesterSlashing(c, s, slashing)
	if err != nil {
		return err
	}
	if err := VerifyAttesterSlashingSignatures(c, s, slashing, verify); err != nil {
		return err
	}
	for _, index := range slashable {
		if err := slashValidator(c, s, index); err != nil {
			return err
		}
	}
	return nil
}

// CheckAttesterSlashing makes process_attester_slashing's checks that need no signature, and returns
// the validators it slashes.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#attester-slashings
func CheckAttesterSlashing(c *types.Config, s *izar.BeaconState, slashing *izar.AttesterSlashing) ([]types.ValidatorIndex, error) {
	attestation1, attestation2 := &slashing.Attestation1, &slashing.Attestation2
	if !IsSlashableAttestationData(&attestation1.Data, &attestation2.Data) {
		return nil, errors.New("attester slashing's votes do not conflict")
	}
	for _, attestation := range []*izar.IndexedAttestation{attestation1, attestation2} {
		if err := CheckIndexedAttestation(s, attestation); err != nil {
			return nil, err
		}
	}
	epoch := getCurrentEpoch(c, s)
	var slashable []types.ValidatorIndex
	for _, index := range attestation1.AttestingIndices {
		if _, both := slices.BinarySearch(attestation2.AttestingIndices, index); both &&
			isSlashableValidator(&s.Validators[index], epoch) {
			slashable = append(slashable, index)
		}
	}
	if len(slashable) == 0 {
		return nil, errors.New("attester slashing slashes no validator")
	}
	return slashable, nil
}

// VerifyAttesterSlashingSignatures verifies the signatures of a slashing that CheckAttesterSlashing
// accepted.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#attester-slashings
func VerifyAttesterSlashingSignatures(c *types.Config, s *izar.BeaconState, slashing *izar.AttesterSlashing,
	verify SignatureVerifier) error {
	for _, attestation := range []*izar.IndexedAttestation{&slashing.Attestation1, &slashing.Attestation2} {
		if err := VerifyAttestationSignatures(c, s, attestation, verify); err != nil {
			return err
		}
	}
	return nil
}

// ComputeShufflingDependentSlot returns the slot whose block fixes the shuffling of epoch: the last
// one before the seed's lookahead.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/fork-choice.md#compute_shuffling_dependent_slot
func ComputeShufflingDependentSlot(c *types.Config, epoch types.Epoch) types.Slot {
	start := ComputeShufflingLookaheadStartSlot(c, epoch)
	return start - min(start, 1)
}

// ComputeShufflingLookaheadStartSlot returns the slot from which the shuffling of epoch is known.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/fork-choice.md#compute_shuffling_lookahead_start_slot
func ComputeShufflingLookaheadStartSlot(c *types.Config, epoch types.Epoch) types.Slot {
	return ComputeStartSlotAtEpoch(c, epoch-min(epoch, types.Epoch(c.MinSeedLookahead)))
}
