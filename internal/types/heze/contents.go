package heze

import (
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

// BlockContents is a block with the payload that its proposer reveals after it.
//
// https://github.com/ethereum/beacon-APIs
type BlockContents struct {
	Block                    *BeaconBlock
	ExecutionPayloadEnvelope *izar.ExecutionPayloadEnvelope
	KZGProofs                []types.KZGProof `ssz-max:"524288"`
	Blobs                    [][]byte         `ssz-size:"?,131072" ssz-max:"4096"`
}

// SignedExecutionPayloadEnvelopeContents is a signed envelope with the blobs of its payload.
//
// https://github.com/ethereum/beacon-APIs
type SignedExecutionPayloadEnvelopeContents struct {
	SignedExecutionPayloadEnvelope *SignedExecutionPayloadEnvelope
	KZGProofs                      []types.KZGProof `ssz-max:"524288"`
	Blobs                          [][]byte         `ssz-size:"?,131072" ssz-max:"4096"`
}
