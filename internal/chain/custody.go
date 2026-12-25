package chain

import (
	"context"
	"errors"
	"fmt"

	"github.com/geanlabs/gean/internal/core/logger"
	"github.com/geanlabs/gean/internal/p2p"
	"github.com/geanlabs/gean/internal/p2p/validate"
	"github.com/geanlabs/gean/internal/store"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

// joining is how many slots the topics of more columns are joined ahead of the first block that has to have them.
const joining = 2

// Custody is what the node keeps of the data of blocks.
type Custody struct {
	// MetaData is what peers are told of it.
	MetaData p2p.MetaData
	// Since is the first slot from which on all of it is here, or 0 if it is for all blocks.
	Since types.Slot
}

// LoadCustody returns what is in a store. If there is nothing, it starts with some custody groups.
func LoadCustody(c *types.Config, st *store.Store, groups uint64) (Custody, error) {
	kept := Custody{MetaData: p2p.MetaData{Attnets: [8]byte{1}, CustodyGroupCount: groups}}
	if groups > c.NumberOfCustodyGroups {
		return kept, fmt.Errorf("%d custody groups of %d", groups, c.NumberOfCustodyGroups)
	}
	encoded, err := st.Custody()
	if err != nil {
		return kept, err
	}
	if encoded == nil {
		return kept, putCustody(c, st, &kept)
	}
	if err := c.SSZ().UnmarshalSSZ(&kept, encoded); err != nil {
		return kept, fmt.Errorf("stored custody: %w", err)
	}
	return kept, nil
}

func putCustody(c *types.Config, st *store.Store, kept *Custody) error {
	encoded, err := c.SSZ().MarshalSSZ(kept)
	if err != nil {
		return err
	}
	return st.PutCustody(encoded)
}

// custody is which columns the node keeps. It never changes: another takes its place.
type custody struct {
	Custody
	// sampled has the columns that the data of blocks has to have from slot from on, and before those until then.
	sampled, before []types.ColumnIndex
	from            types.Slot
}

// MetaData is what the node tells peers of what it keeps.
func (c *Chain) MetaData() p2p.MetaData { return c.custody.Load().MetaData }

// Sampled returns the columns that the data of a slot's block has to have.
func (c *Chain) Sampled(slot types.Slot) []types.ColumnIndex {
	kept := c.custody.Load()
	if slot < kept.from {
		return kept.before
	}
	return kept.sampled
}

// Attached returns the validators that validator clients have this node work for.
func (c *Chain) Attached() []types.ValidatorIndex {
	c.proposals.mu.Lock()
	defer c.proposals.mu.Unlock()
	validators := make([]types.ValidatorIndex, 0, len(c.proposals.preferences))
	for validator := range c.proposals.preferences {
		validators = append(validators, validator)
	}
	return validators
}

// KeepMore has the node keep more groups of columns, with which it samples some columns. It reports whether it does:
// not if it keeps as many already, or if the last change is still to come. Peers are told at once, and that the
// data of blocks up to now is not all here.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/fulu/validator.md#validator-custody
func (c *Chain) KeepMore(ctx context.Context, groups uint64, sampled []types.ColumnIndex) (more bool, err error) {
	doErr := c.Do(ctx, func(*validate.Checker) {
		last, slot := c.custody.Load(), c.CurrentSlot()
		if groups <= last.MetaData.CustodyGroupCount || slot < last.from {
			return
		}
		next := *last
		next.MetaData.CustodyGroupCount = groups
		next.MetaData.SeqNumber++
		if len(sampled) > len(last.sampled) {
			next.before, next.sampled, next.from = last.sampled, sampled, slot+joining
			next.Since = next.from
		}
		if err = putCustody(c.Config, c.Store, &next.Custody); err != nil {
			return
		}
		c.custody.Store(&next)
		more = true
		logger.Info(logger.Chain, "keeping %d custody groups instead of %d", groups, last.MetaData.CustodyGroupCount)
	})
	if doErr != nil {
		return false, doErr
	}
	return more, err
}

// SetAttnets has peers told that the node is in other attestation subnets, if it is.
func (c *Chain) SetAttnets(ctx context.Context, attnets [8]byte) (err error) {
	doErr := c.Do(ctx, func(*validate.Checker) {
		next := *c.custody.Load()
		if next.MetaData.Attnets == attnets {
			return
		}
		next.MetaData.Attnets = attnets
		next.MetaData.SeqNumber++
		if err = putCustody(c.Config, c.Store, &next.Custody); err == nil {
			c.custody.Store(&next)
		}
	})
	return errors.Join(doErr, err)
}

// Gap is a range of slots, of which End is not one, whose blocks may lack columns that the node keeps since.
type Gap struct {
	Start, End types.Slot
	// Blocks has those that do.
	Blocks map[types.Root]Lacking
	// last is set if peers need no columns from before.
	last bool
}

// Gap returns the last such slots, at most count, or nil if there are none. It waits until the chain is past them.
func (c *Chain) Gap(count types.Slot) (*Gap, error) {
	kept, v := c.custody.Load(), c.view.Load()
	if kept.Since == 0 || v.headSlot < kept.Since {
		return nil, nil
	}
	now, first := transition.ComputeEpochAtSlot(c.Config, c.CurrentSlot()), v.oldest
	if keep := c.Config.MinEpochsForDataColumnSidecarsRequests; now > keep {
		first = max(first, transition.ComputeStartSlotAtEpoch(c.Config, now-keep))
	}
	g := &Gap{Start: first, End: kept.Since, Blocks: map[types.Root]Lacking{}}
	if g.End > first+count {
		g.Start = g.End - count
	}
	if g.last = g.Start == first; g.End <= first {
		return g, nil
	}
	for block, err := range c.canonical(g.Start, uint64(g.End-g.Start)) {
		if err != nil {
			return nil, err
		}
		if !block.full {
			continue
		}
		signed, err := c.Store.Block(block.Root)
		if err != nil {
			return nil, err
		}
		lacking := Lacking{Slot: block.Slot, Commitments: signed.Bid().BlobKZGCommitments}
		if len(lacking.Commitments) == 0 {
			continue
		}
		for _, column := range kept.sampled {
			found, err := c.Store.EncodedColumn(block.Slot, block.Root, column)
			if err != nil {
				return nil, err
			}
			if found == nil {
				lacking.Columns = append(lacking.Columns, column)
			}
		}
		if len(lacking.Columns) > 0 {
			g.Blocks[block.Root] = lacking
		}
	}
	return g, nil
}

// Fill stores columns of a gap, and closes it if they are all that it lacks.
func (c *Chain) Fill(ctx context.Context, g *Gap, columns map[types.Root][]*izar.DataColumnSidecar, all bool) (err error) {
	if doErr := c.Do(ctx, func(*validate.Checker) {
		for _, of := range columns {
			if err = c.Store.PutColumns(of); err != nil {
				return
			}
		}
		next := *c.custody.Load()
		// The node may keep still more by now.
		if !all || next.Since != g.End {
			return
		}
		if next.Since = g.Start; g.last {
			next.Since = 0
		}
		if err = putCustody(c.Config, c.Store, &next.Custody); err == nil {
			c.custody.Store(&next)
		}
	}); doErr != nil {
		return doErr
	}
	return err
}

// lacks returns the columns that a block with blobs still needs.
func (c *Chain) lacks(slot types.Slot, root types.Root) []types.ColumnIndex {
	return c.columns.Missing(root, c.Sampled(slot))
}
