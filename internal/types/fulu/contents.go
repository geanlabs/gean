package fulu

import "github.com/geanlabs/gean/internal/types"

// BlockContents is a block with the blobs of the payload in it.
//
// https://github.com/ethereum/beacon-APIs/blob/master/types/fulu/block_contents.yaml
type BlockContents struct {
	Block     *BeaconBlock
	KZGProofs []types.KZGProof `ssz-max:"524288"`
	Blobs     [][]byte         `ssz-size:"?,131072" ssz-max:"4096"`
}

// SignedBlockContents is BlockContents with the proposer's signature.
//
// https://github.com/ethereum/beacon-APIs/blob/master/types/fulu/block_contents.yaml
type SignedBlockContents struct {
	SignedBlock *SignedBeaconBlock
	KZGProofs   []types.KZGProof `ssz-max:"524288"`
	Blobs       [][]byte         `ssz-size:"?,131072" ssz-max:"4096"`
}
