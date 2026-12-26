package gloas

import (
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
)

// The generalized indices that the branches of light client data are of, which are the same in Heze.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/light-client/sync-protocol.md#new-constants
const (
	FinalizedRootGindex        = 735
	CurrentSyncCommitteeGindex = 2945
	NextSyncCommitteeGindex    = 2946
	ExecutionBlockHashGindex   = 2856
)

// LightClientHeader is a block's header, with the payload it builds on and the branch to that from the body.
type LightClientHeader struct {
	Beacon             izar.BeaconBlockHeader
	ExecutionBlockHash types.Hash32
	ExecutionBranch    [11]types.Root
}

// LightClientBootstrap is what a light client starts from at a block that it trusts.
type LightClientBootstrap struct {
	Header                     LightClientHeader
	CurrentSyncCommittee       heze.SyncCommittee
	CurrentSyncCommitteeBranch [11]types.Root
}

// LightClientUpdate takes a light client to another header, and to the next sync committee.
type LightClientUpdate struct {
	AttestedHeader          LightClientHeader
	NextSyncCommittee       heze.SyncCommittee
	NextSyncCommitteeBranch [11]types.Root
	FinalizedHeader         LightClientHeader
	FinalityBranch          [9]types.Root
	SyncAggregate           heze.SyncAggregate
	SignatureSlot           types.Slot
}

// LightClientFinalityUpdate has the last finalized header that the sync committee signed for.
type LightClientFinalityUpdate struct {
	AttestedHeader  LightClientHeader
	FinalizedHeader LightClientHeader
	FinalityBranch  [9]types.Root
	SyncAggregate   heze.SyncAggregate
	SignatureSlot   types.Slot
}

// LightClientOptimisticUpdate has the last header that the sync committee signed.
type LightClientOptimisticUpdate struct {
	AttestedHeader LightClientHeader
	SyncAggregate  heze.SyncAggregate
	SignatureSlot  types.Slot
}
