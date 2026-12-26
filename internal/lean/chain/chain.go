// Package chain follows a lean chain: it takes blocks and votes, and says what the head is and what to
// vote for.
package chain

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/geanlabs/gean/internal/lean/forkchoice"
	"github.com/geanlabs/gean/internal/lean/genesis"
	"github.com/geanlabs/gean/internal/lean/store"
	"github.com/geanlabs/gean/internal/lean/types"
)

// Chain is safe for concurrent use. What it returns is not to be changed.
type Chain struct {
	network *genesis.Config
	store   *store.Store

	mu        sync.Mutex
	intervals uint64 // since genesis, up to which Tick has come
	tree      *forkchoice.Tree
	blocks    map[types.Root]*block // those of tree
	states    states
	head      types.Root
	safe      types.Root // the head by the votes of the last slot alone, if two thirds are for it
	justified types.Checkpoint
	finalized types.Checkpoint

	signatures signaturePool
	fresh      votePool // votes that do not count for the head yet
	known      votePool // those that do
}

type block struct {
	store.Summary
	onHead bool // whether it is on the head's chain
}

// Open returns the chain that s has. An empty s starts from anchor, which nil makes genesis. The state
// of anchor has to be trusted.
func Open(network *genesis.Config, s *store.Store, anchor *types.State) (*Chain, error) {
	id, err := networkID(network)
	if err != nil {
		return nil, err
	}
	found, summaries, err := s.Load()
	if err != nil {
		return nil, err
	}
	if found != nil && !bytes.Equal(found, id) {
		return nil, errors.New("the data directory has the chain of another network")
	}
	c := &Chain{network: network, store: s, blocks: make(map[types.Root]*block)}
	if found == nil {
		first, err := c.start(id, anchor)
		if err != nil {
			return nil, err
		}
		summaries = []store.Summary{first}
	}
	return c, c.load(summaries)
}

// networkID has all that the nodes of a network must agree on.
func networkID(network *genesis.Config) ([]byte, error) {
	state, err := network.State()
	if err != nil {
		return nil, err
	}
	root, err := state.HashTreeRoot()
	return fmt.Appendf(nil, "%x, slots of %d ms", root, network.SlotMs), err
}

func (c *Chain) start(id []byte, anchor *types.State) (first store.Summary, err error) {
	if anchor == nil {
		if anchor, err = c.network.State(); err != nil {
			return first, err
		}
	}
	if err := c.network.Check(anchor); err != nil {
		return first, err
	}
	header := anchor.LatestBlockHeader
	if header.StateRoot == (types.Root{}) {
		if header.StateRoot, err = anchor.HashTreeRoot(); err != nil {
			return first, err
		}
	}
	root, err := header.HashTreeRoot()
	if err != nil {
		return first, err
	}
	first = store.Summary{
		Slot: header.Slot, Root: root, Parent: header.ParentRoot,
		Justified: anchor.LatestJustified, Finalized: anchor.LatestFinalized,
	}
	// At genesis no block has a root yet that the state could name.
	if first.Justified.Root == (types.Root{}) {
		first.Justified.Root = root
	}
	if first.Finalized.Root == (types.Root{}) {
		first.Finalized.Root = root
	}
	return first, c.store.Start(id, first, anchor)
}

// load takes in what the store has: a finalized block, and those after it.
func (c *Chain) load(summaries []store.Summary) error {
	first := summaries[0]
	c.tree = forkchoice.New(first.Slot, first.Root, first.Parent)
	c.blocks[first.Root] = &block{Summary: first, onHead: true}
	c.head, c.safe = first.Root, first.Root
	c.justified = types.Checkpoint{Root: first.Root, Slot: first.Slot}
	c.finalized = c.justified
	for _, b := range summaries[1:] {
		if err := c.insert(b); err != nil {
			return fmt.Errorf("block %x of the store: %w", b.Root, err)
		}
		content, err := c.store.Block(b.Root)
		if err != nil || content == nil {
			return errors.Join(err, fmt.Errorf("the store lacks block %x", b.Root))
		}
		if err := countVotes(&c.known, content); err != nil {
			return err
		}
	}
	return c.updateHead()
}

