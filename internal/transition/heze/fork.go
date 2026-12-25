package heze

import (
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/gloas"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
)

// UpgradeToHeze returns the state that Heze starts from. It shares memory with pre, which must not be used after.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/heze/fork.md#upgrading-the-state
func UpgradeToHeze(c *types.Config, pre *gloas.BeaconState) *heze.BeaconState {
	post := pre.Heze()
	post.Fork = izar.Fork{
		PreviousVersion: pre.Fork.CurrentVersion, CurrentVersion: c.ForkVersion(types.Heze), Epoch: getCurrentEpoch(c, post),
	}
	return post
}
