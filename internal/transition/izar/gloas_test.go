package izar

import (
	"crypto/sha256"
	"encoding/binary"
	"slices"
	"testing"

	"github.com/geanlabs/gean/internal/transition"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

// A validator at MAX_EFFECTIVE_BALANCE_IZAR is accepted even on the largest random value, where
// its weight equals the threshold. No reference case draws that value.
func TestComputeBalanceWeightedSelectionAcceptsEqualWeight(t *testing.T) {
	const maxBalance = 8192_000_000_000
	c := &types.Config{}
	s := &izar.BeaconState{Validators: []izar.Validator{
		{EffectiveBalance: maxBalance}, {EffectiveBalance: maxBalance},
	}}
	// Find a seed whose first draw is the largest random value, 0xffff.
	var seed [32]byte
	for n := uint64(0); ; n++ {
		binary.LittleEndian.PutUint64(seed[:], n)
		input := append(seed[:], make([]byte, 8)...)
		if h := sha256.Sum256(input); h[0] == 0xff && h[1] == 0xff {
			break
		}
	}
	got, err := transition.ComputeBalanceWeightedSelection(c, effectiveBalances(s), maxBalance, []types.ValidatorIndex{0, 1}, seed, 1, false)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []types.ValidatorIndex{0}) {
		t.Errorf("selected %v, want [0]", got)
	}
}

// Withdrawals are numbered on from the state's next_withdrawal_index. Every reference case starts
// it at zero.
func TestProcessWithdrawalsNumbersFromNextWithdrawalIndex(t *testing.T) {
	c := &types.Config{
		SlotsPerEpoch:                         8,
		MaxWithdrawalsPerPayload:              4,
		MaxValidatorsPerWithdrawalsSweep:      16,
		MaxPendingPartialsPerWithdrawalsSweep: 2,
		MaxBuildersPerWithdrawalsSweep:        16,
	}
	s := &izar.BeaconState{
		NextWithdrawalIndex:       5,
		Validators:                []izar.Validator{{WithdrawableEpoch: types.FarFutureEpoch}},
		Balances:                  []types.Gwei{32_000_000_000},
		Builders:                  []izar.Builder{{Balance: 1_000_000_000, WithdrawableEpoch: types.FarFutureEpoch}},
		BuilderPendingWithdrawals: []izar.BuilderPendingWithdrawal{{Amount: 1_000_000_000}},
	}
	if err := ProcessWithdrawals(c, s); err != nil {
		t.Fatal(err)
	}
	if len(s.PayloadExpectedWithdrawals) != 1 || s.PayloadExpectedWithdrawals[0].Index != 5 {
		t.Fatalf("withdrawals %+v, want one with index 5", s.PayloadExpectedWithdrawals)
	}
	if s.NextWithdrawalIndex != 6 {
		t.Errorf("next withdrawal index %d, want 6", s.NextWithdrawalIndex)
	}
}
