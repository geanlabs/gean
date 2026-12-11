// Package pq is the PQ fork's state transition. PQ builds on every fork before it, so each file
// holds the functions of the fork that last changed them at the pinned spec, in their latest form:
// a function from altair.go that calls one Bellatrix changed calls Bellatrix's.
package pq

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"math"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/pq"
)

const genesisEpoch types.Epoch = 0

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/phase0/beacon-chain.md#integer_squareroot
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

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/phase0/beacon-chain.md#compute_epoch_at_slot
func computeEpochAtSlot(c *types.Config, slot types.Slot) types.Epoch {
	return types.Epoch(uint64(slot) / c.SlotsPerEpoch)
}

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/phase0/beacon-chain.md#compute_start_slot_at_epoch
func computeStartSlotAtEpoch(c *types.Config, epoch types.Epoch) types.Slot {
	return types.Slot(uint64(epoch) * c.SlotsPerEpoch)
}

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/phase0/beacon-chain.md#compute_activation_exit_epoch
func computeActivationExitEpoch(c *types.Config, epoch types.Epoch) types.Epoch {
	return epoch + 1 + types.Epoch(c.MaxSeedLookahead)
}

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/phase0/beacon-chain.md#get_current_epoch
func getCurrentEpoch(c *types.Config, s *pq.BeaconState) types.Epoch {
	return computeEpochAtSlot(c, s.Slot)
}

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/phase0/beacon-chain.md#get_previous_epoch
func getPreviousEpoch(c *types.Config, s *pq.BeaconState) types.Epoch {
	current := getCurrentEpoch(c, s)
	if current == genesisEpoch {
		return genesisEpoch
	}
	return current - 1
}

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/phase0/beacon-chain.md#get_block_root
func getBlockRoot(c *types.Config, s *pq.BeaconState, epoch types.Epoch) (types.Root, error) {
	return getBlockRootAtSlot(c, s, computeStartSlotAtEpoch(c, epoch))
}

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/phase0/beacon-chain.md#get_block_root_at_slot
func getBlockRootAtSlot(c *types.Config, s *pq.BeaconState, slot types.Slot) (types.Root, error) {
	if slot >= s.Slot || uint64(s.Slot) > uint64(slot)+c.SlotsPerHistoricalRoot {
		return types.Root{}, fmt.Errorf("no block root for slot %d at slot %d", slot, s.Slot)
	}
	return s.BlockRoots[uint64(slot)%c.SlotsPerHistoricalRoot], nil
}

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/phase0/beacon-chain.md#is_active_validator
func isActiveValidator(v *pq.Validator, epoch types.Epoch) bool {
	return v.ActivationEpoch <= epoch && epoch < v.ExitEpoch
}

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/phase0/beacon-chain.md#is_eligible_for_activation
func isEligibleForActivation(s *pq.BeaconState, v *pq.Validator) bool {
	return v.ActivationEligibilityEpoch <= s.FinalizedCheckpoint.Epoch &&
		v.ActivationEpoch == types.FarFutureEpoch
}

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/phase0/beacon-chain.md#get_active_validator_indices
func getActiveValidatorIndices(s *pq.BeaconState, epoch types.Epoch) []types.ValidatorIndex {
	indices := make([]types.ValidatorIndex, 0, len(s.Validators))
	for i := range s.Validators {
		if isActiveValidator(&s.Validators[i], epoch) {
			indices = append(indices, types.ValidatorIndex(i))
		}
	}
	return indices
}

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/phase0/beacon-chain.md#get_total_balance
func getTotalBalance(c *types.Config, s *pq.BeaconState, indices []types.ValidatorIndex) types.Gwei {
	var total types.Gwei
	for _, index := range indices {
		total += s.Validators[index].EffectiveBalance
	}
	return max(c.EffectiveBalanceIncrement, total)
}

// getTotalActiveBalance sums in one pass rather than through the active index list.
//
// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/phase0/beacon-chain.md#get_total_active_balance
func getTotalActiveBalance(c *types.Config, s *pq.BeaconState) types.Gwei {
	epoch := getCurrentEpoch(c, s)
	var total types.Gwei
	for i := range s.Validators {
		if isActiveValidator(&s.Validators[i], epoch) {
			total += s.Validators[i].EffectiveBalance
		}
	}
	return max(c.EffectiveBalanceIncrement, total)
}

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/phase0/beacon-chain.md#increase_balance
func increaseBalance(s *pq.BeaconState, index types.ValidatorIndex, delta types.Gwei) {
	s.Balances[index] += delta
}

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/phase0/beacon-chain.md#decrease_balance
func decreaseBalance(s *pq.BeaconState, index types.ValidatorIndex, delta types.Gwei) {
	s.Balances[index] -= min(delta, s.Balances[index])
}

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/phase0/beacon-chain.md#helpers-2
func getFinalityDelay(c *types.Config, s *pq.BeaconState) (types.Epoch, error) {
	previous := getPreviousEpoch(c, s)
	if s.FinalizedCheckpoint.Epoch > previous {
		return 0, fmt.Errorf("finalized epoch %d is after the previous epoch %d",
			s.FinalizedCheckpoint.Epoch, previous)
	}
	return previous - s.FinalizedCheckpoint.Epoch, nil
}

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/phase0/beacon-chain.md#helpers-2
func isInInactivityLeak(c *types.Config, s *pq.BeaconState) (bool, error) {
	delay, err := getFinalityDelay(c, s)
	if err != nil {
		return false, err
	}
	return uint64(delay) > c.MinEpochsToInactivityPenalty, nil
}

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/phase0/beacon-chain.md#helpers-2
func getEligibleValidatorIndices(c *types.Config, s *pq.BeaconState) []types.ValidatorIndex {
	previous := getPreviousEpoch(c, s)
	indices := make([]types.ValidatorIndex, 0, len(s.Validators))
	for i := range s.Validators {
		v := &s.Validators[i]
		if isActiveValidator(v, previous) || (v.Slashed && previous+1 < v.WithdrawableEpoch) {
			indices = append(indices, types.ValidatorIndex(i))
		}
	}
	return indices
}

