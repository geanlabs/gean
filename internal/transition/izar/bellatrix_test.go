package izar

import (
	"testing"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

// The spec's uint64 product raises when it overflows, so the transition fails rather than charge
// what is left after wrapping.
func TestGetInactivityPenaltyDeltasOverflow(t *testing.T) {
	c := &types.Config{SlotsPerEpoch: 8, InactivityScoreBias: 4, InactivityPenaltyQuotientBellatrix: 1 << 24}
	const balance = 8_192_000_000_000
	for _, tc := range []struct {
		name     string
		score    uint64
		overflow bool
	}{
		{"largest score that fits", 1 << 64 / balance, false},
		{"one more", 1<<64/balance + 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &izar.BeaconState{
				Slot:                       16,
				Validators:                 []izar.Validator{{EffectiveBalance: balance, ExitEpoch: types.FarFutureEpoch}},
				InactivityScores:           []uint64{tc.score},
				PreviousEpochParticipation: []types.ParticipationFlags{0},
				AttestingSets: []izar.AttestingSet{
					{}, {Epoch: 1, Core: []types.ValidatorIndex{0}}, {Epoch: 2},
				},
			}
			_, _, err := GetInactivityPenaltyDeltas(c, s)
			if (err != nil) != tc.overflow {
				t.Errorf("err = %v, want overflow %t", err, tc.overflow)
			}
		})
	}
}
