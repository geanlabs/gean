package izar

import (
	"slices"
	"testing"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

func TestWithinWeakSubjectivityPeriod(t *testing.T) {
	const eth = types.Gwei(1_000_000_000)
	// 64 validators of 32 ETH in the core, and churn limits of 60, 30 and 20 ETH per epoch.
	c := &types.Config{
		EffectiveBalanceIncrement:    eth,
		MinPerEpochChurnLimitElectra: 60 * eth, ChurnLimitQuotientGloas: 1 << 40,
		MaxPerEpochActivationChurnLimitGloas: 30 * eth, ConsolidationChurnLimitQuotient: 100,
		MinValidatorWithdrawabilityDelay: 256,
	}
	c.SlotsPerEpoch = 32
	s := &izar.BeaconState{
		Validators:    slices.Repeat([]izar.Validator{{EffectiveBalance: 32 * eth}}, 64),
		AttestingSets: make([]izar.AttestingSet, 3),
	}
	for i := range s.Validators {
		s.AttestingSets[0].Core = append(s.AttestingSets[0].Core, types.ValidatorIndex(i)) //nolint:gosec // It is small.
	}
	// 10% of 2048 over twice 2*60/3 + 30/3 + 20 + 60/3 = 90, rounded down, is 1.
	const period = 256 + 1
	for epoch, want := range map[types.Epoch]bool{0: true, period: true, period + 1: false} {
		if within, err := WithinWeakSubjectivityPeriod(c, s, epoch); err != nil || within != want {
			t.Errorf("epoch %d: %v, %v, want %v", epoch, within, err, want)
		}
	}
}
