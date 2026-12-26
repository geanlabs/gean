package p2p

import (
	"bytes"
	"encoding/hex"

	"github.com/ethereum/go-ethereum/p2p/enode"
	"github.com/ethereum/go-ethereum/p2p/enr"

	"github.com/geanlabs/gean/internal/core/p2p/host"
)

// eth2 is the entry that tells a node's network: the fork digest, and that no other fork is planned.
var eth2 = func() []byte {
	digest, _ := hex.DecodeString(forkDigest)
	return append(append(digest, make([]byte, 4)...), bytes.Repeat([]byte{0xff}, 8)...)
}()

// SetRecord puts what discovery tells other nodes of this one in its record.
func SetRecord(h *host.Host, committees uint64, subnets []uint64, aggregator bool) {
	attnets := make([]byte, (committees+7)/8)
	for _, subnet := range subnets {
		attnets[subnet/8] |= 1 << (subnet % 8)
	}
	h.SetENREntry(enr.WithEntry("eth2", eth2))
	h.SetENREntry(enr.WithEntry("attnets", attnets))
	if aggregator {
		h.SetENREntry(enr.WithEntry("is_aggregator", []byte{1}))
	}
}

// Admits reports whether a node's record says that it is on a lean network, so that it is worth dialing.
func Admits(node *enode.Node) bool {
	var entry []byte
	err := node.Load(enr.WithEntry("eth2", &entry))
	return err == nil && len(entry) == len(eth2) && bytes.Equal(entry[:4], eth2[:4])
}
