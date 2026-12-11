package pq

import (
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/pq"
)

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/gloas/beacon-chain.md#new-get_exit_churn_limit
func getExitChurnLimit(c *types.Config, s *pq.BeaconState) types.Gwei {
	churn := max(c.MinPerEpochChurnLimitElectra,
		getTotalActiveBalance(c, s)/types.Gwei(c.ChurnLimitQuotientGloas))
	return churn - churn%c.EffectiveBalanceIncrement
}

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/gloas/beacon-chain.md#modified-compute_exit_epoch_and_update_churn
func computeExitEpochAndUpdateChurn(c *types.Config, s *pq.BeaconState, exitBalance types.Gwei) (types.Epoch, error) {
	earliestExitEpoch := max(s.EarliestExitEpoch, computeActivationExitEpoch(c, getCurrentEpoch(c, s)))
	perEpochChurn := getExitChurnLimit(c, s)
	exitBalanceToConsume := s.ExitBalanceToConsume
	// A later earliest exit epoch has none of its churn spent yet.
	if s.EarliestExitEpoch < earliestExitEpoch {
		exitBalanceToConsume = perEpochChurn
	}

	if exitBalance > exitBalanceToConsume {
		balanceToProcess := exitBalance - exitBalanceToConsume
		additionalEpochs := (balanceToProcess-1)/perEpochChurn + 1
		added, err := checkedMul(additionalEpochs, perEpochChurn, "exit churn")
		if err != nil {
			return 0, err
		}
		earliestExitEpoch, err = checkedAdd(earliestExitEpoch, types.Epoch(additionalEpochs), "earliest exit epoch")
		if err != nil {
			return 0, err
		}
		exitBalanceToConsume, err = checkedAdd(exitBalanceToConsume, added, "exit balance to consume")
		if err != nil {
			return 0, err
		}
	}

	s.ExitBalanceToConsume = exitBalanceToConsume - exitBalance
	s.EarliestExitEpoch = earliestExitEpoch
	return s.EarliestExitEpoch, nil
}
