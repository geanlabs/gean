package izar

import (
	"math"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

// safetyDecay is the percentage of the stake that finality may lose to churn within the period.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/weak-subjectivity.md#constants
const safetyDecay = 10

// WithinWeakSubjectivityPeriod reports whether a node may still trust a finalized state in epoch. After
// that, validators that have left could have made another chain that looks as good.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/weak-subjectivity.md#is_within_weak_subjectivity_period
func WithinWeakSubjectivityPeriod(c *types.Config, s *izar.BeaconState, epoch types.Epoch) (bool, error) {
	period, err := computeWeakSubjectivityPeriod(c, s)
	if err != nil {
		return false, err
	}
	from := getCurrentEpoch(c, s)
	return epoch <= from || epoch-from <= period, nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/weak-subjectivity.md#modified-compute_weak_subjectivity_period
func computeWeakSubjectivityPeriod(c *types.Config, s *izar.BeaconState) (types.Epoch, error) {
	set, err := GetAttestingSet(s, getCurrentEpoch(c, s))
	if err != nil {
		return 0, err
	}
	total, err := getTotalBalance(c, s, set.Core)
	if err != nil {
		return 0, err
	}
	// The limit for entry to the core is that for exits.
	exit, err := getExitChurnLimit(c, s)
	if err != nil {
		return 0, err
	}
	activation, err := getActivationChurnLimit(c, s)
	if err != nil {
		return 0, err
	}
	consolidation, err := getConsolidationChurnLimit(c, s)
	if err != nil {
		return 0, err
	}
	delta := 2*exit/3 + activation/3 + consolidation + exit/3
	if delta == 0 {
		return math.MaxUint64, nil
	}
	return types.Epoch(c.MinValidatorWithdrawabilityDelay) + types.Epoch(safetyDecay*total/(2*delta*100)), nil
}
