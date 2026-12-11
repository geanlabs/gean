package pq

import (
	"fmt"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/pq"
)

const compoundingWithdrawalPrefix = 0x02

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/electra/beacon-chain.md#new-is_compounding_withdrawal_credential
func isCompoundingWithdrawalCredential(credentials [32]byte) bool {
	return credentials[0] == compoundingWithdrawalPrefix
}

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/electra/beacon-chain.md#new-has_compounding_withdrawal_credential
func hasCompoundingWithdrawalCredential(v *pq.Validator) bool {
	return isCompoundingWithdrawalCredential(v.WithdrawalCredentials)
}

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/electra/beacon-chain.md#new-get_max_effective_balance
func getMaxEffectiveBalance(c *types.Config, v *pq.Validator) types.Gwei {
	if hasCompoundingWithdrawalCredential(v) {
		return c.MaxEffectiveBalanceElectra
	}
	return c.MinActivationBalance
}

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/electra/beacon-chain.md#modified-is_eligible_for_activation_queue
func isEligibleForActivationQueue(c *types.Config, v *pq.Validator) bool {
	return v.ActivationEligibilityEpoch == types.FarFutureEpoch &&
		v.EffectiveBalance >= c.MinActivationBalance
}

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/electra/beacon-chain.md#modified-process_registry_updates
func ProcessRegistryUpdates(c *types.Config, s *pq.BeaconState) error {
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

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/electra/beacon-chain.md#modified-process_slashings
func ProcessSlashings(c *types.Config, s *pq.BeaconState) error {
	epoch := getCurrentEpoch(c, s)
	totalBalance := getTotalActiveBalance(c, s)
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

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/electra/beacon-chain.md#new-process_pending_consolidations
func ProcessPendingConsolidations(c *types.Config, s *pq.BeaconState) {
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
}

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/electra/beacon-chain.md#modified-process_effective_balance_updates
func ProcessEffectiveBalanceUpdates(c *types.Config, s *pq.BeaconState) error {
	hysteresisIncrement := c.EffectiveBalanceIncrement / types.Gwei(c.HysteresisQuotient)
	downwardThreshold := hysteresisIncrement * types.Gwei(c.HysteresisDownwardMultiplier)
	upwardThreshold := hysteresisIncrement * types.Gwei(c.HysteresisUpwardMultiplier)
	for i := range s.Validators {
		v := &s.Validators[i]
		balance := s.Balances[i]
		lower, err := checkedAdd(balance, downwardThreshold, "balance plus downward threshold")
		if err != nil {
			return err
		}
		upper, err := checkedAdd(v.EffectiveBalance, upwardThreshold, "effective balance plus upward threshold")
		if err != nil {
			return err
		}
		if lower < v.EffectiveBalance || upper < balance {
			v.EffectiveBalance = min(balance-balance%c.EffectiveBalanceIncrement, getMaxEffectiveBalance(c, v))
		}
	}
	return nil
}

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/electra/beacon-chain.md#new-has_execution_withdrawal_credential
func hasExecutionWithdrawalCredential(v *pq.Validator) bool {
	return hasEth1WithdrawalCredential(v) || hasCompoundingWithdrawalCredential(v)
}

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/electra/beacon-chain.md#modified-is_fully_withdrawable_validator
func isFullyWithdrawableValidator(v *pq.Validator, balance types.Gwei, epoch types.Epoch) bool {
	return hasExecutionWithdrawalCredential(v) && v.WithdrawableEpoch <= epoch && balance > 0
}

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/electra/beacon-chain.md#modified-is_partially_withdrawable_validator
func isPartiallyWithdrawableValidator(c *types.Config, v *pq.Validator, balance types.Gwei) bool {
	maxEffectiveBalance := getMaxEffectiveBalance(c, v)
	return hasExecutionWithdrawalCredential(v) &&
		v.EffectiveBalance == maxEffectiveBalance &&
		balance > maxEffectiveBalance
}

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/electra/beacon-chain.md#new-is_eligible_for_partial_withdrawals
func isEligibleForPartialWithdrawals(c *types.Config, v *pq.Validator, balance types.Gwei) bool {
	return v.ExitEpoch == types.FarFutureEpoch &&
		v.EffectiveBalance >= c.MinActivationBalance &&
		balance > c.MinActivationBalance
}

// getPendingPartialWithdrawals returns withdrawals with the pending partial withdrawals now due
// appended, and how many queue entries it took.
//
// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/electra/beacon-chain.md#new-get_pending_partial_withdrawals
func getPendingPartialWithdrawals(
	c *types.Config, s *pq.BeaconState, withdrawals []pq.Withdrawal,
) ([]pq.Withdrawal, uint64, error) {
	epoch := getCurrentEpoch(c, s)
	limit := min(uint64(len(withdrawals))+c.MaxPendingPartialsPerWithdrawalsSweep, c.MaxWithdrawalsPerPayload-1)
	var processed uint64
	for _, pending := range s.PendingPartialWithdrawals {
		if pending.WithdrawableEpoch > epoch || uint64(len(withdrawals)) >= limit {
			break
		}
		if uint64(pending.ValidatorIndex) >= uint64(len(s.Validators)) {
			return nil, 0, fmt.Errorf("pending partial withdrawal of unknown validator %d", pending.ValidatorIndex)
		}
		v := &s.Validators[pending.ValidatorIndex]
		balance := getBalanceAfterWithdrawals(s, pending.ValidatorIndex, withdrawals)
		if isEligibleForPartialWithdrawals(c, v, balance) {
			withdrawals = append(withdrawals, pq.Withdrawal{
				Index:          withdrawalIndex(s, withdrawals),
				ValidatorIndex: pending.ValidatorIndex,
				Address:        withdrawalAddress(v),
				Amount:         min(balance-c.MinActivationBalance, pending.Amount),
			})
		}
		processed++
	}
	return withdrawals, processed, nil
}

// getValidatorsSweepWithdrawals returns withdrawals with the validator sweep's appended. The count
// the spec also returns is unused after this last sweep.
//
// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/electra/beacon-chain.md#modified-get_validators_sweep_withdrawals
func getValidatorsSweepWithdrawals(
	c *types.Config, s *pq.BeaconState, withdrawals []pq.Withdrawal,
) ([]pq.Withdrawal, error) {
	epoch := getCurrentEpoch(c, s)
	count := types.ValidatorIndex(len(s.Validators))
	validatorIndex := s.NextWithdrawalValidatorIndex
	for range min(uint64(count), c.MaxValidatorsPerWithdrawalsSweep) {
		if uint64(len(withdrawals)) >= c.MaxWithdrawalsPerPayload {
			break
		}
		if validatorIndex >= count {
			return nil, fmt.Errorf("next withdrawal validator %d out of range of %d", validatorIndex, count)
		}
		v := &s.Validators[validatorIndex]
		balance := getBalanceAfterWithdrawals(s, validatorIndex, withdrawals)
		var amount types.Gwei
		switch {
		case isFullyWithdrawableValidator(v, balance, epoch):
			amount = balance
		case isPartiallyWithdrawableValidator(c, v, balance):
			amount = balance - getMaxEffectiveBalance(c, v)
		}
		if amount > 0 {
			withdrawals = append(withdrawals, pq.Withdrawal{
				Index:          withdrawalIndex(s, withdrawals),
				ValidatorIndex: validatorIndex,
				Address:        withdrawalAddress(v),
				Amount:         amount,
			})
		}
		validatorIndex = (validatorIndex + 1) % count
	}
	return withdrawals, nil
}

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/electra/beacon-chain.md#new-update_pending_partial_withdrawals
func updatePendingPartialWithdrawals(s *pq.BeaconState, processed uint64) {
	s.PendingPartialWithdrawals = s.PendingPartialWithdrawals[processed:]
}

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/electra/beacon-chain.md#new-get_committee_indices
func getCommitteeIndices(committeeBits []byte) []types.CommitteeIndex {
	var indices []types.CommitteeIndex
	for i := range uint64(len(committeeBits)) * 8 {
		if bit(committeeBits, i) {
			indices = append(indices, types.CommitteeIndex(i))
		}
	}
	return indices
}
