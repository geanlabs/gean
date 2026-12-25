package transition

import (
	"slices"
	"testing"

	"github.com/geanlabs/gean/internal/types"
)

func TestShuffleMatchesShuffledIndex(t *testing.T) {
	c := &types.Config{ShuffleRoundCount: 90}
	for _, count := range []uint64{0, 1, 2, 3, 255, 256, 257, 1000} {
		for seed := range byte(8) {
			s := NewShuffler(c, count, [32]byte{seed})
			var got, want []types.ValidatorIndex
			for i := range count {
				got = append(got, types.ValidatorIndex(i+7))
				want = append(want, types.ValidatorIndex(s.ShuffledIndex(i)+7))
			}
			if s.Shuffle(got); !slices.Equal(got, want) {
				t.Errorf("%d validators, seed %d: %v, want %v", count, seed, got, want)
			}
		}
	}
}
