package heze

import (
	"math"
	"strings"
	"testing"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/heze"
)

// The balances of a large network are added up in parts.
func TestTotalBalanceOfMany(t *testing.T) {
	const count = 100_000
	c := &types.Config{EffectiveBalanceIncrement: 7}
	s := &heze.BeaconState{Validators: make([]heze.Validator, count)}
	for i := range s.Validators {
		s.Validators[i].EffectiveBalance = types.Gwei(i)
	}
	odd := func(i int) bool { return i%2 == 1 }
	if got, err := getTotalBalance(c, s, odd); err != nil || got != count*count/4 {
		t.Errorf("total %d, want %d: %v", got, count*count/4, err)
	}
	if got, err := getTotalBalance(c, s, func(int) bool { return false }); err != nil || got != 7 {
		t.Errorf("total of none %d, want an increment: %v", got, err)
	}
	// Each half fits.
	s.Validators[1].EffectiveBalance, s.Validators[count-1].EffectiveBalance = math.MaxUint64/2, math.MaxUint64/2+2
	if _, err := getTotalBalance(c, s, odd); err == nil || !strings.Contains(err.Error(), "overflows") {
		t.Errorf("a total that is too high: %v", err)
	}
}
