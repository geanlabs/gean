package pq

import (
	dynssz "github.com/pk910/dynamic-ssz"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/pq"
)

// historicalRoots is the SSZ type of block_roots and state_roots, to hash one on its own.
type historicalRoots = dynssz.TypeWrapper[struct {
	Data []types.Root `ssz-size:"8192" dynssz-size:"SLOTS_PER_HISTORICAL_ROOT"`
}, []types.Root]

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/capella/beacon-chain.md#historical-summaries-updates
func ProcessHistoricalSummariesUpdate(c *types.Config, s *pq.BeaconState) error {
	nextEpoch := uint64(getCurrentEpoch(c, s)) + 1
	if nextEpoch%(c.SlotsPerHistoricalRoot/c.SlotsPerEpoch) != 0 {
		return nil
	}
	blockRoot, err := c.SSZ().HashTreeRoot(&historicalRoots{Data: s.BlockRoots})
	if err != nil {
		return err
	}
	stateRoot, err := c.SSZ().HashTreeRoot(&historicalRoots{Data: s.StateRoots})
	if err != nil {
		return err
	}
	s.HistoricalSummaries = append(s.HistoricalSummaries,
		pq.HistoricalSummary{BlockSummaryRoot: blockRoot, StateSummaryRoot: stateRoot})
	return nil
}

const eth1AddressWithdrawalPrefix = 0x01

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/capella/beacon-chain.md#has_eth1_withdrawal_credential
func hasEth1WithdrawalCredential(v *pq.Validator) bool {
	return v.WithdrawalCredentials[0] == eth1AddressWithdrawalPrefix
}

// withdrawalAddress is the spec's ExecutionAddress(validator.withdrawal_credentials[12:]).
func withdrawalAddress(v *pq.Validator) types.ExecutionAddress {
	return types.ExecutionAddress(v.WithdrawalCredentials[12:])
}

// Each withdrawal here for the validator was sized from what this returned when it was added, so
// the subtraction cannot underflow.
//
// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/capella/beacon-chain.md#new-get_balance_after_withdrawals
func getBalanceAfterWithdrawals(s *pq.BeaconState, index types.ValidatorIndex, withdrawals []pq.Withdrawal) types.Gwei {
	balance := s.Balances[index]
	for _, w := range withdrawals {
		if w.ValidatorIndex == index {
			balance -= w.Amount
		}
	}
	return balance
}

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/capella/beacon-chain.md#new-update_next_withdrawal_index
func updateNextWithdrawalIndex(s *pq.BeaconState, withdrawals []pq.Withdrawal) {
	if len(withdrawals) != 0 {
		s.NextWithdrawalIndex = withdrawals[len(withdrawals)-1].Index + 1
	}
}

// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/capella/beacon-chain.md#new-update_next_withdrawal_validator_index
func updateNextWithdrawalValidatorIndex(c *types.Config, s *pq.BeaconState, withdrawals []pq.Withdrawal) error {
	count := types.ValidatorIndex(len(s.Validators))
	if uint64(len(withdrawals)) == c.MaxWithdrawalsPerPayload {
		s.NextWithdrawalValidatorIndex = (withdrawals[len(withdrawals)-1].ValidatorIndex + 1) % count
		return nil
	}
	next, err := checkedAdd(s.NextWithdrawalValidatorIndex,
		types.ValidatorIndex(c.MaxValidatorsPerWithdrawalsSweep), "next withdrawal validator index")
	if err != nil {
		return err
	}
	s.NextWithdrawalValidatorIndex = next % count
	return nil
}
