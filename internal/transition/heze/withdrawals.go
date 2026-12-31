package heze

import (
	"fmt"

	"github.com/geanlabs/gean/internal/transition"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
)

// builderIndexFlag is BUILDER_INDEX_FLAG, set on a withdrawal's validator index when it pays a builder.
const builderIndexFlag = 1 << 40

// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/electra/beacon-chain.md#new-has_execution_withdrawal_credential
func hasExecutionWithdrawalCredential(v *heze.Validator) bool {
	return v.WithdrawalCredentials[0] == eth1WithdrawalPrefix || v.WithdrawalCredentials[0] == compoundingWithdrawalPrefix
}

// withdrawalAddress is where a validator with an execution withdrawal credential withdraws to.
func withdrawalAddress(v *heze.Validator) types.ExecutionAddress {
	return types.ExecutionAddress(v.WithdrawalCredentials[12:])
}

// withdrawalSweep collects the withdrawals of a payload.
type withdrawalSweep struct {
	config      *types.Config
	state       *heze.BeaconState
	epoch       types.Epoch
	withdrawals []izar.Withdrawal
	// payments, partials and builders are how many builder payments, partial withdrawals and builders were looked at.
	payments, partials int
	builders           uint64
}

func (w *withdrawalSweep) add(index types.ValidatorIndex, address types.ExecutionAddress, amount types.Gwei) {
	w.withdrawals = append(w.withdrawals, izar.Withdrawal{
		Index:          w.state.NextWithdrawalIndex + types.WithdrawalIndex(len(w.withdrawals)),
		ValidatorIndex: index, Address: address, Amount: amount,
	})
}

// full reports whether only the place that is kept for the validators' sweep is left.
func (w *withdrawalSweep) full() bool {
	return uint64(len(w.withdrawals)) >= w.config.MaxWithdrawalsPerPayload-1
}

// left returns what is left of a balance after the withdrawals so far.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/beacon-chain.md#new-get_builder_balance_after_withdrawals
func (w *withdrawalSweep) left(index types.ValidatorIndex, balance types.Gwei) types.Gwei {
	for i := range w.withdrawals {
		if w.withdrawals[i].ValidatorIndex == index {
			balance -= min(balance, w.withdrawals[i].Amount)
		}
	}
	return balance
}

// builderPayments adds the builders' pending withdrawals, and returns how many of them it took.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/beacon-chain.md#new-get_builder_withdrawals
func (w *withdrawalSweep) builderPayments() int {
	for i := range w.state.BuilderPendingWithdrawals {
		if w.full() {
			return i
		}
		pending := &w.state.BuilderPendingWithdrawals[i]
		w.add(types.ValidatorIndex(pending.BuilderIndex|builderIndexFlag), pending.FeeRecipient, pending.Amount)
	}
	return len(w.state.BuilderPendingWithdrawals)
}

// partialWithdrawals adds the pending partial withdrawals that are due, and returns how many of them it took.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/electra/beacon-chain.md#new-get_pending_partial_withdrawals
func (w *withdrawalSweep) partialWithdrawals() (int, error) {
	c, s := w.config, w.state
	limit := uint64(len(w.withdrawals)) + c.MaxPendingPartialsPerWithdrawalsSweep
	for i := range s.PendingPartialWithdrawals {
		pending := &s.PendingPartialWithdrawals[i]
		if pending.WithdrawableEpoch > w.epoch || w.full() || uint64(len(w.withdrawals)) >= limit {
			return i, nil
		}
		if uint64(pending.ValidatorIndex) >= uint64(len(s.Validators)) {
			return 0, fmt.Errorf("pending partial withdrawal of unknown validator %d", pending.ValidatorIndex)
		}
		v := &s.Validators[pending.ValidatorIndex]
		balance := w.left(pending.ValidatorIndex, s.Balances[pending.ValidatorIndex])
		if v.ExitEpoch == types.FarFutureEpoch && v.EffectiveBalance >= c.MinActivationBalance && balance > c.MinActivationBalance {
			w.add(pending.ValidatorIndex, withdrawalAddress(v), min(balance-c.MinActivationBalance, pending.Amount))
		}
	}
	return len(s.PendingPartialWithdrawals), nil
}

// sweepBuilders adds the balances of builders that have exited, and returns how many builders it looked at.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/beacon-chain.md#new-get_builders_sweep_withdrawals
func (w *withdrawalSweep) sweepBuilders() (uint64, error) {
	s, count := w.state, uint64(len(w.state.Builders))
	index := uint64(s.NextWithdrawalBuilderIndex)
	limit := min(count, w.config.MaxBuildersPerWithdrawalsSweep)
	for i := range limit {
		if w.full() {
			return i, nil
		}
		if index >= count {
			return 0, fmt.Errorf("next withdrawal builder %d is not one of %d", index, count)
		}
		builder, flagged := &s.Builders[index], types.ValidatorIndex(index|builderIndexFlag)
		if balance := w.left(flagged, builder.Balance); builder.WithdrawableEpoch <= w.epoch && balance > 0 {
			w.add(flagged, builder.ExecutionAddress, balance)
		}
		index = (index + 1) % count
	}
	return limit, nil
}

