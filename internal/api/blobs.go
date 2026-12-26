package api

import (
	"bytes"
	"context"
	"net/http"
	"slices"

	"github.com/geanlabs/gean/internal/da"
	"github.com/geanlabs/gean/internal/execution"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/fulu"
	"github.com/geanlabs/gean/internal/types/izar"
)

// heldColumns returns those of a block's columns that are stored.
func (a *api) heldColumns(b *foundBlock, indices []types.ColumnIndex) ([]*izar.DataColumnSidecar, error) {
	held := []*izar.DataColumnSidecar{}
	for _, index := range indices {
		encoded, err := a.Chain.Store.EncodedColumn(b.slot, b.root, index)
		if err != nil {
			return nil, err
		}
		if encoded == nil {
			continue
		}
		sidecar := new(izar.DataColumnSidecar)
		if err := a.config.SSZ().UnmarshalSSZ(sidecar, encoded); err != nil {
			return nil, err
		}
		held = append(held, sidecar)
	}
	return held, nil
}

func columnRange(first, end types.ColumnIndex) (indices []types.ColumnIndex) {
	for index := first; index < end; index++ {
		indices = append(indices, index)
	}
	return indices
}

func (a *api) dataColumns(r *http.Request) (*answer, error) {
	var indices []types.ColumnIndex
	for _, text := range queryList(r, "indices") {
		index, err := number[types.ColumnIndex]("column", text)
		if err != nil {
			return nil, err
		}
		if index >= da.NumberOfColumns {
			return nil, badRequest("there is no column %d", index)
		}
		indices = append(indices, index)
	}
	b, err := a.findBlock(r.PathValue("block_id"))
	if err != nil {
		return nil, err
	}
	if indices == nil {
		indices = columnRange(0, da.NumberOfColumns)
	}
	slices.Sort(indices)
	held, err := a.heldColumns(b, slices.Compact(indices))
	if err != nil {
		return nil, err
	}
	if b.signed.Fulu == nil {
		return a.container(held, b.slot, b.meta)
	}
	toFulu, err := da.ToFulu(a.config, b.signed.Fulu)
	if err != nil {
		return nil, err
	}
	columns := make([]*fulu.DataColumnSidecar, len(held))
	for i, column := range held {
		columns[i] = toFulu(column)
	}
	return a.container(columns, b.slot, b.meta)
}

// blobs returns the blobs of a block, or those of them that the request names by versioned hash. They are made from the
// block's columns, of which half are enough.
func (a *api) blobs(r *http.Request) (*answer, error) {
	wanted := map[types.VersionedHash]bool{}
	for _, text := range queryList(r, "versioned_hashes") {
		hash, ok := parseRoot(text)
		if !ok {
			return nil, badRequest("invalid versioned hash %q", text)
		}
		wanted[types.VersionedHash(hash)] = true
	}
	b, err := a.findBlock(r.PathValue("block_id"))
	if err != nil {
		return nil, err
	}
	var rows []int
	for row, commitment := range b.signed.Commitments() {
		hash := execution.VersionedHash(commitment)
		if len(wanted) > 0 && !wanted[hash] {
			continue
		}
		rows = append(rows, row)
		if len(wanted) > 0 {
			wanted[hash] = false // A block may have the same blob twice, but it was asked for once.
		}
	}
	blobs := make([][]byte, len(rows))
	if len(rows) > 0 {
		columns, err := a.blobColumns(r, b)
		if err != nil {
			return nil, err
		}
		for i, row := range rows {
			for _, sidecar := range columns {
				blobs[i] = append(blobs[i], sidecar.Column[row][:]...)
			}
		}
	}
	return &answer{data: lazy{blobs}, meta: b.meta, ssz: func() ([]byte, error) { return bytes.Join(blobs, nil), nil }}, nil
}

// blobColumns returns the first half of a block's columns, which is the blobs themselves.
func (a *api) blobColumns(r *http.Request, b *foundBlock) ([]*izar.DataColumnSidecar, error) {
	const half = da.NumberOfColumns / 2
	held, err := a.heldColumns(b, columnRange(0, half))
	if err != nil || len(held) == half {
		return held, err
	}
	rest, err := a.heldColumns(b, columnRange(half, da.NumberOfColumns))
	if err != nil {
		return nil, err
	}
	if held = append(held, rest...); len(held) < half {
		return nil, notFound("%d columns of block %x are here, and its blobs take %d", len(held), b.root, half)
	}
	all, err := alone(r.Context(), a, func() ([]*izar.DataColumnSidecar, error) { return da.Recover(held) })
	if err != nil {
		return nil, err
	}
	return all[:half], nil
}

// alone does what takes much of the processor, for one request at a time.
func alone[T any](ctx context.Context, a *api, do func() (T, error)) (T, error) {
	select {
	case a.slow <- struct{}{}:
		defer func() { <-a.slow }()
		return do()
	case <-ctx.Done():
		var none T
		return none, ctx.Err()
	}
}
