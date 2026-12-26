//go:build spectests

package heze

import (
	"sync"

	"github.com/geanlabs/gean/internal/core/crypto/bls"
	"github.com/geanlabs/gean/internal/types"
)

// ignored has the configs of the running cases that were generated without real signatures.
var ignored sync.Map

func init() {
	depositVerifier = func(c *types.Config) depositCheck {
		if _, ok := ignored.Load(c); ok {
			return func([]*bls.PublicKey, [32]byte, [96]byte) error { return nil }
		}
		return bls.Verify
	}
}

// IgnoreDepositSignatures makes any signature of a deposit do for a config, until CheckDepositSignatures.
func IgnoreDepositSignatures(c *types.Config) { ignored.Store(c, nil) }

// CheckDepositSignatures ends IgnoreDepositSignatures.
func CheckDepositSignatures(c *types.Config) { ignored.Delete(c) }
