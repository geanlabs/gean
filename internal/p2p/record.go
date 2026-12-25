package p2p

import (
	"github.com/ethereum/go-ethereum/p2p/enode"
	"github.com/ethereum/go-ethereum/p2p/enr"

	transition "github.com/geanlabs/gean/internal/transition/heze"
	"github.com/geanlabs/gean/internal/types"
)

// enrForkID is the eth2 entry of a node's discovery record.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/fulu/p2p-interface.md#eth2-field
type enrForkID struct {
	ForkDigest      types.ForkDigest
	NextForkVersion types.Version
	NextForkEpoch   types.Epoch
}

// UpdateRecord puts what discovery tells other nodes of this one in its record, as of epoch.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/p2p-interface.md#enr-structure
func (s *Service) UpdateRecord(epoch types.Epoch) error {
	s.epoch.Store(uint64(epoch))
	forkID := enrForkID{
		ForkDigest:      s.config.ComputeForkDigest(s.genesisRoot, epoch),
		NextForkVersion: s.config.ComputeForkVersion(epoch),
		NextForkEpoch:   s.config.NextForkEpoch(epoch),
	}
	var nextDigest types.ForkDigest
	if forkID.NextForkEpoch != types.FarFutureEpoch {
		forkID.NextForkVersion = s.config.ComputeForkVersion(forkID.NextForkEpoch)
		nextDigest = s.config.ComputeForkDigest(s.genesisRoot, forkID.NextForkEpoch)
	}
	eth2, err := s.config.SSZ().MarshalSSZ(&forkID)
	if err != nil {
		return err
	}
	metaData := s.node.MetaData()
	s.host.SetENREntry(enr.WithEntry("eth2", eth2))
	s.host.SetENREntry(enr.WithEntry("nfd", nextDigest[:]))
	s.host.SetENREntry(enr.WithEntry("attnets", metaData.Attnets[:]))
	syncnets := Syncnets(s.config, epoch)
	s.host.SetENREntry(enr.WithEntry("syncnets", syncnets[:]))
	// RLP has the number in the spec's form: big endian, without leading zeros.
	s.host.SetENREntry(enr.WithEntry("cgc", metaData.CustodyGroupCount))
	return nil
}

// Admits reports whether a node's record says that it is on this chain now, so that it is worth dialing.
func (s *Service) Admits(node *enode.Node) bool {
	var eth2 []byte
	if err := node.Load(enr.WithEntry("eth2", &eth2)); err != nil {
		return false
	}
	var forkID enrForkID
	if err := s.config.SSZ().UnmarshalSSZ(&forkID, eth2); err != nil {
		return false
	}
	return forkID.ForkDigest == s.node.Status().ForkDigest
}

// Syncnets returns the sync committee subnets that a node is in at epoch as bits: all of them, until Izar has none.
func Syncnets(c *types.Config, epoch types.Epoch) [1]byte {
	if c.ForkAt(epoch) == types.Izar {
		return [1]byte{}
	}
	return [1]byte{1<<transition.SyncCommitteeSubnetCount - 1}
}
