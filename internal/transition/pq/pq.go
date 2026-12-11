package pq

import (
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
