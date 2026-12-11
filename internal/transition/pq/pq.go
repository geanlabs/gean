package pq

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/pq"
)

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/_features/pq/beacon-chain.md#modified-initiate_validator_exit
func initiateValidatorExit(c *types.Config, s *pq.BeaconState, index types.ValidatorIndex) error {
	v := &s.Validators[index]
	if v.ExitEpoch != types.FarFutureEpoch {
		return nil
	}
	exitQueueEpoch, err := computeExitEpochAndUpdateChurn(c, s, v.EffectiveBalance)
	if err != nil {
		return err
	}
	withdrawable, err := checkedAdd(exitQueueEpoch, types.Epoch(c.MinValidatorWithdrawabilityDelay),
		"withdrawable epoch")
	if err != nil {
		return err
	}
	v.ExitEpoch = exitQueueEpoch
	v.WithdrawableEpoch = withdrawable
	return nil
}

// aggregatorsPerCommittee is AGGREGATORS_PER_COMMITTEE.
const aggregatorsPerCommittee = 4

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/_features/pq/beacon-chain.md#modified-get_committee_count_per_slot
func getCommitteeCountPerSlot(c *types.Config, s *pq.BeaconState, epoch types.Epoch) uint64 {
	if counts := c.XCommitteeCounts; len(counts) > 0 {
		return counts[uint64(epoch)/8%uint64(len(counts))]
	}
	var active uint64
	for i := range s.Validators {
		if isActiveValidator(&s.Validators[i], epoch) {
			active++
		}
	}
	return max(1, min(c.XMaxCommitteeCountPerSlot, active/c.SlotsPerEpoch/c.TargetCommitteeSize))
}

// Callers pass an index below get_committee_count_per_slot.
//
// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/_features/pq/beacon-chain.md#modified-get_beacon_committee
func getBeaconCommittee(c *types.Config, s *pq.BeaconState, slot types.Slot,
	index types.CommitteeIndex) []types.ValidatorIndex {
	epoch := computeEpochAtSlot(c, slot)
	perSlot := getCommitteeCountPerSlot(c, s, epoch)
	return computeCommittee(c, getActiveValidatorIndices(s, epoch),
		getSeed(c, s, epoch, domainBeaconAttester),
		uint64(slot)%c.SlotsPerEpoch*perSlot+uint64(index), perSlot*c.SlotsPerEpoch)
}

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/_features/pq/beacon-chain.md#new-compute_aggregation_committee
func computeAggregationCommittee(c *types.Config, s *pq.BeaconState, slot types.Slot,
	index types.CommitteeIndex) ([]types.ValidatorIndex, error) {
	var input [32 + 8 + 8]byte
	epochSeed := getSeed(c, s, computeEpochAtSlot(c, slot), domainSelectionProof)
	copy(input[:32], epochSeed[:])
	binary.LittleEndian.PutUint64(input[32:40], uint64(slot))
	binary.LittleEndian.PutUint64(input[40:], uint64(index))
	seed := sha256.Sum256(input[:])

	var drawInput [32 + 8]byte
	copy(drawInput[:32], seed[:])
	candidates := getBeaconCommittee(c, s, slot, index)
	var aggregators []types.ValidatorIndex
	for len(aggregators) < aggregatorsPerCommittee && len(candidates) > 0 {
		binary.LittleEndian.PutUint64(drawInput[32:], uint64(len(aggregators)))
		selected, err := computeBalanceWeightedSelection(c, s, candidates, sha256.Sum256(drawInput[:]), 1, false)
		if err != nil {
			return nil, err
		}
		aggregator := selected[0]
		aggregators = append(aggregators, aggregator)
		candidates = slices.DeleteFunc(candidates, func(v types.ValidatorIndex) bool { return v == aggregator })
	}
	return aggregators, nil
}

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/_features/pq/beacon-chain.md#new-compute_aggregation_committees
func computeAggregationCommittees(c *types.Config, s *pq.BeaconState, slot types.Slot) ([][]types.ValidatorIndex, error) {
	perSlot := getCommitteeCountPerSlot(c, s, computeEpochAtSlot(c, slot))
	committees := make([][]types.ValidatorIndex, perSlot)
	for i := range committees {
		var err error
		if committees[i], err = computeAggregationCommittee(c, s, slot, types.CommitteeIndex(i)); err != nil {
			return nil, err
		}
	}
	return committees, nil
}

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/_features/pq/beacon-chain.md#new-process_aggregation_committee_window
func ProcessAggregationCommitteeWindow(c *types.Config, s *pq.BeaconState) error {
	return fillLookaheadWindow(c, s, s.AggregationCommitteeWindow, computeAggregationCommittees)
}

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/_features/pq/beacon-chain.md#new-get_latest_block_slot
func getLatestBlockSlot(c *types.Config, s *pq.BeaconState, slot, parentSlot types.Slot) (types.Slot, error) {
	if parentSlot <= slot {
		return parentSlot, nil
	}
	blockRoot, err := getBlockRootAtSlot(c, s, slot)
	if err != nil {
		return 0, err
	}
	for slot > 0 && uint64(slot)+c.SlotsPerHistoricalRoot > uint64(s.Slot) {
		previous, err := getBlockRootAtSlot(c, s, slot-1)
		if err != nil {
			return 0, err
		}
		if previous != blockRoot {
			break
		}
		slot--
	}
	return slot, nil
}

