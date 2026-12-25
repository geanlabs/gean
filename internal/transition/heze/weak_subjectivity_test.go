package heze

import (
	"slices"
	"testing"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/heze"
)

// The periods are those that the spec lists for a stake in ETH.
func TestWithinWeakSubjectivityPeriod(t *testing.T) {
	c := testConfig(t)
	mainnet := *c
	mainnet.MinPerEpochChurnLimitElectra, mainnet.ChurnLimitQuotientGloas = 128*eth, 32768
	mainnet.MaxPerEpochActivationChurnLimitGloas, mainnet.ConsolidationChurnLimitQuotient = 256*eth, 65536
	for stake, period := range map[types.Gwei]types.Epoch{1 << 20: 620, 1 << 21: 911, 1 << 22: 1348, 1 << 24: 1484} {
		s := &heze.BeaconState{Validators: slices.Repeat([]heze.Validator{{EffectiveBalance: 2048 * eth, ExitEpoch: types.FarFutureEpoch}}, int(stake/2048))}
		for epoch, want := range map[types.Epoch]bool{0: true, period: true, period + 1: false} {
			if within, err := WithinWeakSubjectivityPeriod(&mainnet, s, epoch); err != nil || within != want {
				t.Errorf("%d ETH, epoch %d: %v, %v, want %v", stake, epoch, within, err, want)
			}
		}
	}
}
