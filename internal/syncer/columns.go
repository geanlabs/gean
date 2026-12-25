package syncer

import (
	"errors"
	"fmt"
	"slices"

	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/geanlabs/gean/internal/chain"
	"github.com/geanlabs/gean/internal/core/logger"
	"github.com/geanlabs/gean/internal/da"
	"github.com/geanlabs/gean/internal/p2p"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

// fetchWaitedFor fetches the columns that payloads wait for.
func (s *Syncer) fetchWaitedFor() {
	waiting, err := s.chain.WaitingFor(s.ctx)
	if err != nil || len(waiting) == 0 {
		return
	}
	// Even some of them help: with half, the rest can be recovered.
	columns, err := s.fetchColumns(waiting)
	if err != nil && !errors.Is(err, errNoPeer) {
		logger.Warn(logger.Sync, "%v", err)
	}
	for _, of := range columns {
		if err := s.chain.AddColumns(s.ctx, of); err != nil {
			return
		}
	}
}

// fillGap fetches the columns that the node came to keep after it had their blocks. It waits while the node is
// catching up.
func (s *Syncer) fillGap() {
	for s.ctx.Err() == nil && !s.behind.Load() {
		gap, err := s.chain.Gap(window)
		if err != nil {
			logger.Error(logger.Sync, "look for lacking columns: %v", err)
		}
		if gap == nil {
			return
		}
		columns, missing := s.fetchColumns(gap.Blocks)
		if err := s.chain.Fill(s.ctx, gap, columns, missing == nil); err != nil && s.ctx.Err() == nil {
			logger.Error(logger.Sync, "store columns of slots %d to %d: %v", gap.Start, gap.End-1, err)
			return
		}
		if missing != nil {
			if s.ctx.Err() == nil && !errors.Is(missing, errNoPeer) {
				logger.Warn(logger.Sync, "fetch columns of slots %d to %d: %v", gap.Start, gap.End-1, missing)
			}
			return
		}
	}
}

// fetchColumns asks the peers that keep them for columns of blocks, and verifies them. It returns what
// it got by block, along with an error if that is not all.
func (s *Syncer) fetchColumns(wanted map[types.Root]chain.Lacking) (map[types.Root][]*izar.DataColumnSidecar, error) {
	left := map[types.Root][]types.ColumnIndex{}
	for root, block := range wanted {
		left[root] = slices.Clone(block.Columns)
	}
	useless := map[peer.ID]bool{}
	got := map[types.Root][]*izar.DataColumnSidecar{}
	for len(left) > 0 {
		p, ok := s.pick(func(p *p2p.Peer) bool { return !useless[p.ID] && len(request(left, p.Columns)) > 0 })
		if !ok {
			return got, fmt.Errorf("columns of %d blocks: %w", len(left), errNoPeer)
		}
		ids := request(left, p.Columns)
		ids = ids[:min(uint64(len(ids)), s.config.MaxRequestBlocksDeneb)]
		columns, err := s.network.ColumnsByRoot(s.ctx, p.ID, ids)
		// A peer may send a part at a time, but not nothing.
		useless[p.ID] = len(columns) == 0
		for _, column := range columns {
			root := column.BeaconBlockRoot
			if bad := verifyColumn(column, wanted[root]); bad != nil {
				err = fmt.Errorf("%w: column %d of block %x: %w", p2p.ErrBadResponse, column.Index, root, bad)
				break
			}
			got[root] = append(got[root], column)
			left[root] = slices.DeleteFunc(left[root], func(index types.ColumnIndex) bool { return index == column.Index })
			if len(left[root]) == 0 {
				delete(left, root)
			}
		}
		if err != nil {
			useless[p.ID] = true
			s.failed(p.ID, err)
		}
		if s.ctx.Err() != nil {
			return got, s.ctx.Err()
		}
	}
	return got, nil
}

func verifyColumn(column *izar.DataColumnSidecar, of chain.Lacking) error {
	if column.Slot != of.Slot {
		return fmt.Errorf("it says slot %d, not %d", column.Slot, of.Slot)
	}
	if err := da.CheckSidecar(column, of.Commitments); err != nil {
		return err
	}
	return da.VerifySidecar(column, of.Commitments)
}

// request returns what to ask a peer for that keeps some columns.
func request(left map[types.Root][]types.ColumnIndex, kept []types.ColumnIndex) []izar.DataColumnsByRootIdentifier {
	var ids []izar.DataColumnsByRootIdentifier
	for root, columns := range left {
		id := izar.DataColumnsByRootIdentifier{BlockRoot: root}
		for _, index := range columns {
			if _, ok := slices.BinarySearch(kept, index); ok {
				id.Columns = append(id.Columns, index)
			}
		}
		if len(id.Columns) > 0 {
			ids = append(ids, id)
		}
	}
	return ids
}
