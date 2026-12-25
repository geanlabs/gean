package p2p

import (
	"crypto/sha256"
	"encoding/binary"

	"github.com/geanlabs/gean/internal/p2p/validate"
	"github.com/geanlabs/gean/internal/transition"
	"github.com/geanlabs/gean/internal/types"
)

// Constants of the spec that no preset changes.
const (
	epochsPerSubnetSubscription = 256
	subnetsPerNode              = 2
	subnetsPerNodeIzar          = 1
)

// AttestationSubnets returns the attestation subnets that a node is in at an epoch, whatever its validators do.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/p2p-interface.md#attestation-subnet-subscription
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/p2p-interface.md#modified-compute_subscribed_subnets
func AttestationSubnets(c *types.Config, nodeID [32]byte, epoch types.Epoch) []uint64 {
	count, each := uint64(validate.AttestationSubnetCount), uint64(subnetsPerNode)
	if c.ForkAt(epoch) == types.Izar {
		count, each = c.AttestationSubnetCountIzar, subnetsPerNodeIzar
	}
	// The spec shuffles the node ID's first bits, as many as number the subnets.
	bits := 0
	for 1<<bits < count {
		bits++
	}
	// The epochs of a subscription are a power of 2, so the ID's last bytes have the remainder.
	offset := binary.BigEndian.Uint64(nodeID[24:]) % epochsPerSubnetSubscription
	period := (uint64(epoch) + offset) / epochsPerSubnetSubscription
	seed := sha256.Sum256(binary.LittleEndian.AppendUint64(nil, period))
	prefix := binary.BigEndian.Uint64(nodeID[:8]) >> (64 - bits)
	first := transition.NewShuffler(c, 1<<bits, seed).ShuffledIndex(prefix)
	subnets := make([]uint64, each)
	for i := range subnets {
		subnets[i] = (first + uint64(i)) % count
	}
	return subnets
}

// Attnets returns subnets as the bits that metadata has.
func Attnets(subnets []uint64) (bits [8]byte) {
	for _, subnet := range subnets {
		bits[subnet/8] |= 1 << (subnet % 8)
	}
	return bits
}
