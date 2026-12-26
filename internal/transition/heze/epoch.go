package heze

import (
	"slices"

	dynssz "github.com/pk910/dynamic-ssz"

	"github.com/geanlabs/gean/internal/core/crypto/bls"
	"github.com/geanlabs/gean/internal/transition"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
)

// The participation flag indices.
const (
	TimelySourceFlagIndex = 0
	TimelyTargetFlagIndex = 1
	TimelyHeadFlagIndex   = 2
)

// participationFlagWeights is PARTICIPATION_FLAG_WEIGHTS, indexed by the flag indices.
var participationFlagWeights = [...]types.Gwei{14, 26, 14}

const weightDenominator = 64

// EpochStep is a part of epoch processing.
type EpochStep = func(*types.Config, *heze.BeaconState) error

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/heze/beacon-chain.md#modified-process_epoch
func processEpoch(c *types.Config, cache *CommitteeCache, s *heze.BeaconState, pendingDeposits EpochStep) error {
	sinceGloas := func(step EpochStep) EpochStep {
		if beforeGloas(c, s) {
			return func(*types.Config, *heze.BeaconState) error { return nil }
		}
		return step
	}
	for _, step := range []EpochStep{
		ProcessJustificationAndFinalization,
		ProcessInactivityUpdates,
		ProcessRewardsAndPenalties,
		ProcessRegistryUpdates,
		ProcessSlashings,
		pendingDeposits,
		ProcessPendingConsolidations,
		sinceGloas(ProcessBuilderPendingPayments),
		ProcessEffectiveBalanceUpdates,
		ProcessSlashingsReset,
		ProcessRandaoMixesReset,
		ProcessHistoricalSummariesUpdate,
		ProcessParticipationFlagUpdates,
		ProcessSyncCommitteeUpdates,
		ProcessProposerLookahead,
		sinceGloas(func(c *types.Config, s *heze.BeaconState) error { return ProcessPTCWindow(c, cache, s) }),
	} {
		if err := step(c, s); err != nil {
			return err
		}
	}
	return nil
}

