package pq

import (
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/pq"
)

// The participation flag indices; the weights of the flags and the proposer are out of
// WEIGHT_DENOMINATOR.
const (
	TimelySourceFlagIndex = 0
	TimelyTargetFlagIndex = 1
	TimelyHeadFlagIndex   = 2
	proposerWeight        = 8
	weightDenominator     = 64
)

// participationFlagWeights is PARTICIPATION_FLAG_WEIGHTS, indexed by the flag indices.
var participationFlagWeights = [...]uint64{14, 26, 14}

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/altair/beacon-chain.md#has_flag
func hasFlag(flags types.ParticipationFlags, flagIndex int) bool {
	flag := types.ParticipationFlags(1) << flagIndex
	return flags&flag == flag
}

// Callers pass the previous or current epoch, as the spec asserts.
//
// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/altair/beacon-chain.md#get_unslashed_participating_indices
func getUnslashedParticipatingIndices(c *types.Config, s *pq.BeaconState, flagIndex int,
	epoch types.Epoch) []types.ValidatorIndex {
	participation := s.PreviousEpochParticipation
	if epoch == getCurrentEpoch(c, s) {
		participation = s.CurrentEpochParticipation
	}
	indices := make([]types.ValidatorIndex, 0, len(s.Validators))
	for _, index := range getActiveValidatorIndices(s, epoch) {
		if hasFlag(participation[index], flagIndex) && !s.Validators[index].Slashed {
			indices = append(indices, index)
		}
	}
	return indices
}

// members marks the validators in indices, for the membership tests the spec makes on a set.
func members(s *pq.BeaconState, indices []types.ValidatorIndex) []bool {
	in := make([]bool, len(s.Validators))
	for _, index := range indices {
		in[index] = true
	}
	return in
}

// getBaseRewardPerIncrement takes get_total_active_balance from the caller, which also needs it.
//
// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/altair/beacon-chain.md#get_base_reward_per_increment
func getBaseRewardPerIncrement(c *types.Config, totalActiveBalance types.Gwei) types.Gwei {
	return c.EffectiveBalanceIncrement * types.Gwei(c.BaseRewardFactor) /
		types.Gwei(integerSquareroot(uint64(totalActiveBalance)))
}

// getBaseReward takes get_base_reward_per_increment from the caller, which computes it once
// rather than once per validator.
//
// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/altair/beacon-chain.md#get_base_reward
func getBaseReward(c *types.Config, s *pq.BeaconState, index types.ValidatorIndex,
	perIncrement types.Gwei) types.Gwei {
	return s.Validators[index].EffectiveBalance / c.EffectiveBalanceIncrement * perIncrement
}

// GetFlagIndexDeltas returns each validator's reward and penalty for the participation flag
// flagIndex in the previous epoch.
//
// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/altair/beacon-chain.md#get_flag_index_deltas
func GetFlagIndexDeltas(c *types.Config, s *pq.BeaconState, flagIndex int) (rewards, penalties []types.Gwei, err error) {
	rewards = make([]types.Gwei, len(s.Validators))
	penalties = make([]types.Gwei, len(s.Validators))
	participating := getUnslashedParticipatingIndices(c, s, flagIndex, getPreviousEpoch(c, s))
	weight := types.Gwei(participationFlagWeights[flagIndex])
	participatingIncrements := getTotalBalance(c, s, participating) / c.EffectiveBalanceIncrement
	totalActiveBalance := getTotalActiveBalance(c, s)
	activeIncrements := totalActiveBalance / c.EffectiveBalanceIncrement
	leak, err := isInInactivityLeak(c, s)
	if err != nil {
		return nil, nil, err
	}
	perIncrement := getBaseRewardPerIncrement(c, totalActiveBalance)
	isParticipating := members(s, participating)
	for _, index := range getEligibleValidatorIndices(c, s) {
		baseReward := getBaseReward(c, s, index, perIncrement)
		if isParticipating[index] {
			if !leak {
				rewardNumerator := baseReward * weight * participatingIncrements
				rewards[index] += rewardNumerator / (activeIncrements * weightDenominator)
			}
		} else if flagIndex != TimelyHeadFlagIndex {
			penalties[index] += baseReward * weight / weightDenominator
		}
	}
	return rewards, penalties, nil
}

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/altair/beacon-chain.md#justification-and-finalization
func ProcessJustificationAndFinalization(c *types.Config, s *pq.BeaconState) error {
	// The genesis checkpoints hold a zero root; skipping the first two epochs keeps the update from
	// overwriting it.
	if getCurrentEpoch(c, s) <= genesisEpoch+1 {
		return nil
	}
	previous := getUnslashedParticipatingIndices(c, s, TimelyTargetFlagIndex, getPreviousEpoch(c, s))
	current := getUnslashedParticipatingIndices(c, s, TimelyTargetFlagIndex, getCurrentEpoch(c, s))
	return weighJustificationAndFinalization(c, s, getTotalActiveBalance(c, s),
		getTotalBalance(c, s, previous), getTotalBalance(c, s, current))
}

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/altair/beacon-chain.md#inactivity-scores
func ProcessInactivityUpdates(c *types.Config, s *pq.BeaconState) error {
	// The scores follow the previous epoch's participation, which genesis does not have.
	if getCurrentEpoch(c, s) == genesisEpoch {
		return nil
	}
	isParticipating := members(s, getUnslashedParticipatingIndices(c, s, TimelyTargetFlagIndex,
		getPreviousEpoch(c, s)))
	leak, err := isInInactivityLeak(c, s)
	if err != nil {
		return err
	}
	for _, index := range getEligibleValidatorIndices(c, s) {
		score := &s.InactivityScores[index]
		if isParticipating[index] {
			*score -= min(*score, 1)
		} else {
			*score += c.InactivityScoreBias
		}
		if !leak {
			*score -= min(*score, c.InactivityScoreRecoveryRate)
		}
	}
	return nil
}

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/altair/beacon-chain.md#rewards-and-penalties-1
func ProcessRewardsAndPenalties(c *types.Config, s *pq.BeaconState) error {
	// Rewards are for the previous epoch's work, which genesis does not have.
	if getCurrentEpoch(c, s) == genesisEpoch {
		return nil
	}
	// The spec computes every set of deltas before applying any. None of them reads a balance, so
	// applying each set as it is computed gives the same balances, holding one set at a time.
	for flagIndex := range participationFlagWeights {
		rewards, penalties, err := GetFlagIndexDeltas(c, s, flagIndex)
		if err != nil {
			return err
		}
		applyDeltas(s, rewards, penalties)
	}
	rewards, penalties := GetInactivityPenaltyDeltas(c, s)
	applyDeltas(s, rewards, penalties)
	return nil
}

func applyDeltas(s *pq.BeaconState, rewards, penalties []types.Gwei) {
	for index := range s.Validators {
		increaseBalance(s, types.ValidatorIndex(index), rewards[index])
		decreaseBalance(s, types.ValidatorIndex(index), penalties[index])
	}
}

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/altair/beacon-chain.md#participation-flags-updates
func ProcessParticipationFlagUpdates(s *pq.BeaconState) {
	s.PreviousEpochParticipation = s.CurrentEpochParticipation
	s.CurrentEpochParticipation = make([]types.ParticipationFlags, len(s.Validators))
}
