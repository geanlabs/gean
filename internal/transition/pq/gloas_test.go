package pq

import (
	"crypto/sha256"
	"encoding/binary"
	"slices"
	"testing"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/pq"
)

// A validator at MAX_EFFECTIVE_BALANCE_ELECTRA is accepted even on the largest random value, where
// its weight equals the threshold. No reference case draws that value.
func TestComputeBalanceWeightedSelectionAcceptsEqualWeight(t *testing.T) {
	const maxBalance = 2048_000_000_000
	c := &types.Config{MaxEffectiveBalanceElectra: maxBalance}
	s := &pq.BeaconState{Validators: []pq.Validator{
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
	got, err := computeBalanceWeightedSelection(c, s, []types.ValidatorIndex{0, 1}, seed, 1, false)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []types.ValidatorIndex{0}) {
		t.Errorf("selected %v, want [0]", got)
	}
}
