package pq

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"slices"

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

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/gloas/beacon-chain.md#new-compute_balance_weighted_selection
func computeBalanceWeightedSelection(c *types.Config, s *pq.BeaconState, indices []types.ValidatorIndex,
	seed [32]byte, size int, shuffleIndices bool) ([]types.ValidatorIndex, error) {
	const maxRandomValue = 1<<16 - 1
	total := uint64(len(indices))
	if total == 0 {
		return nil, errors.New("balance-weighted selection from no validators")
	}
	var input [32 + 8]byte
	copy(input[:32], seed[:])
	var randomBytes [32]byte
	var selected []types.ValidatorIndex
	for i := uint64(0); len(selected) < size; i++ {
		offset := i % 16 * 2
		if offset == 0 {
			binary.LittleEndian.PutUint64(input[32:], i/16)
			randomBytes = sha256.Sum256(input[:])
		}
		next := i % total
		if shuffleIndices {
			next = computeShuffledIndex(c, next, total, seed)
		}
		weight, err := checkedMul(s.Validators[indices[next]].EffectiveBalance, maxRandomValue,
			"weighted effective balance")
		if err != nil {
			return nil, err
		}
		randomValue := types.Gwei(binary.LittleEndian.Uint16(randomBytes[offset : offset+2]))
		if weight >= c.MaxEffectiveBalanceElectra*randomValue {
			selected = append(selected, indices[next])
		}
	}
	return selected, nil
}

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/gloas/beacon-chain.md#modified-compute_proposer_indices
func computeProposerIndices(c *types.Config, s *pq.BeaconState, epoch types.Epoch, seed [32]byte,
	indices []types.ValidatorIndex) ([]types.ValidatorIndex, error) {
	startSlot := uint64(computeStartSlotAtEpoch(c, epoch))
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

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/gloas/beacon-chain.md#modified-get_beacon_proposer_indices
func getBeaconProposerIndices(c *types.Config, s *pq.BeaconState, epoch types.Epoch) ([]types.ValidatorIndex, error) {
	indices := slices.DeleteFunc(getActiveValidatorIndices(s, epoch), func(index types.ValidatorIndex) bool {
		return s.Validators[index].Slashed
	})
	return computeProposerIndices(c, s, epoch, getSeed(c, s, epoch, domainBeaconProposer), indices)
}

const (
	builderPaymentThresholdNumerator   = 6
	builderPaymentThresholdDenominator = 10
)

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/gloas/beacon-chain.md#new-get_builder_payment_quorum_threshold
func getBuilderPaymentQuorumThreshold(c *types.Config, s *pq.BeaconState) types.Gwei {
	perSlotBalance := getTotalActiveBalance(c, s) / types.Gwei(c.SlotsPerEpoch)
	return perSlotBalance * builderPaymentThresholdNumerator / builderPaymentThresholdDenominator
}

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/gloas/beacon-chain.md#new-process_builder_pending_payments
func ProcessBuilderPendingPayments(c *types.Config, s *pq.BeaconState) {
	quorum := getBuilderPaymentQuorumThreshold(c, s)
	for _, payment := range s.BuilderPendingPayments[:c.SlotsPerEpoch] {
		if payment.Weight >= quorum {
			s.BuilderPendingWithdrawals = append(s.BuilderPendingWithdrawals, payment.Withdrawal)
		}
	}
	copy(s.BuilderPendingPayments, s.BuilderPendingPayments[c.SlotsPerEpoch:])
	clear(s.BuilderPendingPayments[c.SlotsPerEpoch:])
}
