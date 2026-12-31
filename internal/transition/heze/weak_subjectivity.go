package heze

import (
	"math"

	"github.com/geanlabs/gean/internal/transition"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/heze"
)

// WithinWeakSubjectivityPeriod reports whether a node may still trust a finalized state in epoch. After
// that, validators that have left could have made another chain that looks as good.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/phase0/weak-subjectivity.md#is_within_weak_subjectivity_period
func WithinWeakSubjectivityPeriod(c *types.Config, s *heze.BeaconState, epoch types.Epoch) (bool, error) {
	period, err := computeWeakSubjectivityPeriod(c, s)
	if err != nil {
		return false, err
	}
	from := getCurrentEpoch(c, s)
	return epoch <= from || epoch-from <= period, nil
}

// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/weak-subjectivity.md#modified-compute_weak_subjectivity_period
func computeWeakSubjectivityPeriod(c *types.Config, s *heze.BeaconState) (types.Epoch, error) {
	total, err := getTotalActiveBalance(c, s)
	if err != nil {
		return 0, err
	}
	delta := 2*getExitChurnLimit(c, s, total)/3 + getActivationChurnLimit(c, s, total)/3 + getConsolidationChurnLimit(c, s, total)
	if beforeGloas(c, s) {
		delta = balanceChurnLimit(c, total, c.ChurnLimitQuotient)
	}
	if delta == 0 {
		return math.MaxUint64, nil
	}
	return types.Epoch(c.MinValidatorWithdrawabilityDelay) + types.Epoch(transition.SafetyDecay*total/(2*delta*100)), nil
}
