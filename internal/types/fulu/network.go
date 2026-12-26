package fulu

import (
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
)

// BlobKZGCommitmentsGindex is where a block's body has blob_kzg_commitments.
const BlobKZGCommitmentsGindex = 27

// DataColumnSidecar has what proves that a column is of a block, as it can come before that.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/fulu/das-core.md#datacolumnsidecar
type DataColumnSidecar struct {
	Index                        types.ColumnIndex
	Column                       []izar.Cell           `ssz-max:"4096" dynssz-max:"MAX_BLOB_COMMITMENTS_PER_BLOCK"`
	KZGCommitments               []types.KZGCommitment `ssz-max:"4096" dynssz-max:"MAX_BLOB_COMMITMENTS_PER_BLOCK"`
	KZGProofs                    []types.KZGProof      `ssz-max:"4096" dynssz-max:"MAX_BLOB_COMMITMENTS_PER_BLOCK"`
	SignedBlockHeader            heze.SignedBeaconBlockHeader
	KZGCommitmentsInclusionProof [4]types.Root
}

type AggregateAndProof struct {
	AggregatorIndex types.ValidatorIndex
	Aggregate       Attestation
	SelectionProof  types.BLSSignature
}

type SignedAggregateAndProof struct {
	Message   AggregateAndProof
	Signature types.BLSSignature
}

// Heze returns the same in Heze's containers, which have other roots. The two share their memory.
func (s *SignedAggregateAndProof) Heze() *heze.SignedAggregateAndProof {
	m := &s.Message
	return &heze.SignedAggregateAndProof{Signature: s.Signature, Message: heze.AggregateAndProof{
		AggregatorIndex: m.AggregatorIndex, Aggregate: heze.Attestation(m.Aggregate), SelectionProof: m.SelectionProof,
	}}
}

// NewSignedAggregateAndProof returns one of Heze as Fulu has it. The two share their memory.
func NewSignedAggregateAndProof(s *heze.SignedAggregateAndProof) *SignedAggregateAndProof {
	m := &s.Message
	return &SignedAggregateAndProof{Signature: s.Signature, Message: AggregateAndProof{
		AggregatorIndex: m.AggregatorIndex, Aggregate: Attestation(m.Aggregate), SelectionProof: m.SelectionProof,
	}}
}

// NewPayloadRequest returns what the execution client is to judge of a block, in the containers of later forks. The two
// share the memory of their lists.
func (b *BeaconBlock) NewPayloadRequest(blobs []types.VersionedHash) *izar.NewPayloadRequest {
	r := &izar.NewPayloadRequest{
		VersionedHashes: blobs, ParentBeaconBlockRoot: b.ParentRoot, ExecutionRequests: *b.Body.ExecutionRequests.Izar(),
	}
	types.CopyShared(&r.ExecutionPayload, &b.Body.ExecutionPayload)
	r.ExecutionPayload.SlotNumber = uint64(b.Slot)
	return r
}
