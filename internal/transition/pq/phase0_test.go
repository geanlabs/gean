package pq

import (
	"slices"
	"testing"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/pq"
)

// A slashed validator that has exited stays eligible while previous_epoch + 1 is before its
// withdrawable epoch. No reference test puts one on that boundary.
func TestGetEligibleValidatorIndicesSlashedBoundary(t *testing.T) {
	c := &types.Config{SlotsPerEpoch: 8}
	s := &pq.BeaconState{
		Slot: 3 * 8, // the previous epoch is 2
		Validators: []pq.Validator{
			{Slashed: true, ExitEpoch: 1, WithdrawableEpoch: 3},
			{Slashed: true, ExitEpoch: 1, WithdrawableEpoch: 4},
		},
	}
	if got := getEligibleValidatorIndices(c, s); !slices.Equal(got, []types.ValidatorIndex{1}) {
		t.Errorf("eligible %v, want [1]", got)
	}
}
