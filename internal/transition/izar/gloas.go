package izar

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"math"

	"github.com/geanlabs/gean/internal/state"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/beacon-chain.md#new-get_exit_churn_limit
func getExitChurnLimit(c *types.Config, s *izar.BeaconState) (types.Gwei, error) {
	total, err := getTotalActiveBalance(c, s)
	if err != nil {
		return 0, err
	}
	churn := max(c.MinPerEpochChurnLimitElectra, total/types.Gwei(c.ChurnLimitQuotientGloas))
	return churn - churn%c.EffectiveBalanceIncrement, nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/beacon-chain.md#modified-compute_exit_epoch_and_update_churn
func computeExitEpochAndUpdateChurn(c *types.Config, s *izar.BeaconState, exitBalance types.Gwei) (types.Epoch, error) {
	earliestExitEpoch := max(s.EarliestExitEpoch, computeActivationExitEpoch(c, getCurrentEpoch(c, s)))
	perEpochChurn, err := getExitChurnLimit(c, s)
	if err != nil {
		return 0, err
	}
	exitBalanceToConsume := s.ExitBalanceToConsume
	// A later earliest exit epoch has none of its churn spent yet.
	if s.EarliestExitEpoch < earliestExitEpoch {
		exitBalanceToConsume = perEpochChurn
	}

	s.ExitBalanceToConsume, s.EarliestExitEpoch, err = consumeChurn(exitBalance, exitBalanceToConsume, perEpochChurn, earliestExitEpoch)
	return s.EarliestExitEpoch, err
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/beacon-chain.md#modified-compute_proposer_indices
func computeProposerIndices(c *types.Config, s *izar.BeaconState, epoch types.Epoch, seed [32]byte,
	indices []types.ValidatorIndex) ([]types.ValidatorIndex, error) {
	startSlot := uint64(ComputeStartSlotAtEpoch(c, epoch))
	var input [32 + 8]byte
	copy(input[:32], seed[:])
	proposers := make([]types.ValidatorIndex, c.SlotsPerEpoch)
	for i := range proposers {
		binary.LittleEndian.PutUint64(input[32:], startSlot+uint64(i))
		// Each slot draws with its own seed, as the spec's comprehension rebinds seed.
		selected, err := computeBalanceWeightedSelection(c, s, indices, sha256.Sum256(input[:]), 1, true)
		if err != nil {
			return nil, err
		}
		proposers[i] = selected[0]
	}
	return proposers, nil
}

const (
	builderPaymentThresholdNumerator   = 6
	builderPaymentThresholdDenominator = 10
)

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/beacon-chain.md#new-get_builder_payment_quorum_threshold
func getBuilderPaymentQuorumThreshold(c *types.Config, s *izar.BeaconState) (types.Gwei, error) {
	total, err := getTotalActiveBalance(c, s)
	if err != nil {
		return 0, err
	}
	perSlotBalance := total / types.Gwei(c.SlotsPerEpoch)
	return perSlotBalance * builderPaymentThresholdNumerator / builderPaymentThresholdDenominator, nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/beacon-chain.md#new-process_builder_pending_payments
func ProcessBuilderPendingPayments(c *types.Config, s *izar.BeaconState) error {
	quorum, err := getBuilderPaymentQuorumThreshold(c, s)
	if err != nil {
		return err
	}
	for _, payment := range s.BuilderPendingPayments[:c.SlotsPerEpoch] {
		if payment.Weight >= quorum {
			s.BuilderPendingWithdrawals = append(s.BuilderPendingWithdrawals, payment.Withdrawal)
		}
	}
	copy(s.BuilderPendingPayments, s.BuilderPendingPayments[c.SlotsPerEpoch:])
	clear(s.BuilderPendingPayments[c.SlotsPerEpoch:])
	return nil
}

// builderIndexFlag is BUILDER_INDEX_FLAG, set on a withdrawal's validator index when it pays a
// builder.
const builderIndexFlag = 1 << 40

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/beacon-chain.md#new-is_builder_index
func isBuilderIndex(index types.ValidatorIndex) bool {
	return index&builderIndexFlag != 0
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/beacon-chain.md#new-convert_builder_index_to_validator_index
func convertBuilderIndexToValidatorIndex(index types.BuilderIndex) types.ValidatorIndex {
	return types.ValidatorIndex(index | builderIndexFlag)
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/beacon-chain.md#new-convert_validator_index_to_builder_index
func convertValidatorIndexToBuilderIndex(index types.ValidatorIndex) types.BuilderIndex {
	return types.BuilderIndex(index &^ builderIndexFlag)
}

// getBuilderWithdrawals returns withdrawals with the builders' pending withdrawals appended, and
// how many it took.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/beacon-chain.md#new-get_builder_withdrawals
func getBuilderWithdrawals(c *types.Config, s *izar.BeaconState, withdrawals []izar.Withdrawal) ([]izar.Withdrawal, uint64) {
	var processed uint64
	for _, pending := range s.BuilderPendingWithdrawals {
		if uint64(len(withdrawals)) >= c.MaxWithdrawalsPerPayload-1 {
			break
		}
		withdrawals = append(withdrawals, izar.Withdrawal{
			Index:          withdrawalIndex(s, withdrawals),
			ValidatorIndex: convertBuilderIndexToValidatorIndex(pending.BuilderIndex),
			Address:        pending.FeeRecipient,
			Amount:         pending.Amount,
		})
		processed++
	}
	return withdrawals, processed
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/beacon-chain.md#new-get_builder_balance_after_withdrawals
func getBuilderBalanceAfterWithdrawals(
	s *izar.BeaconState, index types.BuilderIndex, withdrawals []izar.Withdrawal,
) (types.Gwei, error) {
	validatorIndex := convertBuilderIndexToValidatorIndex(index)
	var withdrawn types.Gwei
	for _, w := range withdrawals {
		if w.ValidatorIndex == validatorIndex {
			var err error
			if withdrawn, err = checkedAdd(withdrawn, w.Amount, "builder withdrawals"); err != nil {
				return 0, err
			}
		}
	}
	balance := s.Builders[index].Balance
	return balance - min(withdrawn, balance), nil
}

// getBuildersSweepWithdrawals returns withdrawals with the builder sweep's appended, and how many
// builders it swept.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/beacon-chain.md#new-get_builders_sweep_withdrawals
func getBuildersSweepWithdrawals(
	c *types.Config, s *izar.BeaconState, withdrawals []izar.Withdrawal,
) ([]izar.Withdrawal, uint64, error) {
	epoch := getCurrentEpoch(c, s)
	count := types.BuilderIndex(len(s.Builders))
	builderIndex := s.NextWithdrawalBuilderIndex
	var processed uint64
	for range min(uint64(count), c.MaxBuildersPerWithdrawalsSweep) {
		if uint64(len(withdrawals)) >= c.MaxWithdrawalsPerPayload-1 {
			break
		}
		if builderIndex >= count {
			return nil, 0, fmt.Errorf("next withdrawal builder %d out of range of %d", builderIndex, count)
		}
		builder := &s.Builders[builderIndex]
		balance, err := getBuilderBalanceAfterWithdrawals(s, builderIndex, withdrawals)
		if err != nil {
			return nil, 0, err
		}
		if builder.WithdrawableEpoch <= epoch && balance > 0 {
			withdrawals = append(withdrawals, izar.Withdrawal{
				Index:          withdrawalIndex(s, withdrawals),
				ValidatorIndex: convertBuilderIndexToValidatorIndex(builderIndex),
				Address:        builder.ExecutionAddress,
				Amount:         balance,
			})
		}
		builderIndex = (builderIndex + 1) % count
		processed++
	}
	return withdrawals, processed, nil
}

// expectedWithdrawals is the spec's ExpectedWithdrawals without the validator sweep's count,
// which nothing reads.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/beacon-chain.md#expectedwithdrawals
type expectedWithdrawals struct {
	withdrawals                 []izar.Withdrawal
	processedBuilderWithdrawals uint64
	processedPartialWithdrawals uint64
	processedBuildersSweep      uint64
}

// Each step before the validator sweep stops once there are MAX_WITHDRAWALS_PER_PAYLOAD - 1
// withdrawals, so the spec's asserts on prior_withdrawals always hold and are left out.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/beacon-chain.md#modified-get_expected_withdrawals
func getExpectedWithdrawals(c *types.Config, s *izar.BeaconState) (expectedWithdrawals, error) {
	withdrawals := make([]izar.Withdrawal, 0, c.MaxWithdrawalsPerPayload)
	withdrawals, builderWithdrawals := getBuilderWithdrawals(c, s, withdrawals)
	withdrawals, partialWithdrawals, err := getPendingPartialWithdrawals(c, s, withdrawals)
	if err != nil {
		return expectedWithdrawals{}, err
	}
	withdrawals, buildersSweep, err := getBuildersSweepWithdrawals(c, s, withdrawals)
	if err != nil {
		return expectedWithdrawals{}, err
	}
	if withdrawals, err = getValidatorsSweepWithdrawals(c, s, withdrawals); err != nil {
		return expectedWithdrawals{}, err
	}
	// The spec counts the index up once per withdrawal, which overflows exactly when this does.
	if _, err := checkedAdd(s.NextWithdrawalIndex, types.WithdrawalIndex(len(withdrawals)), "withdrawal index"); err != nil {
		return expectedWithdrawals{}, err
	}
	return expectedWithdrawals{
		withdrawals:                 withdrawals,
		processedBuilderWithdrawals: builderWithdrawals,
		processedPartialWithdrawals: partialWithdrawals,
		processedBuildersSweep:      buildersSweep,
	}, nil
}

// withdrawalIndex is the index of the next withdrawal after withdrawals: the spec passes it from
// step to step, adding one per withdrawal, so it is always next_withdrawal_index plus the count.
// getExpectedWithdrawals checks the final sum for overflow.
func withdrawalIndex(s *izar.BeaconState, withdrawals []izar.Withdrawal) types.WithdrawalIndex {
	return s.NextWithdrawalIndex + types.WithdrawalIndex(len(withdrawals))
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/beacon-chain.md#modified-apply_withdrawals
func applyWithdrawals(s *izar.BeaconState, withdrawals []izar.Withdrawal) error {
	for _, w := range withdrawals {
		if !isBuilderIndex(w.ValidatorIndex) {
			decreaseBalance(s, w.ValidatorIndex, w.Amount)
			continue
		}
		index := convertValidatorIndexToBuilderIndex(w.ValidatorIndex)
		if uint64(index) >= uint64(len(s.Builders)) {
			return fmt.Errorf("withdrawal for unknown builder %d", index)
		}
		builder := &s.Builders[index]
		builder.Balance -= min(w.Amount, builder.Balance)
	}
	return nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/beacon-chain.md#new-update_payload_expected_withdrawals
func updatePayloadExpectedWithdrawals(s *izar.BeaconState, withdrawals []izar.Withdrawal) {
	s.PayloadExpectedWithdrawals = withdrawals
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/beacon-chain.md#new-update_builder_pending_withdrawals
func updateBuilderPendingWithdrawals(s *izar.BeaconState, processed uint64) {
	s.BuilderPendingWithdrawals = s.BuilderPendingWithdrawals[processed:]
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/beacon-chain.md#new-update_next_withdrawal_builder_index
func updateNextWithdrawalBuilderIndex(s *izar.BeaconState, processed uint64) error {
	if len(s.Builders) == 0 {
		return nil
	}
	next, err := checkedAdd(s.NextWithdrawalBuilderIndex, types.BuilderIndex(processed), "next withdrawal builder index")
	if err != nil {
		return err
	}
	s.NextWithdrawalBuilderIndex = next % types.BuilderIndex(len(s.Builders))
	return nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/beacon-chain.md#modified-process_withdrawals
func ProcessWithdrawals(c *types.Config, s *izar.BeaconState) error {
	// The parent block's payload was not revealed.
	if s.LatestBlockHash != s.LatestExecutionPayloadBid.BlockHash {
		return nil
	}
	expected, err := getExpectedWithdrawals(c, s)
	if err != nil {
		return err
	}
	if err := applyWithdrawals(s, expected.withdrawals); err != nil {
		return err
	}
	updateNextWithdrawalIndex(s, expected.withdrawals)
	updatePayloadExpectedWithdrawals(s, expected.withdrawals)
	updateBuilderPendingWithdrawals(s, expected.processedBuilderWithdrawals)
	updatePendingPartialWithdrawals(s, expected.processedPartialWithdrawals)
	if err := updateNextWithdrawalBuilderIndex(s, expected.processedBuildersSweep); err != nil {
		return err
	}
	return updateNextWithdrawalValidatorIndex(c, s, expected.withdrawals)
}

var domainPTCAttester = [4]byte{0x0c, 0x00, 0x00, 0x00}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/beacon-chain.md#new-is_attestation_same_slot
func isAttestationSameSlot(c *types.Config, s *izar.BeaconState, data *izar.AttestationData) (bool, error) {
	if data.Slot == 0 {
		return true, nil
	}
	slotRoot, err := getBlockRootAtSlot(c, s, data.Slot)
	if err != nil {
		return false, err
	}
	prevRoot, err := getBlockRootAtSlot(c, s, data.Slot-1)
	if err != nil {
		return false, err
	}
	return data.BeaconBlockRoot == slotRoot && data.BeaconBlockRoot != prevRoot, nil
}

// getAttestationParticipationFlagIndices returns the flags as one mask, not the spec's list of
// indices, so a caller sets them on a validator with one OR.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/beacon-chain.md#modified-get_attestation_participation_flag_indices
func getAttestationParticipationFlagIndices(c *types.Config, s *izar.BeaconState, data *izar.AttestationData,
	inclusionDelay uint64, parentSlot types.Slot) (types.ParticipationFlags, error) {
	justified := s.PreviousJustifiedCheckpoint
	if data.Target.Epoch == getCurrentEpoch(c, s) {
		justified = s.CurrentJustifiedCheckpoint
	}
	isMatchingSource := data.Source == justified

	targetRoot, err := getBlockRoot(c, s, data.Target.Epoch)
	if err != nil {
		return 0, err
	}
	isMatchingTarget := isMatchingSource && data.Target.Root == targetRoot

	sameSlot, err := isAttestationSameSlot(c, s, data)
	if err != nil {
		return 0, err
	}
	var payloadMatches bool
	if sameSlot {
		if data.Index != 0 {
			return 0, fmt.Errorf("same-slot attestation has index %d, want 0", data.Index)
		}
		payloadMatches = true
	} else {
		available := bit(s.ExecutionPayloadAvailability, uint64(parentSlot)%c.SlotsPerHistoricalRoot)
		payloadMatches = (data.Index == 1) == available
	}

	headRoot, err := getBlockRootAtSlot(c, s, data.Slot)
	if err != nil {
		return 0, err
	}
	isMatchingHead := isMatchingTarget && data.BeaconBlockRoot == headRoot && payloadMatches

	if !isMatchingSource {
		return 0, errors.New("attestation source is not the justified checkpoint")
	}

	var flags types.ParticipationFlags
	if inclusionDelay <= integerSquareroot(c.SlotsPerEpoch) {
		flags |= 1 << TimelySourceFlagIndex
	}
	if isMatchingTarget {
		flags |= 1 << TimelyTargetFlagIndex
	}
	if isMatchingHead && inclusionDelay == c.MinAttestationInclusionDelay {
		flags |= 1 << TimelyHeadFlagIndex
	}
	return flags, nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/beacon-chain.md#new-process_ptc_window
func ProcessPTCWindow(c *types.Config, s *izar.BeaconState) error {
	lastEpoch := s.PTCWindow[copy(s.PTCWindow, s.PTCWindow[c.SlotsPerEpoch:]):]
	startSlot := ComputeStartSlotAtEpoch(c, getCurrentEpoch(c, s)+types.Epoch(c.MinSeedLookahead)+1)
	for i := range c.SlotsPerEpoch {
		ptc, err := computePTC(c, s, startSlot+types.Slot(i))
		if err != nil {
			return err
		}
		lastEpoch[i] = ptc
	}
	return nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/beacon-chain.md#new-get_activation_churn_limit
func getActivationChurnLimit(c *types.Config, s *izar.BeaconState) (types.Gwei, error) {
	// Below its cap the activation churn is the exit churn.
	churn, err := getExitChurnLimit(c, s)
	return min(c.MaxPerEpochActivationChurnLimitGloas, churn), err
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/beacon-chain.md#modified-get_consolidation_churn_limit
func getConsolidationChurnLimit(c *types.Config, s *izar.BeaconState) (types.Gwei, error) {
	total, err := getTotalActiveBalance(c, s)
	if err != nil {
		return 0, err
	}
	churn := total / types.Gwei(c.ConsolidationChurnLimitQuotient)
	return churn - churn%c.EffectiveBalanceIncrement, nil
}

// slashValidator rewards the proposer as the whistleblower too, as every caller in the spec does.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/beacon-chain.md#modified-slash_validator
func slashValidator(c *types.Config, s *izar.BeaconState, slashed types.ValidatorIndex) error {
	epoch := getCurrentEpoch(c, s)
	if err := initiateValidatorExit(c, s, slashed); err != nil {
		return err
	}
	v := &s.Validators[slashed]
	v.Slashed = true
	v.WithdrawableEpoch = max(v.WithdrawableEpoch, epoch+types.Epoch(c.EpochsPerSlashingsVector))
	slashings := &s.Slashings[uint64(epoch)%c.EpochsPerSlashingsVector]
	sum, err := checkedAdd(*slashings, v.EffectiveBalance, "slashings")
	if err != nil {
		return err
	}
	*slashings = sum
	decreaseBalance(s, slashed, v.EffectiveBalance/types.Gwei(c.MinSlashingPenaltyQuotientElectra))
	increaseBalance(s, getBeaconProposerIndex(c, s), v.EffectiveBalance/types.Gwei(c.WhistleblowerRewardQuotientElectra))

	// A slashed proposer's blocks pay no builder.
	for i := range s.BuilderPendingPayments {
		if s.BuilderPendingPayments[i].ProposerIndex == slashed {
			s.BuilderPendingPayments[i] = izar.BuilderPendingPayment{}
		}
	}
	return nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/beacon-chain.md#modified-process_slot
func processSlot(c *types.Config, h *state.Hasher, s *izar.BeaconState) error {
	index := uint64(s.Slot) % c.SlotsPerHistoricalRoot
	stateRoot, err := h.Root(s)
	if err != nil {
		return err
	}
	s.StateRoots[index] = stateRoot
	if s.LatestBlockHeader.StateRoot == (types.Root{}) {
		s.LatestBlockHeader.StateRoot = stateRoot
	}
	if s.BlockRoots[index], err = c.SSZ().HashTreeRoot(&s.LatestBlockHeader); err != nil {
		return err
	}
	setBit(s.ExecutionPayloadAvailability, (uint64(s.Slot)+1)%c.SlotsPerHistoricalRoot, false)
	return nil
}

const (
	builderWithdrawalPrefix = 0xb0
	payloadBuilderVersion   = 0
	// builderIndexSelfBuild is BUILDER_INDEX_SELF_BUILD: the proposer builds its own payload.
	builderIndexSelfBuild = types.BuilderIndex(math.MaxUint64)
)

var domainBeaconBuilder = [4]byte{0x0b, 0x00, 0x00, 0x00}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/beacon-chain.md#new-is_active_builder
func isActiveBuilder(s *izar.BeaconState, index types.BuilderIndex) bool {
	builder := &s.Builders[index]
	return builder.DepositEpoch < s.FinalizedCheckpoint.Epoch && builder.WithdrawableEpoch == types.FarFutureEpoch
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/beacon-chain.md#new-get_pending_balance_to_withdraw_for_builder
func getPendingBalanceToWithdrawForBuilder(s *izar.BeaconState, index types.BuilderIndex) (types.Gwei, error) {
	var balance types.Gwei
	add := func(w *izar.BuilderPendingWithdrawal) (err error) {
		if w.BuilderIndex == index {
			balance, err = checkedAdd(balance, w.Amount, "builder's pending withdrawals")
		}
		return err
	}
	for i := range s.BuilderPendingWithdrawals {
		if err := add(&s.BuilderPendingWithdrawals[i]); err != nil {
			return 0, err
		}
	}
	for i := range s.BuilderPendingPayments {
		if err := add(&s.BuilderPendingPayments[i].Withdrawal); err != nil {
			return 0, err
		}
	}
	return balance, nil
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/beacon-chain.md#new-can_builder_cover_bid
func CanBuilderCoverBid(c *types.Config, s *izar.BeaconState, index types.BuilderIndex, amount types.Gwei) (bool, error) {
	pending, err := getPendingBalanceToWithdrawForBuilder(s, index)
	if err != nil {
		return false, err
	}
	minBalance, err := checkedAdd(c.MinDepositAmount, pending, "builder's minimum balance")
	if err != nil {
		return false, err
	}
	balance := s.Builders[index].Balance
	return balance >= minBalance && balance-minBalance >= amount, nil
}

// BuilderBidLimit returns the number of bids that a builder may submit for each slot and parent.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/p2p-interface.md#new-get_builder_bid_limit
func BuilderBidLimit(s *izar.BeaconState, index types.BuilderIndex) (uint64, error) {
	pending, err := getPendingBalanceToWithdrawForBuilder(s, index)
	if err != nil {
		return 0, err
	}
	const ethToGwei = 1_000_000_000
	balance := s.Builders[index].Balance
	return uint64(balance-min(balance, pending)) / ethToGwei, nil
}

var domainProposerPreferences = [4]byte{0x0d, 0x00, 0x00, 0x00}

// VerifyProposerPreferencesSignature verifies the signature of preferences for a slot of epoch. The
// proposer signs them ahead, so the fork is that epoch's, not the state's.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/p2p-interface.md#modified-proposer_preferences
func VerifyProposerPreferencesSignature(c *types.Config, s *izar.BeaconState, signed *izar.SignedProposerPreferences,
	verify SignatureVerifier) error {
	root, err := c.SSZ().HashTreeRoot(&signed.Message)
	if err != nil {
		return err
	}
	version := c.ComputeForkVersion(ComputeEpochAtSlot(c, signed.Message.ProposalSlot))
	domain := computeDomain(domainProposerPreferences, version, s.GenesisValidatorsRoot)
	return verify(s.Validators[signed.Message.ValidatorIndex].Pubkey, computeSigningRoot(root, domain), signed.Signature)
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/beacon-chain.md#new-get_index_for_new_builder
func getIndexForNewBuilder(c *types.Config, s *izar.BeaconState) int {
	epoch := getCurrentEpoch(c, s)
	for i := range s.Builders {
		if s.Builders[i].WithdrawableEpoch <= epoch && s.Builders[i].Balance == 0 {
			return i
		}
	}
	return len(s.Builders)
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/beacon-chain.md#new-initiate_builder_exit
func initiateBuilderExit(c *types.Config, s *izar.BeaconState, builder *izar.Builder) {
	builder.WithdrawableEpoch = getCurrentEpoch(c, s) + types.Epoch(c.MinBuilderWithdrawabilityDelay)
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/beacon-chain.md#new-settle_builder_payment
func settleBuilderPayment(s *izar.BeaconState, index uint64) {
	payment := &s.BuilderPendingPayments[index]
	if payment.Withdrawal.Amount > 0 {
		s.BuilderPendingWithdrawals = append(s.BuilderPendingWithdrawals, payment.Withdrawal)
	}
	*payment = izar.BuilderPendingPayment{}
}
