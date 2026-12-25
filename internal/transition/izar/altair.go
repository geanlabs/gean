package izar

import (
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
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

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/altair/beacon-chain.md#has_flag
func hasFlag(flags types.ParticipationFlags, flagIndex int) bool {
	flag := types.ParticipationFlags(1) << flagIndex
	return flags&flag == flag
}

// Callers pass the previous or current epoch, as the spec asserts.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/altair/beacon-chain.md#get_unslashed_participating_indices
func getUnslashedParticipatingIndices(c *types.Config, s *izar.BeaconState, flagIndex int,
	epoch types.Epoch) ([]types.ValidatorIndex, error) {
	participation := s.PreviousEpochParticipation
	if epoch == getCurrentEpoch(c, s) {
		participation = s.CurrentEpochParticipation
	}
	active, err := getActiveValidatorIndices(s, epoch)
	if err != nil {
		return nil, err
	}
	indices := make([]types.ValidatorIndex, 0, len(active))
	for _, index := range active {
		if hasFlag(participation[index], flagIndex) && !s.Validators[index].Slashed {
			indices = append(indices, index)
		}
	}
	return indices, nil
}

// members marks the validators in indices, for the membership tests the spec makes on a set.
func members(s *izar.BeaconState, indices []types.ValidatorIndex) []bool {
	in := make([]bool, len(s.Validators))
	for _, index := range indices {
		in[index] = true
	}
	return in
}

// getBaseReward takes get_base_reward_per_increment from the caller, which computes it once
// rather than once per validator.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/altair/beacon-chain.md#get_base_reward
func getBaseReward(c *types.Config, s *izar.BeaconState, index types.ValidatorIndex,
	perIncrement types.Gwei) types.Gwei {
	return s.Validators[index].EffectiveBalance / c.EffectiveBalanceIncrement * perIncrement
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/altair/beacon-chain.md#inactivity-scores
func ProcessInactivityUpdates(c *types.Config, s *izar.BeaconState) error {
	// The scores follow the previous epoch's participation, which genesis does not have.
	if getCurrentEpoch(c, s) == genesisEpoch {
		return nil
	}
	participating, err := getUnslashedParticipatingIndices(c, s, TimelyTargetFlagIndex, getPreviousEpoch(c, s))
	if err != nil {
		return err
	}
	isParticipating := members(s, participating)
	eligible, err := getEligibleValidatorIndices(c, s)
	if err != nil {
		return err
	}
	leak, err := isInInactivityLeak(c, s)
	if err != nil {
		return err
	}
	for _, index := range eligible {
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

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/altair/beacon-chain.md#rewards-and-penalties-1
func ProcessRewardsAndPenalties(c *types.Config, s *izar.BeaconState) error {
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
	rewards, penalties, err := GetInactivityPenaltyDeltas(c, s)
	if err != nil {
		return err
	}
	applyDeltas(s, rewards, penalties)
	return nil
}

func applyDeltas(s *izar.BeaconState, rewards, penalties []types.Gwei) {
	for index := range s.Validators {
		increaseBalance(s, types.ValidatorIndex(index), rewards[index])
		decreaseBalance(s, types.ValidatorIndex(index), penalties[index])
	}
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/altair/beacon-chain.md#participation-flags-updates
func ProcessParticipationFlagUpdates(_ *types.Config, s *izar.BeaconState) error {
	s.PreviousEpochParticipation = s.CurrentEpochParticipation
	s.CurrentEpochParticipation = make([]types.ParticipationFlags, len(s.Validators))
	return nil
}
