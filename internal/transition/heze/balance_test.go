package heze

import (
	"maps"
	"math"
	"slices"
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

func TestActiveOfMany(t *testing.T) {
	s := &heze.BeaconState{Validators: make([]heze.Validator, 100_000)}
	var want []types.ValidatorIndex
	for i := range s.Validators {
		s.Validators[i].ExitEpoch = 5
		if i%3 == 0 {
			s.Validators[i].ExitEpoch = 4
			continue
		}
		want = append(want, types.ValidatorIndex(i))
	}
	if got := getActiveValidatorIndices(s, 4); !slices.Equal(got, want) {
		t.Errorf("%d active validators, want %d in order", len(got), len(want))
	}
}

// Where a validator was found holds for no state that has another there.
func TestPlacesOfOtherBranch(t *testing.T) {
	cache := new(CommitteeCache)
	at := func(keys ...byte) map[byte]int {
		s := new(heze.BeaconState)
		for _, key := range keys {
			s.Validators = append(s.Validators, heze.Validator{Pubkey: types.BLSPubkey{key}})
		}
		p := &BlockProcessor{state: s, cache: cache, validators: map[types.BLSPubkey]int{}}
		found := map[byte]int{}
		for _, key := range []byte{1, 2, 3} {
			if i, ok := p.findValidator(types.BLSPubkey{key}); ok {
				found[key] = int(i) //nolint:gosec // It is small.
			}
		}
		return found
	}
	for range 2 {
		for _, tc := range []struct {
			keys []byte
			want map[byte]int
		}{
			{[]byte{1, 2, 3}, map[byte]int{1: 0, 2: 1, 3: 2}},
			{[]byte{3, 1}, map[byte]int{3: 0, 1: 1}},
			{nil, map[byte]int{}},
		} {
			if got := at(tc.keys...); !maps.Equal(got, tc.want) {
				t.Errorf("validators %v found at %v, want %v", tc.keys, got, tc.want)
			}
		}
	}
}