// getAttestationParticipationFlagIndices returns the flags as one mask, not the spec's list of
// indices, so a caller sets them on a validator with one OR.
//
// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/_features/pq/beacon-chain.md#modified-get_attestation_participation_flag_indices
func getAttestationParticipationFlagIndices(c *types.Config, s *pq.BeaconState, data *pq.AttestationData,
	inclusionDelay uint64, parentSlot types.Slot) (types.ParticipationFlags, error) {
	justified := s.PreviousJustifiedCheckpoint
	if data.Target.Epoch == getCurrentEpoch(c, s) {
		justified = s.CurrentJustifiedCheckpoint
	}
	isMatchingSource := data.Source == justified

	targetRoot, err := getBlockRoot(c, s, data.Target.Epoch)
	if err != nil {
		return 0, err
	}
	isMatchingTarget := isMatchingSource && data.Target.Root == targetRoot

	sameSlot, err := isAttestationSameSlot(c, s, data)
	if err != nil {
		return 0, err
	}
	var payloadMatches bool
	if sameSlot {
		if data.Index != 0 {
			return 0, fmt.Errorf("same-slot attestation has index %d, want 0", data.Index)
		}
		payloadMatches = true
	} else {
		blockSlot, err := getLatestBlockSlot(c, s, data.Slot, parentSlot)
		if err != nil {
			return 0, err
		}
		available := bit(s.ExecutionPayloadAvailability, uint64(blockSlot)%c.SlotsPerHistoricalRoot)
		payloadMatches = (data.Index == 1) == available
	}

	headRoot, err := getBlockRootAtSlot(c, s, data.Slot)
	if err != nil {
		return 0, err
	}
	isMatchingHead := isMatchingTarget && data.BeaconBlockRoot == headRoot && payloadMatches

	if !isMatchingSource {
		return 0, errors.New("attestation source is not the justified checkpoint")
	}

	var flags types.ParticipationFlags
	if inclusionDelay <= integerSquareroot(c.SlotsPerEpoch) {
		flags |= 1 << TimelySourceFlagIndex
	}
	if isMatchingTarget {
		flags |= 1 << TimelyTargetFlagIndex
	}
	if isMatchingHead && inclusionDelay == c.MinAttestationInclusionDelayPQ {
		flags |= 1 << TimelyHeadFlagIndex
	}
	return flags, nil
}

