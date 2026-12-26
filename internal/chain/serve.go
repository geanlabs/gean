package chain

import (
	"fmt"
	"iter"
	"slices"
	"sync"

	"github.com/geanlabs/gean/internal/da"
	"github.com/geanlabs/gean/internal/forkchoice"
	"github.com/geanlabs/gean/internal/p2p"
	"github.com/geanlabs/gean/internal/store"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/fulu"
	"github.com/geanlabs/gean/internal/types/izar"
)

// view is what other goroutines see of the chain. It never changes: another takes its place.
type view struct {
	finalized, justified izar.Checkpoint
	finalizedSlot        types.Slot
	head                 forkchoice.Node
	headSlot             types.Slot
	oldest               types.Slot
	optimistic           bool
	// recent has the blocks of the head's chain from the finalized one on.
	recent map[types.Root]bool
}

func (c *Chain) updateView() error {
	oldest, err := c.Store.Oldest()
	if err != nil {
		return err
	}
	store := c.Importer.ForkChoice()
	head := store.Head()
	v := &view{
		finalized: store.Finalized(), justified: store.Justified(),
		head: head, oldest: oldest.Slot, optimistic: store.Optimistic(head), recent: map[types.Root]bool{},
	}
	v.headSlot, _ = store.Slot(head.Root)
	v.finalizedSlot, _ = store.Slot(v.finalized.Root)
	// Until finality moves on, fork choice has the block it started from in that block's epoch. But it was
	// finalized as the last block before the start of an epoch, and peers that have another block at the
	// start of its own would take this node to be on another chain.
	perEpoch := types.Slot(c.Config.SlotsPerEpoch)
	v.finalized.Epoch = max(v.finalized.Epoch, types.Epoch((v.finalizedSlot+perEpoch-1)/perEpoch))
	for root := range store.Ancestors(head.Root) {
		v.recent[root] = true
	}
	if before := c.view.Swap(v); before != nil {
		c.tellChanges(before, v)
	}
	return nil
}

// Status is what the node tells peers of its chain.
func (c *Chain) Status() p2p.Status {
	v := c.view.Load()
	epoch := transition.ComputeEpochAtSlot(c.Config, c.CurrentSlot())
	status := p2p.Status{
		ForkDigest:     c.Config.ComputeForkDigest(c.GenesisRoot, epoch),
		FinalizedEpoch: v.finalized.Epoch, FinalizedRoot: v.finalized.Root,
		HeadRoot: v.head.Root, HeadSlot: v.headSlot,
		// Not all columns are here from before the node came to keep more.
		EarliestAvailableSlot: min(max(v.oldest, c.custody.Load().Since), v.headSlot),
	}
	if v.finalized.Epoch == 0 {
		status.FinalizedRoot = types.Root{}
	}
	return status
}

// Conflicts reports whether the chain has finalized another block than root at epoch.
func (c *Chain) Conflicts(epoch types.Epoch, root types.Root) bool {
	v := c.view.Load()
	if epoch == 0 || epoch > v.finalized.Epoch {
		return false
	}
	if epoch == v.finalized.Epoch {
		return root != v.finalized.Root
	}
	if transition.ComputeStartSlotAtEpoch(c.Config, epoch) < v.oldest {
		return false
	}
	// All that is stored from before the finalized block is of its chain.
	block, err := c.Store.EncodedBlock(root)
	return err == nil && (block == nil || block.Slot > v.finalizedSlot)
}

// canonical yields the blocks of the head's chain that are in a range of slots, and whether the chain
// has their payloads.
func (c *Chain) canonical(start types.Slot, count uint64) iter.Seq2[canonicalBlock, error] {
	return func(yield func(canonicalBlock, error) bool) {
		v := c.view.Load()
		if start < v.oldest {
			yield(canonicalBlock{}, p2p.ErrUnavailable)
			return
		}
		end := start + types.Slot(count)
		if end < start {
			end = ^types.Slot(0)
		}
		// Whether a block's payload is in the chain shows in the next block.
		var last *store.Entry
		for entry, err := range c.Store.Chain(start) {
			if err != nil {
				yield(canonicalBlock{}, err)
				return
			}
			if entry.Slot > v.finalizedSlot && !v.recent[entry.Root] {
				continue
			}
			if last != nil && !yield(canonicalBlock{*last, entry.BuildsOnPayload(last)}, nil) {
				return
			}
			if entry.Slot >= end {
				return
			}
			last = &entry
		}
		if last != nil {
			yield(canonicalBlock{*last, last.Root == v.head.Root && v.head.Status == forkchoice.Full}, nil)
		}
	}
}

type canonicalBlock struct {
	store.Entry
	full bool
}

// objects yields what of finds of each block. Nil is left out.
func (c *Chain) objects(start types.Slot, count uint64, of func(canonicalBlock) ([]byte, error)) p2p.Objects {
	return func(yield func(p2p.Object, error) bool) {
		for block, err := range c.canonical(start, count) {
			var ssz []byte
			if err == nil {
				ssz, err = of(block)
			}
			if err != nil {
				yield(p2p.Object{}, err)
				return
			}
			if ssz != nil && !yield(p2p.Object{Slot: block.Slot, SSZ: ssz}, nil) {
				return
			}
		}
	}
}

