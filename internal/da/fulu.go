package da

import (
	"crypto/sha256"
	"errors"
	"fmt"

	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/fulu"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
)

// FromFulu returns what a column of Fulu has in common with those of later forks, after a check of its shape. The rest of
// it can be made from its block. VerifyFulu checks that rest, and the proofs.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/fulu/p2p-interface.md#new-verify_data_column_sidecar
func FromFulu(c *types.Config, sidecar *fulu.DataColumnSidecar) (*izar.DataColumnSidecar, error) {
	header := &sidecar.SignedBlockHeader.Message
	root, err := c.SSZ().HashTreeRoot(header)
	if err != nil {
		return nil, err
	}
	column := &izar.DataColumnSidecar{
		Index: sidecar.Index, Column: sidecar.Column, KZGProofs: sidecar.KZGProofs, Slot: header.Slot, BeaconBlockRoot: root,
	}
	if limit := c.GetBlobParameters(transition.ComputeEpochAtSlot(c, header.Slot)).MaxBlobsPerBlock; uint64(len(sidecar.KZGCommitments)) > limit {
		return nil, fmt.Errorf("column of %d blobs, over the limit of %d", len(sidecar.KZGCommitments), limit)
	}
	return column, CheckSidecar(column, sidecar.KZGCommitments)
}

// VerifyFulu checks that the commitments of a column of Fulu are those of the block that its header is of, and that its
// cells are of them. It does not check the header's signature.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/fulu/p2p-interface.md#new-verify_data_column_sidecar_inclusion_proof
func VerifyFulu(c *types.Config, sidecar *fulu.DataColumnSidecar) error {
	// The root of a container with one field is that of the field.
	root, err := c.SSZ().HashTreeRoot(&struct {
		Commitments []types.KZGCommitment `ssz-max:"4096" dynssz-max:"MAX_BLOB_COMMITMENTS_PER_BLOCK"`
	}{sidecar.KZGCommitments})
	if err != nil {
		return err
	}
	at := fulu.BlobKZGCommitmentsGindex
	for _, sibling := range sidecar.KZGCommitmentsInclusionProof {
		if at%2 == 0 {
			root = sha256.Sum256(append(root[:], sibling[:]...))
		} else {
			root = sha256.Sum256(append(sibling[:], root[:]...))
		}
		at /= 2
	}
	if root != sidecar.SignedBlockHeader.Message.BodyRoot {
		return errors.New("the commitments are not those of the block")
	}
	return VerifySidecar(&izar.DataColumnSidecar{Index: sidecar.Index, Column: sidecar.Column, KZGProofs: sidecar.KZGProofs}, sidecar.KZGCommitments)
}

// ToFulu returns the columns of a block of Fulu as peers of that fork want them.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/fulu/validator.md#get_data_column_sidecars_from_block
func ToFulu(c *types.Config, block *fulu.SignedBeaconBlock, columns []*izar.DataColumnSidecar) ([]*fulu.DataColumnSidecar, error) {
	m := &block.Message
	tree, err := c.SSZ().GetTree(&m.Body)
	if err != nil {
		return nil, err
	}
	proof, err := tree.Prove(fulu.BlobKZGCommitmentsGindex)
	if err != nil {
		return nil, err
	}
	all := fulu.DataColumnSidecar{
		KZGCommitments: m.Body.BlobKZGCommitments,
		SignedBlockHeader: heze.SignedBeaconBlockHeader{Signature: block.Signature, Message: izar.BeaconBlockHeader{
			Slot: m.Slot, ProposerIndex: m.ProposerIndex, ParentRoot: m.ParentRoot, StateRoot: m.StateRoot, BodyRoot: types.Root(tree.Hash()),
		}},
	}
	if len(proof.Hashes) != len(all.KZGCommitmentsInclusionProof) {
		return nil, fmt.Errorf("inclusion proof of %d hashes", len(proof.Hashes))
	}
	for i, hash := range proof.Hashes {
		all.KZGCommitmentsInclusionProof[i] = types.Root(hash)
	}
	sidecars := make([]*fulu.DataColumnSidecar, len(columns))
	for i, column := range columns {
		sidecar := all
		sidecar.Index, sidecar.Column, sidecar.KZGProofs = column.Index, column.Column, column.KZGProofs
		sidecars[i] = &sidecar
	}
	return sidecars, nil
}
