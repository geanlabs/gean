package chain

import (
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