// sweepValidators adds the balances of validators that have exited, and what others have above their maximum.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/electra/beacon-chain.md#modified-get_validators_sweep_withdrawals
func (w *withdrawalSweep) sweepValidators() error {
	c, s, count := w.config, w.state, uint64(len(w.state.Validators))
	index := uint64(s.NextWithdrawalValidatorIndex)
	for range min(count, c.MaxValidatorsPerWithdrawalsSweep) {
		if uint64(len(w.withdrawals)) >= c.MaxWithdrawalsPerPayload {
			break
		}
		if index >= count {
			return fmt.Errorf("next withdrawal validator %d is not one of %d", index, count)
		}
		v, validator := &s.Validators[index], types.ValidatorIndex(index)
		if hasExecutionWithdrawalCredential(v) {
			balance, limit := w.left(validator, s.Balances[index]), getMaxEffectiveBalance(c, v)
			if v.WithdrawableEpoch <= w.epoch && balance > 0 {
				w.add(validator, withdrawalAddress(v), balance)
			} else if v.EffectiveBalance == limit && balance > limit {
				w.add(validator, withdrawalAddress(v), balance-limit)
			}
		}
		index = (index + 1) % count
	}
	return nil
}

// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/beacon-chain.md#modified-apply_withdrawals
func applyWithdrawals(s *heze.BeaconState, withdrawals []izar.Withdrawal) error {
	for i := range withdrawals {
		w := &withdrawals[i]
		if w.ValidatorIndex&builderIndexFlag == 0 {
			decreaseBalance(s, w.ValidatorIndex, w.Amount)
			continue
		}
		index := uint64(w.ValidatorIndex &^ builderIndexFlag)
		if index >= uint64(len(s.Builders)) {
			return fmt.Errorf("withdrawal for unknown builder %d", index)
		}
		s.Builders[index].Balance -= min(w.Amount, s.Builders[index].Balance)
	}
	return nil
}

// sweepWithdrawals returns the withdrawals that the next payload has to have.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/beacon-chain.md#modified-get_expected_withdrawals
func sweepWithdrawals(c *types.Config, s *heze.BeaconState) (*withdrawalSweep, error) {
	w := &withdrawalSweep{config: c, state: s, epoch: getCurrentEpoch(c, s)}
	w.payments = w.builderPayments()
	var err error
	if w.partials, err = w.partialWithdrawals(); err != nil {
		return nil, err
	}
	if w.builders, err = w.sweepBuilders(); err != nil {
		return nil, err
	}
	return w, w.sweepValidators()
}

// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/beacon-chain.md#modified-process_withdrawals
func ProcessWithdrawals(c *types.Config, s *heze.BeaconState) error {
	// The parent's payload was not revealed.
	if s.LatestBlockHash != s.LatestExecutionPayloadBid.BlockHash {
		return nil
	}
	return withdraw(c, s)
}

// Withdraw makes the withdrawals that the block's payload has to have, and returns them. In Fulu, whose states have no
// builders, that is all of process_withdrawals but the comparison with the payload.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/electra/beacon-chain.md#modified-process_withdrawals
func (p *BlockProcessor) Withdraw() ([]izar.Withdrawal, error) {
	err := withdraw(p.config, p.state)
	return p.state.PayloadExpectedWithdrawals, err
}

// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/beacon-chain.md#modified-process_withdrawals
func withdraw(c *types.Config, s *heze.BeaconState) error {
	w, err := sweepWithdrawals(c, s)
	if err != nil {
		return err
	}
	if err := applyWithdrawals(s, w.withdrawals); err != nil {
		return err
	}

	count := types.WithdrawalIndex(len(w.withdrawals))
	if s.NextWithdrawalIndex, err = transition.CheckedAdd(s.NextWithdrawalIndex, count, "withdrawal index"); err != nil {
		return err
	}
	s.PayloadExpectedWithdrawals = w.withdrawals
	s.BuilderPendingWithdrawals = s.BuilderPendingWithdrawals[w.payments:]
	s.PendingPartialWithdrawals = s.PendingPartialWithdrawals[w.partials:]
	if len(s.Builders) > 0 {
		s.NextWithdrawalBuilderIndex = (s.NextWithdrawalBuilderIndex + types.BuilderIndex(w.builders)) % types.BuilderIndex(len(s.Builders))
	}
	return updateNextWithdrawalValidatorIndex(c, s)
}

// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/capella/beacon-chain.md#new-update_next_withdrawal_validator_index
func updateNextWithdrawalValidatorIndex(c *types.Config, s *heze.BeaconState) error {
	withdrawals := s.PayloadExpectedWithdrawals
	next, step := s.NextWithdrawalValidatorIndex, types.ValidatorIndex(c.MaxValidatorsPerWithdrawalsSweep)
	// A full payload may have ended the sweep early, at its last withdrawal.
	if uint64(len(withdrawals)) == c.MaxWithdrawalsPerPayload {
		next, step = withdrawals[len(withdrawals)-1].ValidatorIndex, 1
	}
	next, err := transition.CheckedAdd(next, step, "next withdrawal validator index")
	if err != nil {
		return err
	}
	s.NextWithdrawalValidatorIndex = next % types.ValidatorIndex(len(s.Validators))
	return nil
}