// ProcessAttestation applies an attestation in a block whose parent is at parentSlot.
//
// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/_features/pq/beacon-chain.md#modified-process_attestation
func ProcessAttestation(c *types.Config, s *pq.BeaconState, attestation *pq.Attestation,
	parentSlot types.Slot) error {
	data := &attestation.Data
	currentEpoch := getCurrentEpoch(c, s)
	if data.Target.Epoch != getPreviousEpoch(c, s) && data.Target.Epoch != currentEpoch {
		return fmt.Errorf("attestation target epoch %d is not the previous or current epoch", data.Target.Epoch)
	}
	if data.Target.Epoch != computeEpochAtSlot(c, data.Slot) {
		return fmt.Errorf("attestation target epoch %d does not hold its slot %d", data.Target.Epoch, data.Slot)
	}
	// The target epoch is at most the current one, so data.Slot is too low to overflow.
	if uint64(data.Slot)+c.MinAttestationInclusionDelayPQ > uint64(s.Slot) {
		return fmt.Errorf("attestation of slot %d included at slot %d, too early", data.Slot, s.Slot)
	}
	if data.Index >= 2 {
		return fmt.Errorf("attestation index %d, want 0 or 1", data.Index)
	}

	bitsLen := bitlistLen(attestation.AggregationBits)
	// The walk also collects get_attesting_indices: a slot's committees are disjoint, so no
	// validator appears twice.
	var attesters []types.ValidatorIndex
	perSlot := getCommitteeCountPerSlot(c, s, data.Target.Epoch)
	offset := uint64(0)
	for _, index := range getCommitteeIndices(attestation.CommitteeBits) {
		if uint64(index) >= perSlot {
			return fmt.Errorf("attestation committee %d, but the slot has %d committees", index, perSlot)
		}
		committee := getBeaconCommittee(c, s, data.Slot, index)
		if offset+uint64(len(committee)) > bitsLen {
			return fmt.Errorf("attestation has %d aggregation bits, too few for its committees", bitsLen)
		}
		found := len(attesters)
		for i, attester := range committee {
			if bit(attestation.AggregationBits, offset+uint64(i)) {
				attesters = append(attesters, attester)
			}
		}
		if len(attesters) == found {
			return fmt.Errorf("attestation has no attester in committee %d", index)
		}
		offset += uint64(len(committee))
	}
	if bitsLen != offset {
		return fmt.Errorf("attestation has %d aggregation bits, but its committees have %d members", bitsLen, offset)
	}

	flags, err := getAttestationParticipationFlagIndices(c, s, data, uint64(s.Slot-data.Slot), parentSlot)
	if err != nil {
		return err
	}

	participation := s.PreviousEpochParticipation
	paymentIndex := uint64(data.Slot) % c.SlotsPerEpoch
	if data.Target.Epoch == currentEpoch {
		participation = s.CurrentEpochParticipation
		paymentIndex += c.SlotsPerEpoch
	}
	payment := &s.BuilderPendingPayments[paymentIndex]
	sameSlot, err := isAttestationSameSlot(c, s, data)
	if err != nil {
		return err
	}

	perIncrement := getBaseRewardPerIncrement(c, getTotalActiveBalance(c, s))
	var proposerRewardNumerator types.Gwei
	for _, index := range attesters {
		hadNoParticipation := participation[index] == 0
		newFlags := flags &^ participation[index]
		participation[index] |= flags
		for flagIndex, weight := range participationFlagWeights {
			if hasFlag(newFlags, flagIndex) {
				proposerRewardNumerator += getBaseReward(c, s, index, perIncrement) * types.Gwei(weight)
			}
		}
		if newFlags != 0 && hadNoParticipation && sameSlot && payment.Withdrawal.Amount > 0 {
			payment.Weight += s.Validators[index].EffectiveBalance
		}
	}

	const proposerRewardDenominator = (weightDenominator - proposerWeight) * weightDenominator / proposerWeight
	increaseBalance(s, getBeaconProposerIndex(c, s), proposerRewardNumerator/proposerRewardDenominator)
	return nil
}
