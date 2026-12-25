package da

import (
	"errors"
	"fmt"
	"sync"

	kzg "github.com/crate-crypto/go-eth-kzg"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

// setup loads the trusted setup of the KZG ceremony on first use, which takes a moment.
var setup = sync.OnceValues(kzg.NewContext4096Secure)

// LoadSetup loads the trusted setup, so that the first blobs do not wait for it.
func LoadSetup() error {
	_, err := setup()
	return err
}

// CheckSidecar checks a column's shape against the commitments in its block's bid.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/p2p-interface.md#modified-verify_data_column_sidecar
func CheckSidecar(sidecar *izar.DataColumnSidecar, commitments []types.KZGCommitment) error {
	switch cells := len(sidecar.Column); {
	case sidecar.Index >= NumberOfColumns:
		return fmt.Errorf("column index %d", sidecar.Index)
	case cells == 0:
		return errors.New("column without cells")
	case cells != len(commitments):
		return fmt.Errorf("column of %d cells for %d commitments", cells, len(commitments))
	case cells != len(sidecar.KZGProofs):
		return fmt.Errorf("column of %d cells with %d proofs", cells, len(sidecar.KZGProofs))
	}
	return nil
}

// VerifySidecar checks the proof of every cell of a column that CheckSidecar accepted. It takes
// milliseconds.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/p2p-interface.md#modified-verify_data_column_sidecar_kzg_proofs
func VerifySidecar(sidecar *izar.DataColumnSidecar, commitments []types.KZGCommitment) error {
	context, err := setup()
	if err != nil {
		return err
	}
	n := len(sidecar.Column)
	indices, cells := make([]uint64, n), make([]*kzg.Cell, n)
	for i := range sidecar.Column {
		indices[i], cells[i] = uint64(sidecar.Index), (*kzg.Cell)(&sidecar.Column[i])
	}
	return context.VerifyCellKZGProofBatch(convert[kzg.KZGCommitment](commitments), indices, cells,
		convert[kzg.KZGProof](sidecar.KZGProofs))
}

func convert[To, From ~[48]byte](from []From) []To {
	to := make([]To, len(from))
	for i := range from {
		to[i] = To(from[i])
	}
	return to
}

// Sidecars returns every column of a block's blobs, given the proof of each cell, blob by blob, as
// an execution client returns them.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/builder.md#modified-get_data_column_sidecars
func Sidecars(slot types.Slot, block types.Root, blobs [][]byte, proofs []types.KZGProof) ([]*izar.DataColumnSidecar, error) {
	if len(proofs) != len(blobs)*NumberOfColumns {
		return nil, fmt.Errorf("%d cell proofs for %d blobs", len(proofs), len(blobs))
	}
	if len(blobs) == 0 {
		return nil, nil
	}
	context, err := setup()
	if err != nil {
		return nil, err
	}
	sidecars := emptySidecars(slot, block, len(blobs))
	for row, blob := range blobs {
		if len(blob) != len(kzg.Blob{}) {
			return nil, fmt.Errorf("blob of %d bytes", len(blob))
		}
		cells, err := context.ComputeCells((*kzg.Blob)(blob), 0)
		if err != nil {
			return nil, fmt.Errorf("blob %d: %w", row, err)
		}
		for column, sidecar := range sidecars {
			sidecar.Column[row] = izar.Cell(*cells[column])
			sidecar.KZGProofs[row] = proofs[row*NumberOfColumns+column]
		}
	}
	return sidecars, nil
}

// Recover returns every column of a block, given at least half of them, verified, in ascending
// order of index. It takes a large part of a second.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/fulu/das-core.md#recover_matrix
func Recover(held []*izar.DataColumnSidecar) ([]*izar.DataColumnSidecar, error) {
	if len(held) < NumberOfColumns/2 {
		return nil, fmt.Errorf("%d columns are too few to recover the rest", len(held))
	}
	context, err := setup()
	if err != nil {
		return nil, err
	}
	indices, cells := make([]uint64, len(held)), make([]*kzg.Cell, len(held))
	for i, sidecar := range held {
		indices[i] = uint64(sidecar.Index)
	}
	sidecars := emptySidecars(held[0].Slot, held[0].BeaconBlockRoot, len(held[0].Column))
	for row := range held[0].Column {
		for i, sidecar := range held {
			cells[i] = (*kzg.Cell)(&sidecar.Column[row])
		}
		recovered, proofs, err := context.RecoverCellsAndComputeKZGProofs(indices, cells, 0)
		if err != nil {
			return nil, fmt.Errorf("blob %d: %w", row, err)
		}
		for column, sidecar := range sidecars {
			sidecar.Column[row] = izar.Cell(*recovered[column])
			sidecar.KZGProofs[row] = types.KZGProof(proofs[column])
		}
	}
	return sidecars, nil
}

func emptySidecars(slot types.Slot, block types.Root, blobs int) []*izar.DataColumnSidecar {
	sidecars := make([]*izar.DataColumnSidecar, NumberOfColumns)
	for column := range sidecars {
		sidecars[column] = &izar.DataColumnSidecar{
			Index: types.ColumnIndex(column), Slot: slot, BeaconBlockRoot: block,
			Column: make([]izar.Cell, blobs), KZGProofs: make([]types.KZGProof, blobs),
		}
	}
	return sidecars
}
