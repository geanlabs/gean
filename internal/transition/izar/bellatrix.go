package izar

import (
	"github.com/geanlabs/gean/internal/transition"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

// GetInactivityPenaltyDeltas returns each validator's penalty for missing the previous epoch's
// target; it gives no rewards.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/bellatrix/beacon-chain.md#modified-get_inactivity_penalty_deltas
func GetInactivityPenaltyDeltas(c *types.Config, s *izar.BeaconState) (rewards, penalties []types.Gwei, err error) {
	rewards = make([]types.Gwei, len(s.Validators))
	penalties = make([]types.Gwei, len(s.Validators))
	participating, err := getUnslashedParticipatingIndices(c, s, TimelyTargetFlagIndex, getPreviousEpoch(c, s))
	if err != nil {
		return nil, nil, err
	}
	isTarget := members(s, participating)
	eligible, err := getEligibleValidatorIndices(c, s)
	if err != nil {
		return nil, nil, err
	}
	denominator := c.InactivityScoreBias * c.InactivityPenaltyQuotientBellatrix
	for _, index := range eligible {
		if !isTarget[index] {
			numerator, err := transition.CheckedMul(uint64(s.Validators[index].EffectiveBalance), s.InactivityScores[index],
				"inactivity penalty")
			if err != nil {
				return nil, nil, err
			}
			penalties[index] += types.Gwei(numerator / denominator)
		}
	}
	return rewards, penalties, nil
}
