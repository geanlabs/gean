package chain

import (
	"errors"
	"slices"

	"github.com/geanlabs/gean/internal/lean/store"
	"github.com/geanlabs/gean/internal/lean/types"
)

// Status is where the chain is.
type Status struct {
	Intervals            uint64 // since genesis
	Head, Safe           types.Checkpoint
	Justified, Finalized types.Checkpoint
}

func (c *Chain) Status() Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	return Status{
		Intervals: c.intervals,
		Head:      types.Checkpoint{Root: c.head, Slot: c.blocks[c.head].Slot},
		Safe:      types.Checkpoint{Root: c.safe, Slot: c.blocks[c.safe].Slot},
		Justified: c.justified,
		Finalized: c.finalized,
	}
}

// ErrPruned is of a part of the chain that is not here, as the chain started after it.
var ErrPruned = errors.New("the chain does not go back that far")

// Range returns the blocks of the head's chain from slot start up to end, which it leaves out.
func (c *Chain) Range(start, end types.Slot) ([]types.Checkpoint, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if start < c.oldest {
		return nil, ErrPruned
	}
	// The store has the first block of the tree, and those before it.
	first := c.tree.Blocks()[0].Slot
	var blocks []types.Checkpoint
	var err error
	if start <= first {
		if blocks, err = c.store.FinalizedRange(start, min(end, first+1)); err != nil {
			return nil, err
		}
	}
	n := len(blocks)
	for b := c.blocks[c.head]; b != nil && b.Slot > first && b.Slot >= start; b = c.blocks[b.Parent] {
		if b.Slot < end {
			blocks = append(blocks, types.Checkpoint{Root: b.Root, Slot: b.Slot})
		}
	}
	slices.Reverse(blocks[n:])
	return blocks, nil
}

// FinalizedAt returns the finalized block of a slot, and whether there is one here.
func (c *Chain) FinalizedAt(slot types.Slot) (types.Root, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if slot > c.finalized.Slot {
		return types.Root{}, false, nil
	}
	for b := c.blocks[c.finalized.Root]; b != nil && b.Slot >= slot; b = c.blocks[b.Parent] {
		if b.Slot == slot {
			return b.Root, true, nil
		}
	}
	return c.store.Finalized(slot)
}

// Has reports whether the chain has a block.
func (c *Chain) Has(root types.Root) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok, err := c.slotOf(root)
	return ok, err
}

// SignedBlock returns a block with its proof, or nil if the chain does not have both.
func (c *Chain) SignedBlock(root types.Root) (*types.SignedBlock, error) {
	return c.store.SignedBlock(root)
}

// State returns the state after a block of Tree.
func (c *Chain) State(root types.Root) (*types.State, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.state(root)
}

// Weighed is a block, and how many validators' latest votes are for it or blocks after it.
type Weighed struct {
	store.Summary
	Weight int
}

// Tree returns the blocks that were not finalized until lately, or are not yet.
func (c *Chain) Tree() []Weighed {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, weights := c.tree.Weigh(c.tree.Blocks()[0].Root, c.known.heads(), 0)
	blocks := make([]Weighed, len(weights))
	for i, b := range c.tree.Blocks() {
		blocks[i] = Weighed{Summary: c.blocks[b.Root].Summary, Weight: weights[i]}
	}
	return blocks
}

// Fresh returns the proofs of votes that do not count for the head yet.
func (c *Chain) Fresh() []Votes {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.fresh.votes)
}

// Known returns the proofs of votes that count for the head.
func (c *Chain) Known() []Votes {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.known.votes)
}
