// Package vrf verifies the VRF proofs that Izar's RANDAO reveals are.
package vrf

import (
	"errors"
	"fmt"

	leanpq "leanvm.org/go"
)

// ErrInvalidProof reports a proof that does not open its slot under the root.
var ErrInvalidProof = errors.New("invalid VRF proof")

// Verify returns nil only if proof, a secret followed by its leaf's Merkle branch, reveals the
// secret that the tree under root commits to for slot.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#new-is_valid_vrf_proof
func Verify(root [40]byte, slot uint64, proof *[33][40]byte) error {
	var encoded leanpq.VrfProof
	for i := range proof {
		copy(encoded[i*len(proof[i]):], proof[i][:])
	}
	if err := leanpq.VrfVerify(root, slot, encoded); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidProof, err)
	}
	return nil
}
