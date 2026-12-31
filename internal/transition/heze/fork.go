package heze

import (
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/gloas"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
)

// UpgradeToHeze returns the state that Heze starts from. It shares memory with pre, which must not be used after.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/heze/fork.md#upgrading-the-state
func UpgradeToHeze(c *types.Config, pre *gloas.BeaconState) *heze.BeaconState {
	post := pre.Heze()
	post.Fork = izar.Fork{
		PreviousVersion: pre.Fork.CurrentVersion, CurrentVersion: c.ForkVersion(types.Heze), Epoch: getCurrentEpoch(c, post),
	}
	return post
}
