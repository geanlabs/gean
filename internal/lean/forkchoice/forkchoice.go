// Package forkchoice picks the head of lean Ethereum's chain: from the justified block down, always
// the child that most validators' latest votes are for or below (LMD-GHOST).
package forkchoice

import (
	"bytes"
	"errors"

	"github.com/geanlabs/gean/internal/lean/types"
)

var (
	ErrUnknownParent = errors.New("parent is not in the tree")
	ErrNotAfter      = errors.New("block is not after its parent")
)

// Block is a block in the tree.
type Block struct {
	Slot       types.Slot
	Root       types.Root
	ParentRoot types.Root

	parent int // -1 for the tree's first block
}

// Tree holds the finalized block and those after it. A block comes after its parent in blocks, so
// going backwards meets each block's children before the block.
type Tree struct {
	blocks []Block
	index  map[types.Root]int
}

func New(slot types.Slot, root, parentRoot types.Root) *Tree {
	return &Tree{
		blocks: []Block{{Slot: slot, Root: root, ParentRoot: parentRoot, parent: -1}},
		index:  map[types.Root]int{root: 0},
	}
}

func (t *Tree) Has(root types.Root) bool {
	_, ok := t.index[root]
	return ok
}

// Add adds a block. One that the tree has already changes nothing.
func (t *Tree) Add(slot types.Slot, root, parentRoot types.Root) error {
	if t.Has(root) {
		return nil
	}
	parent, ok := t.index[parentRoot]
	if !ok {
		return ErrUnknownParent
	}
	if slot <= t.blocks[parent].Slot {
		return ErrNotAfter
	}
	t.index[root] = len(t.blocks)
	t.blocks = append(t.blocks, Block{Slot: slot, Root: root, ParentRoot: parentRoot, parent: parent})
	return nil
}

// Head returns the head from the block from, given the head that each validator's latest vote
// names. It stops before a block with fewer than threshold votes. Votes for blocks that the tree
// does not have do not count. Without from in the tree, it is the head itself.
func (t *Tree) Head(from types.Root, votes []types.Root, threshold int) types.Root {
	head, _ := t.Weigh(from, votes, threshold)
	return head
}

// Weigh is Head, and also returns how many votes are for each block of Blocks or below it.
func (t *Tree) Weigh(from types.Root, votes []types.Root, threshold int) (types.Root, []int) {
	weights := make([]int, len(t.blocks))
	for _, root := range votes {
		if i, ok := t.index[root]; ok {
			weights[i]++
		}
	}
	best := make([]int, len(t.blocks)) // each block's best child, or 0, which is no block's child
	for i := len(t.blocks) - 1; i > 0; i-- {
		parent := t.blocks[i].parent
		weights[parent] += weights[i]
		if weights[i] >= threshold && (best[parent] == 0 || t.beats(i, best[parent], weights)) {
			best[parent] = i
		}
	}
	at, ok := t.index[from]
	if !ok {
		return from, weights
	}
	for best[at] != 0 {
		at = best[at]
	}
	return t.blocks[at].Root, weights
}

// beats reports whether block i is a better head than its sibling j: the one with more votes, or
// with the higher root when they have as many.
func (t *Tree) beats(i, j int, weights []int) bool {
	if weights[i] != weights[j] {
		return weights[i] > weights[j]
	}
	return bytes.Compare(t.blocks[i].Root[:], t.blocks[j].Root[:]) > 0
}

// Prune drops every block that is not finalized or after it, and returns them.
func (t *Tree) Prune(finalized types.Root) []Block {
	start, ok := t.index[finalized]
	if !ok || start == 0 {
		return nil
	}
	var kept, dropped []Block
	moved := make([]int, len(t.blocks)) // where each block is now, or -1 if dropped, as the finalized one's parent is
	for i, b := range t.blocks {
		if i != start && (b.parent < 0 || moved[b.parent] < 0) {
			moved[i] = -1
			dropped = append(dropped, b)
			delete(t.index, b.Root)
			continue
		}
		moved[i] = len(kept)
		b.parent = moved[b.parent]
		t.index[b.Root] = len(kept)
		kept = append(kept, b)
	}
	t.blocks = kept
	return dropped
}

// Blocks returns the tree's blocks, each after its parent. The tree does not change what it
// returned.
func (t *Tree) Blocks() []Block { return t.blocks[:len(t.blocks):len(t.blocks)] }
