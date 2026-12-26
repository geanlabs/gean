// Package p2p is the beacon chain's network: the gossip topics, and the protocols by which nodes ask
// each other for blocks, payload envelopes and data columns.
package p2p

import (
	"github.com/geanlabs/gean/internal/core/p2p/exchange"
	"github.com/geanlabs/gean/internal/da"
	"github.com/geanlabs/gean/internal/types"
)

// Status is where a node is on the chain.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/fulu/p2p-interface.md#status-v2
type Status struct {
	ForkDigest            types.ForkDigest
	FinalizedRoot         types.Root
	FinalizedEpoch        types.Epoch
	HeadRoot              types.Root
	HeadSlot              types.Slot
	EarliestAvailableSlot types.Slot
}

// MetaData is what a node subscribes to and keeps. Its sequence number rises when the rest changes.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/p2p-interface.md#metadata
type MetaData struct {
	SeqNumber         uint64
	Attnets           [8]byte `ssz-type:"bitvector" ssz-bitsize:"64"`
	CustodyGroupCount uint64
}

// metaDataV3 is MetaData as it was before Izar.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/fulu/p2p-interface.md#metadata
type metaDataV3 struct {
	SeqNumber         uint64
	Attnets           [8]byte `ssz-type:"bitvector" ssz-bitsize:"64"`
	Syncnets          [1]byte `ssz-type:"bitvector" ssz-bitsize:"4"`
	CustodyGroupCount uint64
}

// GoodbyeReason is why a node disconnects.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/p2p-interface.md#goodbye-v1
type GoodbyeReason uint64

const (
	GoodbyeShutdown          GoodbyeReason = 1
	GoodbyeIrrelevantNetwork GoodbyeReason = 2
	GoodbyeFault             GoodbyeReason = 3
	// GoodbyeTooManyPeers is not in the spec, which leaves codes from 128 on to clients, but they share it.
	GoodbyeTooManyPeers GoodbyeReason = 129
)

type (
	blocksByRangeRequest struct {
		StartSlot types.Slot
		Count     uint64
		Step      uint64
	}
	blocksByHeadRequest struct {
		BeaconRoot types.Root
		Count      uint64
	}
	envelopesByRangeRequest struct {
		StartSlot types.Slot
		Count     uint64
	}
	columnsByRangeRequest struct {
		StartSlot types.Slot
		Count     uint64
		Columns   []types.ColumnIndex `ssz-max:"128"`
	}
)

// protocol is a request protocol. requestSize is the most bytes its request takes; context is whether
// its response chunks carry the fork digest of what they hold.
type protocol struct {
	name        string
	requestSize func(*types.Config) int64
	context     bool
}

func (p *protocol) id() string { return "/eth2/beacon_chain/req/" + p.name + "/ssz_snappy" }

func (p *protocol) wire(c *types.Config) *exchange.Protocol {
	wire := &exchange.Protocol{ID: p.id(), Name: p.name, RequestSize: p.requestSize(c)}
	if p.context {
		wire.ContextSize = len(types.ForkDigest{})
	}
	return wire
}

func fixedSize(n int64) func(*types.Config) int64 {
	return func(*types.Config) int64 { return n }
}

var (
	statusProtocol   = protocol{"status/2", fixedSize(92), false}
	goodbyeProtocol  = protocol{"goodbye/1", fixedSize(8), false}
	pingProtocol     = protocol{"ping/1", fixedSize(8), false}
	metaDataProtocol = protocol{"metadata/4", fixedSize(0), false}
	// Some clients know no newer version, and leave a node that does not answer this one.
	metaDataV3Protocol = protocol{"metadata/3", fixedSize(0), false}
	blocksByRange      = protocol{"beacon_blocks_by_range/2", fixedSize(24), true}
	blocksByHead       = protocol{"beacon_blocks_by_head/1", fixedSize(40), true}
	blocksByRoot       = protocol{"beacon_blocks_by_root/2", func(c *types.Config) int64 { return 32 * int64(c.MaxRequestBlocksDeneb) }, true}
	envelopesByRange   = protocol{"execution_payload_envelopes_by_range/1", fixedSize(16), true}
	envelopesByRoot    = protocol{"execution_payload_envelopes_by_root/1", func(c *types.Config) int64 { return 32 * int64(c.MaxRequestPayloads) }, true}
	columnsByRange     = protocol{"data_column_sidecars_by_range/1", fixedSize(20 + 8*da.NumberOfColumns), true}
	// An identifier is an offset, a root, and the offset and items of its columns.
	columnsByRoot = protocol{"data_column_sidecars_by_root/1", func(c *types.Config) int64 {
		return int64(c.MaxRequestBlocksDeneb) * (4 + 32 + 4 + 8*da.NumberOfColumns)
	}, true}
)
