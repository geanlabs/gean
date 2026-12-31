package fulu

import (
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
)

// The generalized indices that the branches of light client data are of.
//
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/electra/light-client/sync-protocol.md#new-constants
const (
	FinalizedRootGindex        = 169
	CurrentSyncCommitteeGindex = 86
	NextSyncCommitteeGindex    = 87
	ExecutionPayloadGindex     = 25
	// ExecutionBlockHashGindex is where a block's body has the hash of its payload: execution_payload.block_hash.
	ExecutionBlockHashGindex = 812
)

// LightClientHeader is a block's header, with that of its payload and the branch to it from the body.
type LightClientHeader struct {
	Beacon          izar.BeaconBlockHeader
	Execution       ExecutionPayloadHeader
	ExecutionBranch [4]types.Root
}

// LightClientBootstrap is what a light client starts from at a block that it trusts.
type LightClientBootstrap struct {
	Header                     LightClientHeader
	CurrentSyncCommittee       heze.SyncCommittee
	CurrentSyncCommitteeBranch [6]types.Root
}

// LightClientUpdate takes a light client to another header, and to the next sync committee.
type LightClientUpdate struct {
	AttestedHeader          LightClientHeader
	NextSyncCommittee       heze.SyncCommittee
	NextSyncCommitteeBranch [6]types.Root
	FinalizedHeader         LightClientHeader
	FinalityBranch          [7]types.Root
	SyncAggregate           heze.SyncAggregate
	SignatureSlot           types.Slot
}

// LightClientFinalityUpdate has the last finalized header that the sync committee signed for.
type LightClientFinalityUpdate struct {
	AttestedHeader  LightClientHeader
	FinalizedHeader LightClientHeader
	FinalityBranch  [7]types.Root
	SyncAggregate   heze.SyncAggregate
	SignatureSlot   types.Slot
}

// LightClientOptimisticUpdate has the last header that the sync committee signed.
type LightClientOptimisticUpdate struct {
	AttestedHeader LightClientHeader
	SyncAggregate  heze.SyncAggregate
	SignatureSlot  types.Slot
}
