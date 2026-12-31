package izar

import (
	"math"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

// BuilderIndexSelfBuild is BUILDER_INDEX_SELF_BUILD: the proposer builds its own payload.
const BuilderIndexSelfBuild = types.BuilderIndex(math.MaxUint64)

// ApplyParentPayload does to a state at the slot of a proposal what a block does first if it builds on
// the parent's payload, which has the given requests. It returns the withdrawals that the new payload
// has to have.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/gloas/validator.md#executionpayload
func ApplyParentPayload(c *types.Config, s *izar.BeaconState, requests *izar.ExecutionRequests) ([]izar.Withdrawal, error) {
	if err := applyParentExecutionPayload(c, s, requests); err != nil {
		return nil, err
	}
	expected, err := getExpectedWithdrawals(c, s)
	return expected.withdrawals, err
}
