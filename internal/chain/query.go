package chain

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/geanlabs/gean/internal/forkchoice"
	"github.com/geanlabs/gean/internal/importer"
	"github.com/geanlabs/gean/internal/p2p"
	"github.com/geanlabs/gean/internal/p2p/validate"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/transition/rules"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
)

// Summary is how the chain stands.
type Summary struct {
	Head                 types.Root
	HeadSlot             types.Slot
	Justified, Finalized izar.Checkpoint
	// FinalizedSlot is of the finalized block.
	FinalizedSlot types.Slot
	// Optimistic says that the execution client has yet to judge the head's payloads.
	Optimistic bool
}

// Summary returns how the chain stands.
func (c *Chain) Summary() Summary {
	v := c.view.Load()
	return Summary{v.head.Root, v.headSlot, v.justified, v.finalized, v.finalizedSlot, v.optimistic}
}

// ErrNoLiveness is of an epoch other than the current and the previous one.
var ErrNoLiveness = errors.New("liveness is kept for the current and the previous epoch")

// ErrUnwatched is of an epoch in which this node was not up from the start.
var ErrUnwatched = errors.New("this node was not up for all of the epoch, so it cannot say that a validator is not live")

// Live reports which of the validators sent a message of an epoch that this node saw.
func (c *Chain) Live(ctx context.Context, epoch types.Epoch, validators []types.ValidatorIndex) (live []bool, err error) {
	if current := transition.ComputeEpochAtSlot(c.Config, c.CurrentSlot()); epoch+1 < current || epoch > current {
		return nil, ErrNoLiveness
	}
	err = c.Do(ctx, func(*validate.Checker) {
		for _, validator := range validators {
			live = append(live, c.live[epoch][validator])
		}
	})
	// A validator client may start a validator that is not live.
	if err == nil && epoch < c.watching && slices.Contains(live, false) {
		return nil, ErrUnwatched
	}
	return live, err
}

// ForkChoice returns the nodes that fork choice keeps, and its checkpoints.
func (c *Chain) ForkChoice(ctx context.Context) (nodes []forkchoice.TreeNode, justified, finalized izar.Checkpoint, err error) {
	err = c.Do(ctx, func(*validate.Checker) {
		store := c.Importer.ForkChoice()
		nodes, justified, finalized = store.Tree(), store.Justified(), store.Finalized()
	})
	return nodes, justified, finalized, err
}

// EngineAway reports whether the execution client failed to answer when it was last told of the head.
func (c *Chain) EngineAway() bool { return c.engineAway.Load() }

// CanonicalRoot returns the block of a slot in the head's chain, or false if the slot is empty or its
// block is not here.
func (c *Chain) CanonicalRoot(slot types.Slot) (types.Root, bool, error) {
	for block, err := range c.canonical(slot, 1) {
		if errors.Is(err, p2p.ErrUnavailable) {
			break
		}
		return block.Root, err == nil, err
	}
	return types.Root{}, false, nil
}

// ErrNoState is of a state from before the finalized block, or from the future.
var ErrNoState = errors.New("the state is not kept")

// states rebuilds states that are not in memory, one at a time.
type states struct {
	rules *rules.Rules
	mu    sync.Mutex
	// last is the newest one made, the post state of block brought forward to its slot.
	last  *versioned.State
	block types.Root
}

// StateOf returns the post state of a stored block.
func (c *Chain) StateOf(ctx context.Context, block types.Root) (*versioned.State, error) {
	signed, err := c.Store.EncodedBlock(block)
	if err != nil {
		return nil, err
	}
	if signed == nil || signed.Slot < c.view.Load().finalizedSlot {
		return nil, fmt.Errorf("block %x: %w", block, ErrNoState)
	}
	return c.stateAt(ctx, block, signed.Slot)
}

// StateAt returns the state of the head's chain at a slot.
func (c *Chain) StateAt(ctx context.Context, slot types.Slot) (*versioned.State, error) {
	finalized := c.view.Load().finalizedSlot
	if slot < finalized || slot > c.CurrentSlot() {
		return nil, fmt.Errorf("slot %d: %w", slot, ErrNoState)
	}
	var last types.Root
	for block, err := range c.canonical(finalized, uint64(slot-finalized)+1) {
		if err != nil {
			return nil, err
		}
		last = block.Root
	}
	return c.stateAt(ctx, last, slot)
}

// stateAt returns the post state of a block, brought forward to a slot if that is later.
func (c *Chain) stateAt(ctx context.Context, block types.Root, slot types.Slot) (*versioned.State, error) {
	var recent *versioned.State
	var prepared func() (*versioned.State, error)
	if err := c.Do(ctx, func(*validate.Checker) {
		recent, prepared = c.Importer.RecentState(block), c.Importer.Prepared(block, slot)
	}); err != nil {
		return nil, err
	}
	if recent != nil && recent.Slot() >= slot {
		return recent, nil
	}
	m := &c.states
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.last != nil && m.block == block && m.last.Slot() == slot {
		return m.last, nil
	}
	s := recent
	if prepared != nil {
		var err error
		if s, err = prepared(); err != nil {
			return nil, err
		}
	} else if s == nil {
		var err error
		if s, err = importer.Rebuild(m.rules, c.Store, block, func(types.Root) *versioned.State { return nil }); err != nil {
			return nil, err
		}
	}
	s, err := m.rules.Advance(s, slot)
	if err != nil {
		return nil, err
	}
	m.last, m.block = s, block
	return s, nil
}

// BlockOfState returns the block of the head's chain, from the finalized one on, whose post state has a
// root.
func (c *Chain) BlockOfState(root types.Root) (types.Root, types.Slot, error) {
	for entry, err := range c.canonical(c.view.Load().finalizedSlot, ^uint64(0)) {
		if err != nil {
			return types.Root{}, 0, err
		}
		signed, err := c.Store.Block(entry.Root)
		if err != nil {
			return types.Root{}, 0, err
		}
		if signed != nil && signed.Header().StateRoot == root {
			return entry.Root, entry.Slot, nil
		}
	}
	return types.Root{}, 0, fmt.Errorf("root %x: %w", root, ErrNoState)
}

// CanonicalChild returns the block of the head's chain that builds on a stored one, or false.
func (c *Chain) CanonicalChild(parent types.Root) (types.Root, bool, error) {
	signed, err := c.Store.EncodedBlock(parent)
	if err != nil || signed == nil {
		return types.Root{}, false, err
	}
	for block, err := range c.canonical(signed.Slot, ^uint64(0)) {
		if err != nil {
			return types.Root{}, false, err
		}
		if block.Slot > signed.Slot {
			return block.Root, block.Parent == parent, nil
		}
	}
	return types.Root{}, false, nil
}
