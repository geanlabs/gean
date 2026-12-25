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

// A slashed validator that has exited stays eligible while previous_epoch + 1 is before its
// withdrawable epoch. No reference test puts one on that boundary.
func TestGetEligibleValidatorIndicesSlashedBoundary(t *testing.T) {
	c := &types.Config{SlotsPerEpoch: 8}
	s := &izar.BeaconState{
		Slot:          3 * 8, // the previous epoch is 2
		AttestingSets: []izar.AttestingSet{{}, {}, {Epoch: 2}},
		Validators: []izar.Validator{
			{Slashed: true, ExitEpoch: 1, WithdrawableEpoch: 3},
			{Slashed: true, ExitEpoch: 1, WithdrawableEpoch: 4},
		},
	}
	got, err := getEligibleValidatorIndices(c, s)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []types.ValidatorIndex{1}) {
		t.Errorf("eligible %v, want [1]", got)
	}
}

// get_seed reads the mix MIN_SEED_LOOKAHEAD + 1 epochs back. The reference tests hold the same mix in
// every entry, so they cannot tell which entry it reads.
func TestGetSeedMixEpoch(t *testing.T) {
	c := &types.Config{EpochsPerHistoricalVector: 8, MinSeedLookahead: 1}
	s := &izar.BeaconState{RandaoMixes: make([][32]byte, 8)}
	for i := range s.RandaoMixes {
		s.RandaoMixes[i][0] = byte(i)
	}
	var input [4 + 8 + 32]byte
	binary.LittleEndian.PutUint64(input[4:12], 1)
	input[12] = 7 // epoch 1 reads the mix of epoch -1, entry 7
	if got, want := transition.GetSeed(c, s.RandaoMixes, 1, domainBeaconProposer), sha256.Sum256(input[:]); got != want {
		t.Errorf("seed %x, want %x", got, want)
	}
}

// The spec's sums are of uint64s, so one that does not fit makes the block invalid.
func TestBalanceSumOverflows(t *testing.T) {
	c := &types.Config{SlotsPerEpoch: 8, EffectiveBalanceIncrement: 1}
	s := &izar.BeaconState{Validators: []izar.Validator{
		{EffectiveBalance: 1 << 63, ExitEpoch: types.FarFutureEpoch}, {EffectiveBalance: 1 << 63, ExitEpoch: types.FarFutureEpoch},
	}}
	if total, err := getTotalBalance(c, s, []types.ValidatorIndex{0, 1}); err == nil {
		t.Errorf("total balance %d", total)
	}
	if perIncrement, err := getBaseRewardPerIncrement(c, s); err == nil {
		t.Errorf("base reward per increment %d", perIncrement)
	}
}