// participants returns which validators are in get_unslashed_participating_indices, and their balance. It takes the
// previous or the current epoch.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/altair/beacon-chain.md#get_unslashed_participating_indices
func participants(c *types.Config, s *heze.BeaconState, flagIndex int, epoch types.Epoch) ([]bool, types.Gwei, error) {
	flags := s.PreviousEpochParticipation
	if epoch == getCurrentEpoch(c, s) {
		flags = s.CurrentEpochParticipation
	}
	in := make([]bool, len(s.Validators))
	for i := range s.Validators {
		v := &s.Validators[i]
		in[i] = isActiveValidator(v, epoch) && !v.Slashed && flags[i]>>flagIndex&1 == 1
	}
	balance, err := getTotalBalance(c, s, func(i int) bool { return in[i] })
	return in, balance, err
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/altair/beacon-chain.md#justification-and-finalization
func ProcessJustificationAndFinalization(c *types.Config, s *heze.BeaconState) error {
	current := getCurrentEpoch(c, s)
	// The first checkpoints have a stub for a root.
	if current <= genesisEpoch+1 {
		return nil
	}
	previous := getPreviousEpoch(c, s)
	active, err := getTotalActiveBalance(c, s)
	if err != nil {
		return err
	}
	_, previousTarget, err := participants(c, s, TimelyTargetFlagIndex, previous)
	if err != nil {
		return err
	}
	_, currentTarget, err := participants(c, s, TimelyTargetFlagIndex, current)
	if err != nil {
		return err
	}

	// The rest is weigh_justification_and_finalization. Bit i of the justification bits is of the epoch i before this one.
	oldPrevious, oldCurrent := s.PreviousJustifiedCheckpoint, s.CurrentJustifiedCheckpoint
	s.PreviousJustifiedCheckpoint = oldCurrent
	bits := s.JustificationBits[0] << 1 & 0b1111
	for _, target := range []struct {
		epoch   types.Epoch
		balance types.Gwei
		bit     byte
	}{{previous, previousTarget, 0b0010}, {current, currentTarget, 0b0001}} {
		if target.balance*3 < active*2 {
			continue
		}
		root, err := getBlockRoot(c, s, target.epoch)
		if err != nil {
			return err
		}
		s.CurrentJustifiedCheckpoint = izar.Checkpoint{Epoch: target.epoch, Root: root}
		bits |= target.bit
	}
	s.JustificationBits[0] = bits
	for _, rule := range []struct {
		justified byte
		source    izar.Checkpoint
		distance  types.Epoch
	}{{0b1110, oldPrevious, 3}, {0b0110, oldPrevious, 2}, {0b0111, oldCurrent, 2}, {0b0011, oldCurrent, 1}} {
		if bits&rule.justified == rule.justified && rule.source.Epoch+rule.distance == current {
			s.FinalizedCheckpoint = rule.source
		}
	}
	return nil
}

// isEligible is whether a validator is in get_eligible_validator_indices.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#helpers-2
func isEligible(v *heze.Validator, previousEpoch types.Epoch) bool {
	return isActiveValidator(v, previousEpoch) || (v.Slashed && previousEpoch+1 < v.WithdrawableEpoch)
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#helpers-2
func isInInactivityLeak(c *types.Config, s *heze.BeaconState) (bool, error) {
	delay, err := transition.CheckedSub(getPreviousEpoch(c, s), s.FinalizedCheckpoint.Epoch, "finality delay")
	return uint64(delay) > c.MinEpochsToInactivityPenalty, err
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/altair/beacon-chain.md#inactivity-scores
func ProcessInactivityUpdates(c *types.Config, s *heze.BeaconState) error {
	if getCurrentEpoch(c, s) == genesisEpoch {
		return nil
	}
	previous := getPreviousEpoch(c, s)
	participating, _, err := participants(c, s, TimelyTargetFlagIndex, previous)
	if err != nil {
		return err
	}
	leak, err := isInInactivityLeak(c, s)
	if err != nil {
		return err
	}
	for i := range s.Validators {
		if !isEligible(&s.Validators[i], previous) {
			continue
		}
		score := &s.InactivityScores[i]
		if participating[i] {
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
func ProcessRewardsAndPenalties(c *types.Config, s *heze.BeaconState) error {
	if getCurrentEpoch(c, s) == genesisEpoch {
		return nil
	}
	// No deltas depend on a balance, so each set of them can be applied before the next is computed.
	apply := func(rewards, penalties []types.Gwei) error {
		for i := range s.Validators {
			index := types.ValidatorIndex(i)
			if err := increaseBalance(s, index, rewards[i]); err != nil {
				return err
			}
			decreaseBalance(s, index, penalties[i])
		}
		return nil
	}
	for flagIndex := range participationFlagWeights {
		rewards, penalties, err := GetFlagIndexDeltas(c, s, flagIndex)
		if err != nil {
			return err
		}
		if err := apply(rewards, penalties); err != nil {
			return err
		}
	}
	rewards, penalties, err := GetInactivityPenaltyDeltas(c, s)
	if err != nil {
		return err
	}
	return apply(rewards, penalties)
}

// getBaseRewardPerIncrement takes the total active balance.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/altair/beacon-chain.md#get_base_reward_per_increment
func getBaseRewardPerIncrement(c *types.Config, active types.Gwei) types.Gwei {
	return c.EffectiveBalanceIncrement * types.Gwei(c.BaseRewardFactor) / types.Gwei(transition.IntegerSquareroot(uint64(active)))
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/altair/beacon-chain.md#get_flag_index_deltas
func GetFlagIndexDeltas(c *types.Config, s *heze.BeaconState, flagIndex int) (rewards, penalties []types.Gwei, err error) {
	rewards, penalties = make([]types.Gwei, len(s.Validators)), make([]types.Gwei, len(s.Validators))
	previous := getPreviousEpoch(c, s)
	reward, participating, err := flagReward(c, s, flagIndex)
	if err != nil {
		return nil, nil, err
	}
	for i := range s.Validators {
		v := &s.Validators[i]
		if !isEligible(v, previous) {
			continue
		}
		switch {
		case participating[i]:
			rewards[i] = reward.Of(v.EffectiveBalance)
		case flagIndex != TimelyHeadFlagIndex:
			penalties[i] = v.EffectiveBalance / reward.Increment * reward.PerIncrement * reward.Weight / weightDenominator
		}
	}
	return rewards, penalties, nil
}

// flagReward returns the reward for a flag in the previous epoch, and who has the flag.
func flagReward(c *types.Config, s *heze.BeaconState, flagIndex int) (*transition.FlagReward, []bool, error) {
	participating, balance, err := participants(c, s, flagIndex, getPreviousEpoch(c, s))
	if err != nil {
		return nil, nil, err
	}
	active, err := getTotalActiveBalance(c, s)
	if err != nil {
		return nil, nil, err
	}
	leak, err := isInInactivityLeak(c, s)
	return &transition.FlagReward{
		Increment: c.EffectiveBalanceIncrement, PerIncrement: getBaseRewardPerIncrement(c, active),
		Weight: participationFlagWeights[flagIndex], Denominator: weightDenominator, Participating: balance, Active: active, Leak: leak,
	}, participating, err
}

// AttestationRewards returns the rewards for the votes of the epoch before the state's. The state is of the last slot of
// its epoch, as votes can be included until then, and stays as it is.
func AttestationRewards(c *types.Config, s *heze.BeaconState) (*transition.AttestationRewards, error) {
	// What comes before the rewards at the end of an epoch changes no other list.
	end := *s
	end.InactivityScores = slices.Clone(s.InactivityScores)
	if err := ProcessJustificationAndFinalization(c, &end); err != nil {
		return nil, err
	}
	if err := ProcessInactivityUpdates(c, &end); err != nil {
		return nil, err
	}
	r := &transition.AttestationRewards{Eligible: make([]bool, len(s.Validators))}
	for i := range s.Validators {
		r.Eligible[i] = isEligible(&s.Validators[i], getPreviousEpoch(c, s))
	}
	for flagIndex := range participationFlagWeights {
		ideal, _, err := flagReward(c, &end, flagIndex)
		if err != nil {
			return nil, err
		}
		rewards, penalties, err := GetFlagIndexDeltas(c, &end, flagIndex)
		if err != nil {
			return nil, err
		}
		r.Ideal[flagIndex], r.Flags[flagIndex] = *ideal, transition.Net(rewards, penalties)
	}
	rewards, penalties, err := GetInactivityPenaltyDeltas(c, &end)
	r.Inactivity = transition.Net(rewards, penalties)
	return r, err
}

// GetInactivityPenaltyDeltas returns no rewards.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/bellatrix/beacon-chain.md#modified-get_inactivity_penalty_deltas
func GetInactivityPenaltyDeltas(c *types.Config, s *heze.BeaconState) (rewards, penalties []types.Gwei, err error) {
	rewards, penalties = make([]types.Gwei, len(s.Validators)), make([]types.Gwei, len(s.Validators))
	previous := getPreviousEpoch(c, s)
	participating, _, err := participants(c, s, TimelyTargetFlagIndex, previous)
	if err != nil {
		return nil, nil, err
	}
	for i := range s.Validators {
		v := &s.Validators[i]
		if participating[i] || !isEligible(v, previous) {
			continue
		}
		numerator, err := transition.CheckedMul(uint64(v.EffectiveBalance), s.InactivityScores[i], "inactivity penalty")
		if err != nil {
			return nil, nil, err
		}
		penalties[i] = types.Gwei(numerator / (c.InactivityScoreBias * c.InactivityPenaltyQuotientBellatrix))
	}
	return rewards, penalties, nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/electra/beacon-chain.md#modified-process_registry_updates
func ProcessRegistryUpdates(c *types.Config, s *heze.BeaconState) error {
	epoch := getCurrentEpoch(c, s)
	active, err := getTotalActiveBalance(c, s)
	if err != nil {
		return err
	}
	for i := range s.Validators {
		v := &s.Validators[i]
		switch {
		case v.ActivationEligibilityEpoch == types.FarFutureEpoch && v.EffectiveBalance >= c.MinActivationBalance:
			v.ActivationEligibilityEpoch = epoch + 1
		case isActiveValidator(v, epoch) && v.EffectiveBalance <= c.EjectionBalance:
			if err := initiateValidatorExit(c, s, active, types.ValidatorIndex(i)); err != nil {
				return err
			}
		case v.ActivationEligibilityEpoch <= s.FinalizedCheckpoint.Epoch && v.ActivationEpoch == types.FarFutureEpoch:
			v.ActivationEpoch = computeActivationExitEpoch(c, epoch)
		}
	}
	return nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/electra/beacon-chain.md#modified-process_slashings
func ProcessSlashings(c *types.Config, s *heze.BeaconState) error {
	active, err := getTotalActiveBalance(c, s)
	if err != nil {
		return err
	}
	var slashings types.Gwei
	for _, slashing := range s.Slashings {
		if slashings, err = transition.CheckedAdd(slashings, slashing, "slashings"); err != nil {
			return err
		}
	}
	if slashings, err = transition.CheckedMul(slashings, types.Gwei(c.ProportionalSlashingMultiplierBellatrix), "proportional slashings"); err != nil {
		return err
	}
	perIncrement := min(slashings, active) / (active / c.EffectiveBalanceIncrement)
	halfway := getCurrentEpoch(c, s) + types.Epoch(c.EpochsPerSlashingsVector/2)
	for i := range s.Validators {
		v := &s.Validators[i]
		if !v.Slashed || v.WithdrawableEpoch != halfway {
			continue
		}
		penalty, err := transition.CheckedMul(perIncrement, v.EffectiveBalance/c.EffectiveBalanceIncrement, "slashing penalty")
		if err != nil {
			return err
		}
		decreaseBalance(s, types.ValidatorIndex(i), penalty)
	}
	return nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/beacon-chain.md#modified-process_pending_deposits
func ProcessPendingDeposits(c *types.Config, s *heze.BeaconState) error {
	return processPendingDeposits(c, s, false)
}

// ProcessPendingDepositsOfGloas is ProcessPendingDeposits in Fulu and Gloas, when a deposit could still make a validator
// that withdraws with a BLS key.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/beacon-chain.md#modified-process_pending_deposits
func ProcessPendingDepositsOfGloas(c *types.Config, s *heze.BeaconState) error {
	return processPendingDeposits(c, s, true)
}

func processPendingDeposits(c *types.Config, s *heze.BeaconState, blsCredentials bool) error {
	if len(s.PendingDeposits) == 0 {
		s.DepositBalanceToConsume = 0
		return nil
	}
	nextEpoch := getCurrentEpoch(c, s) + 1
	active, err := getTotalActiveBalance(c, s)
	if err != nil {
		return err
	}
	available, err := transition.CheckedAdd(s.DepositBalanceToConsume, getActivationChurnLimit(c, s, active), "deposit balance to consume")
	if err != nil {
		return err
	}

	// indices has the first validator of each key that a deposit is for, or -1 as long as there is none.
	indices := map[types.BLSPubkey]int{}
	for i := range s.PendingDeposits {
		indices[s.PendingDeposits[i].Pubkey] = -1
	}
	for i := range s.Validators {
		if index, ok := indices[s.Validators[i].Pubkey]; ok && index < 0 {
			indices[s.Validators[i].Pubkey] = i
		}
	}

	finalized := computeStartSlotAtEpoch(c, s.FinalizedCheckpoint.Epoch)
	var processed types.Gwei
	var postponed []izar.PendingDeposit
	next, limited := 0, false
	for ; next < len(s.PendingDeposits) && uint64(next) < c.MaxPendingDepositsPerEpoch; next++ {
		deposit := &s.PendingDeposits[next]
		if deposit.Slot > finalized {
			break
		}
		index := indices[deposit.Pubkey]
		// The deposit of a validator that is withdrawn never becomes active, so it uses no churn.
		if index < 0 || s.Validators[index].WithdrawableEpoch >= nextEpoch {
			if index >= 0 && s.Validators[index].ExitEpoch < types.FarFutureEpoch {
				postponed = append(postponed, *deposit)
				continue
			}
			total, err := transition.CheckedAdd(processed, deposit.Amount, "processed deposits")
			if err != nil {
				return err
			}
			if limited = total > available; limited {
				break
			}
			processed = total
		}
		if index >= 0 {
			if err := increaseBalance(s, types.ValidatorIndex(index), deposit.Amount); err != nil {
				return err
			}
			continue
		}
		added, err := addDepositedValidator(c, s, deposit, blsCredentials)
		if err != nil {
			return err
		}
		if added {
			indices[deposit.Pubkey] = len(s.Validators) - 1
		}
	}
	s.PendingDeposits = append(slices.Clone(s.PendingDeposits[next:]), postponed...)
	s.DepositBalanceToConsume = 0
	if limited {
		s.DepositBalanceToConsume = available - processed
	}
	return nil
}

// addDepositedValidator is apply_pending_deposit for a key that no validator has. It adds none if the deposit is not
// valid.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/heze/beacon-chain.md#modified-apply_pending_deposit
func addDepositedValidator(c *types.Config, s *heze.BeaconState, deposit *izar.PendingDeposit, blsCredentials bool) (bool, error) {
	if deposit.WithdrawalCredentials[0] == blsWithdrawalPrefix && !blsCredentials {
		return false, nil
	}
	message := heze.DepositMessage{Pubkey: deposit.Pubkey, WithdrawalCredentials: deposit.WithdrawalCredentials, Amount: deposit.Amount}
	valid, err := isValidDepositSignature(c, domainDeposit, &message, deposit.Signature)
	if err != nil || !valid {
		return false, err
	}
	v := heze.Validator{
		Pubkey: deposit.Pubkey, WithdrawalCredentials: deposit.WithdrawalCredentials, ActivationEligibilityEpoch: types.FarFutureEpoch,
		ActivationEpoch: types.FarFutureEpoch, ExitEpoch: types.FarFutureEpoch, WithdrawableEpoch: types.FarFutureEpoch,
	}
	v.EffectiveBalance = min(deposit.Amount-deposit.Amount%c.EffectiveBalanceIncrement, getMaxEffectiveBalance(c, &v))
	s.Validators = append(s.Validators, v)
	s.Balances = append(s.Balances, deposit.Amount)
	s.PreviousEpochParticipation = append(s.PreviousEpochParticipation, 0)
	s.CurrentEpochParticipation = append(s.CurrentEpochParticipation, 0)
	s.InactivityScores = append(s.InactivityScores, 0)
	return true, nil
}

// isValidDepositSignature takes the domain type of validators' or of builders' deposits.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/electra/beacon-chain.md#new-is_valid_deposit_signature
func isValidDepositSignature(c *types.Config, domainType [4]byte, message *heze.DepositMessage, signature types.BLSSignature) (bool, error) {
	key, err := bls.ParsePublicKey(message.Pubkey)
	if err != nil {
		return false, nil
	}
	root, err := depositSigningRoot(c, domainType, message)
	if err != nil {
		return false, err
	}
	return depositVerifier(c)([]*bls.PublicKey{key}, root, signature) == nil, nil
}

type depositCheck = func(keys []*bls.PublicKey, message [32]byte, signature [96]byte) error

// depositVerifier returns what checks the signatures of deposits. Only some reference tests need another.
var depositVerifier = func(*types.Config) depositCheck { return bls.Verify }

// depositSigningRoot returns what the signature of a deposit is of. A deposit is valid in every fork, so its domain is
// of the first.
func depositSigningRoot(c *types.Config, domainType [4]byte, message *heze.DepositMessage) (types.Root, error) {
	return computeSigningRoot(c, message, transition.ComputeDomain(domainType, c.ForkVersion(types.Phase0), types.Root{}))
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/electra/beacon-chain.md#new-process_pending_consolidations
func ProcessPendingConsolidations(c *types.Config, s *heze.BeaconState) error {
	nextEpoch, next := getCurrentEpoch(c, s)+1, 0
	for _, consolidation := range s.PendingConsolidations {
		source := &s.Validators[consolidation.SourceIndex]
		if !source.Slashed {
			if source.WithdrawableEpoch > nextEpoch {
				break
			}
			// Only the active balance moves. The rest is withdrawn from the source.
			balance := min(s.Balances[consolidation.SourceIndex], source.EffectiveBalance)
			decreaseBalance(s, consolidation.SourceIndex, balance)
			if err := increaseBalance(s, consolidation.TargetIndex, balance); err != nil {
				return err
			}
		}
		next++
	}
	s.PendingConsolidations = s.PendingConsolidations[next:]
	return nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/beacon-chain.md#new-process_builder_pending_payments
func ProcessBuilderPendingPayments(c *types.Config, s *heze.BeaconState) error {
	active, err := getTotalActiveBalance(c, s)
	if err != nil {
		return err
	}
	quorum := transition.BuilderPaymentQuorum(c, active)
	for _, payment := range s.BuilderPendingPayments[:c.SlotsPerEpoch] {
		if payment.Weight >= quorum {
			s.BuilderPendingWithdrawals = append(s.BuilderPendingWithdrawals, payment.Withdrawal)
		}
	}
	copy(s.BuilderPendingPayments, s.BuilderPendingPayments[c.SlotsPerEpoch:])
	clear(s.BuilderPendingPayments[c.SlotsPerEpoch:])
	return nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/electra/beacon-chain.md#modified-process_effective_balance_updates
func ProcessEffectiveBalanceUpdates(c *types.Config, s *heze.BeaconState) error {
	increment := c.EffectiveBalanceIncrement / types.Gwei(c.HysteresisQuotient)
	downward, upward := increment*types.Gwei(c.HysteresisDownwardMultiplier), increment*types.Gwei(c.HysteresisUpwardMultiplier)
	for i := range s.Validators {
		v, balance := &s.Validators[i], s.Balances[i]
		lower, err := transition.CheckedAdd(balance, downward, "balance plus downward threshold")
		if err != nil {
			return err
		}
		if lower < v.EffectiveBalance || v.EffectiveBalance+upward < balance {
			v.EffectiveBalance = min(balance-balance%c.EffectiveBalanceIncrement, getMaxEffectiveBalance(c, v))
		}
	}
	return nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#slashings-balances-updates
func ProcessSlashingsReset(c *types.Config, s *heze.BeaconState) error {
	s.Slashings[(uint64(getCurrentEpoch(c, s))+1)%c.EpochsPerSlashingsVector] = 0
	return nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#randao-mixes-updates
func ProcessRandaoMixesReset(c *types.Config, s *heze.BeaconState) error {
	epoch := uint64(getCurrentEpoch(c, s))
	s.RandaoMixes[(epoch+1)%c.EpochsPerHistoricalVector] = s.RandaoMixes[epoch%c.EpochsPerHistoricalVector]
	return nil
}

// historicalRoots is the SSZ type of block_roots and state_roots, to hash one on its own.
type historicalRoots = dynssz.TypeWrapper[struct {
	Data []types.Root `ssz-size:"8192" dynssz-size:"SLOTS_PER_HISTORICAL_ROOT"`
}, []types.Root]

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/capella/beacon-chain.md#historical-summaries-updates
func ProcessHistoricalSummariesUpdate(c *types.Config, s *heze.BeaconState) error {
	if (uint64(getCurrentEpoch(c, s))+1)%(c.SlotsPerHistoricalRoot/c.SlotsPerEpoch) != 0 {
		return nil
	}
	blocks, err := c.SSZ().HashTreeRoot(&historicalRoots{Data: s.BlockRoots})
	if err != nil {
		return err
	}
	states, err := c.SSZ().HashTreeRoot(&historicalRoots{Data: s.StateRoots})
	if err != nil {
		return err
	}
	s.HistoricalSummaries = append(s.HistoricalSummaries, izar.HistoricalSummary{BlockSummaryRoot: blocks, StateSummaryRoot: states})
	return nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/altair/beacon-chain.md#participation-flags-updates
func ProcessParticipationFlagUpdates(_ *types.Config, s *heze.BeaconState) error {
	s.PreviousEpochParticipation = s.CurrentEpochParticipation
	s.CurrentEpochParticipation = make([]types.ParticipationFlags, len(s.Validators))
	return nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/altair/beacon-chain.md#sync-committee-updates
func ProcessSyncCommitteeUpdates(c *types.Config, s *heze.BeaconState) error {
	next := getCurrentEpoch(c, s) + 1
	if uint64(next)%c.EpochsPerSyncCommitteePeriod != 0 {
		return nil
	}
	committee, err := getNextSyncCommittee(c, s, next)
	if err != nil {
		return err
	}
	s.CurrentSyncCommittee, s.NextSyncCommittee = s.NextSyncCommittee, committee
	return nil
}

// getNextSyncCommittee takes the next epoch. A validator can be in the committee more than once.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/altair/beacon-chain.md#get_next_sync_committee
func getNextSyncCommittee(c *types.Config, s *heze.BeaconState, epoch types.Epoch) (heze.SyncCommittee, error) {
	members, err := transition.ComputeBalanceWeightedSelection(c, effectiveBalances(s), c.MaxEffectiveBalanceElectra,
		getActiveValidatorIndices(s, epoch), transition.GetSeed(c, s.RandaoMixes, epoch, domainSyncCommittee), c.SyncCommitteeSize, true)
	if err != nil {
		return heze.SyncCommittee{}, err
	}
	var committee heze.SyncCommittee
	keys := make([]*bls.PublicKey, len(members))
	for i, index := range members {
		pubkey := s.Validators[index].Pubkey
		if keys[i], err = bls.ParsePublicKey(pubkey); err != nil {
			return heze.SyncCommittee{}, err
		}
		committee.Pubkeys = append(committee.Pubkeys, pubkey)
	}
	committee.AggregatePubkey, err = bls.AggregatePublicKeys(keys)
	return committee, err
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/fulu/beacon-chain.md#new-process_proposer_lookahead
func ProcessProposerLookahead(c *types.Config, s *heze.BeaconState) error {
	proposers, err := getBeaconProposerIndices(c, s, getCurrentEpoch(c, s)+types.Epoch(c.MinSeedLookahead)+1)
	if err != nil {
		return err
	}
	last := copy(s.ProposerLookahead, s.ProposerLookahead[c.SlotsPerEpoch:])
	copy(s.ProposerLookahead[last:], proposers)
	return nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/beacon-chain.md#new-process_ptc_window
func ProcessPTCWindow(c *types.Config, cache *CommitteeCache, s *heze.BeaconState) error {
	epoch := getCurrentEpoch(c, s) + types.Epoch(c.MinSeedLookahead) + 1
	last := s.PTCWindow[copy(s.PTCWindow, s.PTCWindow[c.SlotsPerEpoch:]):]
	cs, start := cache.Get(c, s, epoch), computeStartSlotAtEpoch(c, epoch)
	for i := range last {
		var err error
		if last[i], err = computePTC(c, s, cs, start+types.Slot(i)); err != nil {
			return err
		}
	}
	return nil
}
