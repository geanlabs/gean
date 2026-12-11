package pq

import (
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/pq"
)

// GetInactivityPenaltyDeltas returns each validator's penalty for missing the previous epoch's
// target; it gives no rewards.
//
// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/bellatrix/beacon-chain.md#modified-get_inactivity_penalty_deltas
func GetInactivityPenaltyDeltas(c *types.Config, s *pq.BeaconState) (rewards, penalties []types.Gwei) {
	rewards = make([]types.Gwei, len(s.Validators))
	penalties = make([]types.Gwei, len(s.Validators))
	isTarget := members(s, getUnslashedParticipatingIndices(c, s, TimelyTargetFlagIndex,
		getPreviousEpoch(c, s)))
	denominator := c.InactivityScoreBias * c.InactivityPenaltyQuotientBellatrix
	for _, index := range getEligibleValidatorIndices(c, s) {
		if !isTarget[index] {
			numerator := uint64(s.Validators[index].EffectiveBalance) * s.InactivityScores[index]
			penalties[index] += types.Gwei(numerator / denominator)
		}
	}
	return rewards, penalties
}
