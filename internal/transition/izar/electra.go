package izar

import (
	"fmt"
	"slices"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/electra/beacon-chain.md#modified-is_eligible_for_activation_queue
func isEligibleForActivationQueue(c *types.Config, v *izar.Validator) bool {
	return v.ActivationEligibilityEpoch == types.FarFutureEpoch &&
		v.EffectiveBalance >= c.MinActivationBalance
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/electra/beacon-chain.md#modified-process_registry_updates
func ProcessRegistryUpdates(c *types.Config, s *izar.BeaconState) error {
	currentEpoch := getCurrentEpoch(c, s)
	activationEpoch := computeActivationExitEpoch(c, currentEpoch)
	for i := range s.Validators {
		v := &s.Validators[i]
		switch {
		case isEligibleForActivationQueue(c, v):
			v.ActivationEligibilityEpoch = currentEpoch + 1
		case isActiveValidator(v, currentEpoch) && v.EffectiveBalance <= c.EjectionBalance:
			if err := initiateValidatorExit(c, s, types.ValidatorIndex(i)); err != nil {
				return err
			}
		case isEligibleForActivation(s, v):
			v.ActivationEpoch = activationEpoch
		}
	}
	return nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/electra/beacon-chain.md#modified-process_slashings
func ProcessSlashings(c *types.Config, s *izar.BeaconState) error {
	epoch := getCurrentEpoch(c, s)
	totalBalance, err := getTotalActiveBalance(c, s)
	if err != nil {
		return err
	}
	var slashings types.Gwei
	for _, slashing := range s.Slashings {
		sum, err := checkedAdd(slashings, slashing, "slashings sum")
		if err != nil {
			return err
		}
		slashings = sum
	}
	scaled, err := checkedMul(slashings, types.Gwei(c.ProportionalSlashingMultiplierBellatrix),
		"proportional slashings")
	if err != nil {
		return err
	}
	increment := c.EffectiveBalanceIncrement
	penaltyPerIncrement := min(scaled, totalBalance) / (totalBalance / increment)
	for i := range s.Validators {
		v := &s.Validators[i]
		if v.Slashed && epoch+types.Epoch(c.EpochsPerSlashingsVector/2) == v.WithdrawableEpoch {
			penalty, err := checkedMul(penaltyPerIncrement, v.EffectiveBalance/increment, "slashing penalty")
			if err != nil {
				return err
			}
			decreaseBalance(s, types.ValidatorIndex(i), penalty)
		}
	}
	return nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/electra/beacon-chain.md#new-process_pending_consolidations
func ProcessPendingConsolidations(c *types.Config, s *izar.BeaconState) error {
	nextEpoch := getCurrentEpoch(c, s) + 1
	next := 0
	for _, consolidation := range s.PendingConsolidations {
		source := &s.Validators[consolidation.SourceIndex]
		if source.Slashed {
			next++
			continue
		}
		if source.WithdrawableEpoch > nextEpoch {
			break
		}
		// Only the active balance moves; any excess stays on the source to be withdrawn.
		balance := min(s.Balances[consolidation.SourceIndex], source.EffectiveBalance)
		decreaseBalance(s, consolidation.SourceIndex, balance)
		increaseBalance(s, consolidation.TargetIndex, balance)
		next++
	}
	s.PendingConsolidations = s.PendingConsolidations[next:]
	return nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/electra/beacon-chain.md#new-is_eligible_for_partial_withdrawals
func isEligibleForPartialWithdrawals(c *types.Config, v *izar.Validator, balance types.Gwei) bool {
	return v.ExitEpoch == types.FarFutureEpoch &&
		v.EffectiveBalance >= c.MinActivationBalance &&
		balance > c.MinActivationBalance
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/electra/beacon-chain.md#new-update_pending_partial_withdrawals
func updatePendingPartialWithdrawals(s *izar.BeaconState, processed uint64) {
	s.PendingPartialWithdrawals = s.PendingPartialWithdrawals[processed:]
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/electra/beacon-chain.md#new-get_committee_indices
func getCommitteeIndices(committeeBits []byte) []types.CommitteeIndex {
	var indices []types.CommitteeIndex
	for i := range uint64(len(committeeBits)) * 8 {
		if bit(committeeBits, i) {
			indices = append(indices, types.CommitteeIndex(i))
		}
	}
	return indices
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/electra/beacon-chain.md#modified-initiate_validator_exit
func initiateValidatorExit(c *types.Config, s *izar.BeaconState, index types.ValidatorIndex) error {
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

// getAttestingIndices returns the attesters in index order. It also makes process_attestation's
// checks on the committees and the length of the aggregation bits, so each committee is computed
// once. A slot's committees are disjoint, so no validator appears twice.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/electra/beacon-chain.md#modified-get_attesting_indices
func getAttestingIndices(c *types.Config, s *izar.BeaconState, attestation *izar.Attestation) ([]types.ValidatorIndex, error) {
	committees, err := getBeaconCommittees(c, s, attestation.Data.Slot)
	if err != nil {
		return nil, err
	}
	bitsLen := bitlistLen(attestation.AggregationBits)
	var attesters []types.ValidatorIndex
	offset := uint64(0)
	for _, index := range getCommitteeIndices(attestation.CommitteeBits) {
		if uint64(index) >= uint64(len(committees)) {
			return nil, fmt.Errorf("attestation committee %d, but the slot has %d committees", index, len(committees))
		}
		committee := committees[index]
		if offset+uint64(len(committee)) > bitsLen {
			return nil, fmt.Errorf("attestation has %d aggregation bits, too few for its committees", bitsLen)
		}
		found := len(attesters)
		for i, attester := range committee {
			if bit(attestation.AggregationBits, offset+uint64(i)) {
				attesters = append(attesters, attester)
			}
		}
		if len(attesters) == found {
			return nil, fmt.Errorf("attestation has no attester in committee %d", index)
		}
		offset += uint64(len(committee))
	}
	if bitsLen != offset {
		return nil, fmt.Errorf("attestation has %d aggregation bits, but its committees have %d members", bitsLen, offset)
	}
	slices.Sort(attesters)
	return attesters, nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/electra/beacon-chain.md#new-get_pending_balance_to_withdraw
func getPendingBalanceToWithdraw(s *izar.BeaconState, index types.ValidatorIndex) (types.Gwei, error) {
	var balance types.Gwei
	for _, withdrawal := range s.PendingPartialWithdrawals {
		if withdrawal.ValidatorIndex == index {
			var err error
			if balance, err = checkedAdd(balance, withdrawal.Amount, "pending withdrawals"); err != nil {
				return 0, err
			}
		}
	}
	return balance, nil
}

// consumeChurn spends balance from a queue whose earliest epoch has toConsume left of perEpoch,
// moving to later epochs as each runs out.
func consumeChurn(balance, toConsume, perEpoch types.Gwei, earliest types.Epoch) (types.Gwei, types.Epoch, error) {
	if balance > toConsume {
		additionalEpochs := (balance-toConsume-1)/perEpoch + 1
		added, err := checkedMul(additionalEpochs, perEpoch, "churn")
		if err != nil {
			return 0, 0, err
		}
		if earliest, err = checkedAdd(earliest, types.Epoch(additionalEpochs), "earliest churn epoch"); err != nil {
			return 0, 0, err
		}
		if toConsume, err = checkedAdd(toConsume, added, "churn to consume"); err != nil {
			return 0, 0, err
		}
	}
	return toConsume - balance, earliest, nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/electra/beacon-chain.md#new-compute_consolidation_epoch_and_update_churn
func computeConsolidationEpochAndUpdateChurn(c *types.Config, s *izar.BeaconState, balance types.Gwei) (types.Epoch, error) {
	earliest := max(s.EarliestConsolidationEpoch, computeActivationExitEpoch(c, getCurrentEpoch(c, s)))
	perEpochChurn, err := getConsolidationChurnLimit(c, s)
	if err != nil {
		return 0, err
	}
	toConsume := s.ConsolidationBalanceToConsume
	// A later earliest consolidation epoch has none of its churn spent yet.
	if s.EarliestConsolidationEpoch < earliest {
		toConsume = perEpochChurn
	}
	s.ConsolidationBalanceToConsume, s.EarliestConsolidationEpoch, err = consumeChurn(balance, toConsume, perEpochChurn, earliest)
	return s.EarliestConsolidationEpoch, err
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/electra/beacon-chain.md#new-initiate_validator_consolidation
func initiateValidatorConsolidation(c *types.Config, s *izar.BeaconState, source, target types.ValidatorIndex) error {
	v := &s.Validators[source]
	exitEpoch, err := computeConsolidationEpochAndUpdateChurn(c, s, v.EffectiveBalance)
	if err != nil {
		return err
	}
	v.ExitEpoch = exitEpoch
	if v.WithdrawableEpoch, err = checkedAdd(exitEpoch, types.Epoch(c.MinValidatorWithdrawabilityDelay),
		"withdrawable epoch"); err != nil {
		return err
	}
	s.PendingConsolidations = append(s.PendingConsolidations,
		izar.PendingConsolidation{SourceIndex: source, TargetIndex: target})
	return nil
}