// insert adds a block to fork choice.
func (c *Chain) insert(b store.Summary) error {
	if err := c.tree.Add(b.Slot, b.Root, b.Parent); err != nil {
		return err
	}
	if c.blocks[b.Root] == nil {
		c.blocks[b.Root] = &block{Summary: b}
	}
	if b.Justified.Slot > c.justified.Slot {
		c.justified = b.Justified
	}
	return nil
}

// from returns where fork choice starts.
func (c *Chain) from() types.Root {
	if c.tree.Has(c.justified.Root) {
		return c.justified.Root
	}
	// It is on a branch that finality left behind, which takes a third of the validators to break the rules.
	return c.tree.Blocks()[0].Root
}

// updateHead runs fork choice, and takes over what its head finalized.
func (c *Chain) updateHead() error {
	head := c.tree.Head(c.from(), c.known.heads(), 0)

	// Move onHead over, from where the two chains part.
	var added []*block
	b := c.blocks[head]
	for ; !b.onHead; b = c.blocks[b.Parent] {
		added = append(added, b)
	}
	for old := c.blocks[c.head]; old != b; old = c.blocks[old.Parent] {
		old.onHead = false
	}
	for _, b := range added {
		b.onHead = true
	}
	c.head = head

	// A chain that did not start at genesis may name a finalized block from before.
	finalized := c.blocks[head].Finalized
	if _, ok, err := c.slotOf(finalized.Root); err != nil || !ok || finalized == c.finalized {
		return err
	}
	c.finalized = finalized
	return c.finalize()
}

// finalize drops what finality has settled.
func (c *Chain) finalize() error {
	c.signatures.prune(c.settled)
	c.fresh.prune(c.settled)
	c.known.prune(c.settled)

	first := c.tree.Blocks()[0]
	last := c.blocks[c.finalized.Root]
	for last != nil && last.Slot+settleSlots > c.finalized.Slot {
		last = c.blocks[last.Parent]
	}
	if last == nil || last.Root == first.Root {
		return nil
	}
	var passed []store.Summary
	for b := last; b.Root != first.Root; b = c.blocks[b.Parent] {
		passed = append(passed, b.Summary)
	}
	slices.Reverse(passed)
	var left []store.Summary
	for _, b := range c.tree.Prune(last.Root) {
		if !c.blocks[b.Root].onHead {
			left = append(left, c.blocks[b.Root].Summary)
		}
		delete(c.blocks, b.Root)
	}
	if !c.tree.Has(c.safe) {
		c.safe = last.Root
	}
	if err := c.store.Finalize(passed, left); err != nil {
		return err
	}
	if last.Slot <= proofSlots {
		return nil
	}
	return c.store.PruneProofs(last.Slot - proofSlots)
}

// settled reports whether votes for data can no longer justify or finalize anything.
func (c *Chain) settled(data *types.AttestationData) bool {
	if data.Target.Slot <= c.finalized.Slot {
		return true
	}
	after, err := c.isAncestor(c.finalized, data.Target.Root)
	return err == nil && !after
}

const (
	// settleSlots is how long the chain keeps the branches that finality left behind. Validators who missed
	// the votes for it may justify a block of another branch, which the head then has to go to.
	settleSlots = 128
	// proofSlots is how long peers may ask for a finalized block. Without its proof they cannot have it.
	proofSlots = 21600
)

// slotOf returns the slot of a block, and whether the chain has it.
func (c *Chain) slotOf(root types.Root) (types.Slot, bool, error) {
	if b := c.blocks[root]; b != nil {
		return b.Slot, true, nil
	}
	return c.store.Slot(root)
}

// isAncestor reports whether the block of a, which the chain has, is root or an ancestor of it.
func (c *Chain) isAncestor(a types.Checkpoint, root types.Root) (bool, error) {
	other := c.blocks[a.Root]
	for b := c.blocks[root]; b != nil; b = c.blocks[b.Parent] {
		switch {
		case b.Slot <= a.Slot:
			return b.Root == a.Root, nil
		case b.onHead && other != nil:
			return other.onHead, nil
		}
	}
	// Before the first block of the tree there is one chain.
	finalized, _, err := c.store.Finalized(a.Slot)
	return finalized == a.Root, err
}