// The justification bits, as bit masks: bit i is the epoch i epochs before the current one.
const (
	bitsPrevious3 = 0b1110 // bits[1:4]
	bitsPrevious2 = 0b0110 // bits[1:3]
	bitsCurrent3  = 0b0111 // bits[0:3]
	bitsCurrent2  = 0b0011 // bits[0:2]
)

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/phase0/beacon-chain.md#justification-and-finalization
func weighJustificationAndFinalization(c *types.Config, s *pq.BeaconState, totalActiveBalance,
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
		s.CurrentJustifiedCheckpoint = pq.Checkpoint{Epoch: previousEpoch, Root: root}
		bits |= 0b0010
	}
	if currentEpochTargetBalance*3 >= totalActiveBalance*2 {
		root, err := getBlockRoot(c, s, currentEpoch)
		if err != nil {
			return err
		}
		s.CurrentJustifiedCheckpoint = pq.Checkpoint{Epoch: currentEpoch, Root: root}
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

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/phase0/beacon-chain.md#slashings-balances-updates
func ProcessSlashingsReset(c *types.Config, s *pq.BeaconState) {
	nextEpoch := uint64(getCurrentEpoch(c, s)) + 1
	s.Slashings[nextEpoch%c.EpochsPerSlashingsVector] = 0
}

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/phase0/beacon-chain.md#randao-mixes-updates
func ProcessRandaoMixesReset(c *types.Config, s *pq.BeaconState) {
	currentEpoch := getCurrentEpoch(c, s)
	nextEpoch := uint64(currentEpoch) + 1
	s.RandaoMixes[nextEpoch%c.EpochsPerHistoricalVector] = getRandaoMix(c, s, currentEpoch)
}

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/phase0/beacon-chain.md#get_randao_mix
func getRandaoMix(c *types.Config, s *pq.BeaconState, epoch types.Epoch) [32]byte {
	return s.RandaoMixes[uint64(epoch)%c.EpochsPerHistoricalVector]
}

var (
	domainBeaconProposer = [4]byte{0x00, 0x00, 0x00, 0x00}
	domainBeaconAttester = [4]byte{0x01, 0x00, 0x00, 0x00}
	domainSelectionProof = [4]byte{0x05, 0x00, 0x00, 0x00}
)

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/phase0/beacon-chain.md#get_seed
func getSeed(c *types.Config, s *pq.BeaconState, epoch types.Epoch, domain [4]byte) [32]byte {
	// Adding EPOCHS_PER_HISTORICAL_VECTOR keeps the subtraction from underflowing near genesis.
	mix := getRandaoMix(c, s, epoch+types.Epoch(c.EpochsPerHistoricalVector-c.MinSeedLookahead-1))
	var input [4 + 8 + 32]byte
	copy(input[:4], domain[:])
	binary.LittleEndian.PutUint64(input[4:12], uint64(epoch))
	copy(input[12:], mix[:])
	return sha256.Sum256(input[:])
}

// computeShuffledIndex runs the swap-or-not rounds on index alone. The spec writes it as one entry
// of compute_shuffled_permutation, which gives the same position but shuffles every index to find
// it. Callers pass an index below indexCount, as the spec asserts.
//
// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/phase0/beacon-chain.md#compute_shuffled_index
func computeShuffledIndex(c *types.Config, index, indexCount uint64, seed [32]byte) uint64 {
	// The source hash takes the bucket as 4 bytes. Positions are below VALIDATOR_REGISTRY_LIMIT,
	// 2**40, so the bucket fits; it is written as 8 bytes and the low 4 hashed.
	var input [32 + 1 + 8]byte
	copy(input[:32], seed[:])
	for round := range c.ShuffleRoundCount {
		input[32] = byte(round)
		pivotHash := sha256.Sum256(input[:33])
		pivot := binary.LittleEndian.Uint64(pivotHash[:8]) % indexCount
		flip := (pivot + indexCount - index) % indexCount
		position := max(index, flip)
		binary.LittleEndian.PutUint64(input[33:], position/256)
		source := sha256.Sum256(input[:37])
		if source[(position%256)/8]>>(position%8)&1 == 1 {
			index = flip
		}
	}
	return index
}

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/phase0/beacon-chain.md#compute_committee
func computeCommittee(c *types.Config, indices []types.ValidatorIndex, seed [32]byte,
	index, count uint64) []types.ValidatorIndex {
	n := uint64(len(indices))
	start := n * index / count
	end := n * (index + 1) / count
	committee := make([]types.ValidatorIndex, 0, end-start)
	for i := start; i < end; i++ {
		committee = append(committee, indices[computeShuffledIndex(c, i, n, seed)])
	}
	return committee
}

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/phase0/beacon-chain.md#block-header
func ProcessBlockHeader(c *types.Config, s *pq.BeaconState, block *pq.BeaconBlock) error {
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
	s.LatestBlockHeader = pq.BeaconBlockHeader{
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