func encoded(found *store.Encoded, err error) ([]byte, error) {
	if err != nil || found == nil {
		return nil, err
	}
	return found.SSZ, nil
}

// BlocksByRange yields the blocks in a range of slots.
func (c *Chain) BlocksByRange(start types.Slot, count uint64) p2p.Objects {
	return c.objects(start, count, func(b canonicalBlock) ([]byte, error) { return encoded(c.Store.EncodedBlock(b.Root)) })
}

// EnvelopesByRange yields the payloads that the chain has in a range of slots.
func (c *Chain) EnvelopesByRange(start types.Slot, count uint64) p2p.Objects {
	return c.objects(start, count, func(b canonicalBlock) ([]byte, error) {
		if !b.full {
			return nil, nil
		}
		return encoded(c.Store.EncodedEnvelope(b.Root))
	})
}

// byRoot yields what find has of each root.
func byRoot(roots iter.Seq[types.Root], find func(types.Root) (*store.Encoded, error)) p2p.Objects {
	return func(yield func(p2p.Object, error) bool) {
		for root := range roots {
			found, err := find(root)
			if err != nil {
				yield(p2p.Object{}, err)
				return
			}
			if found != nil && !yield(p2p.Object{Slot: found.Slot, SSZ: found.SSZ}, nil) {
				return
			}
		}
	}
}

// BlocksByRoot yields the blocks of roots.
func (c *Chain) BlocksByRoot(roots []types.Root) p2p.Objects {
	return byRoot(slices.Values(roots), c.Store.EncodedBlock)
}

// EnvelopesByRoot yields the payloads of blocks.
func (c *Chain) EnvelopesByRoot(roots []types.Root) p2p.Objects {
	return byRoot(slices.Values(roots), c.Store.EncodedEnvelope)
}

// BlocksByHead yields a block and those before it.
func (c *Chain) BlocksByHead(root types.Root, count uint64) p2p.Objects {
	return func(yield func(p2p.Object, error) bool) {
		for range count {
			found, err := c.Store.EncodedBlock(root)
			if err != nil {
				yield(p2p.Object{}, err)
				return
			}
			if found == nil || !yield(p2p.Object{Slot: found.Slot, SSZ: found.SSZ}, nil) {
				return
			}
			if root, err = c.Store.Parent(found.Slot, root); err != nil {
				yield(p2p.Object{}, err)
				return
			}
		}
	}
}

// ColumnsByRange yields the columns that are kept of the blocks in a range of slots.
func (c *Chain) ColumnsByRange(start types.Slot, count uint64, columns []types.ColumnIndex) p2p.Objects {
	return func(yield func(p2p.Object, error) bool) {
		for block, err := range c.canonical(start, count) {
			if err != nil {
				yield(p2p.Object{}, err)
				return
			}
			if !c.yieldColumns(block.Slot, block.Root, columns, yield) {
				return
			}
		}
	}
}

// ColumnsByRoot yields the columns that are kept of blocks.
func (c *Chain) ColumnsByRoot(ids []izar.DataColumnsByRootIdentifier) p2p.Objects {
	return func(yield func(p2p.Object, error) bool) {
		for _, id := range ids {
			block, err := c.Store.EncodedBlock(id.BlockRoot)
			if err != nil {
				yield(p2p.Object{}, err)
				return
			}
			if block != nil && !c.yieldColumns(block.Slot, id.BlockRoot, id.Columns, yield) {
				return
			}
		}
	}
}

func (c *Chain) yieldColumns(slot types.Slot, root types.Root, columns []types.ColumnIndex,
	yield func(p2p.Object, error) bool) bool {
	find := func(index types.ColumnIndex) ([]byte, error) { return c.Store.EncodedColumn(slot, root, index) }
	if c.Config.ForkAt(transition.ComputeEpochAtSlot(c.Config, slot)) == types.Fulu {
		find = c.columnsOfFulu(slot, root)
	}
	for _, index := range columns {
		column, err := find(index)
		if err != nil {
			yield(p2p.Object{}, err)
			return false
		}
		if column != nil && !yield(p2p.Object{Slot: slot, SSZ: column}, nil) {
			return false
		}
	}
	return true
}

// columnsOfFulu returns what finds the encoded columns of a block of Fulu, or nil for one that is not here. The block has
// the rest of them, and is read when that is first needed.
func (c *Chain) columnsOfFulu(slot types.Slot, root types.Root) func(types.ColumnIndex) ([]byte, error) {
	toFulu := sync.OnceValues(func() (func(*izar.DataColumnSidecar) *fulu.DataColumnSidecar, error) {
		block, err := c.Store.Block(root)
		if err != nil {
			return nil, err
		}
		if block == nil {
			return nil, fmt.Errorf("the store has columns of block %x, but not the block", root)
		}
		return da.ToFulu(c.Config, block.Fulu)
	})
	return func(index types.ColumnIndex) ([]byte, error) {
		encoded, err := c.Store.EncodedColumn(slot, root, index)
		if err != nil || encoded == nil {
			return nil, err
		}
		column := new(izar.DataColumnSidecar)
		if err := c.Config.SSZ().UnmarshalSSZ(column, encoded); err != nil {
			return nil, err
		}
		convert, err := toFulu()
		if err != nil {
			return nil, err
		}
		return c.Config.SSZ().MarshalSSZ(convert(column))
	}
}
