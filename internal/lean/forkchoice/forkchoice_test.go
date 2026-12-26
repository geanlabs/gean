package forkchoice

import (
	"bytes"
	"errors"
	"math/rand/v2"
	"testing"

	"github.com/geanlabs/gean/internal/lean/types"
)

// specHead is leanSpec's compute_lmd_ghost_head, written as the spec has it.
func specHead(blocks []Block, from types.Root, votes []types.Root, threshold int) types.Root {
	byRoot := make(map[types.Root]Block)
	for _, b := range blocks {
		byRoot[b.Root] = b
	}
	weights := make(map[types.Root]int)
	for _, root := range votes {
		for b, ok := byRoot[root]; ok && b.Slot > byRoot[from].Slot; b, ok = byRoot[b.ParentRoot] {
			weights[b.Root]++
		}
	}
	for head := from; ; {
		var best types.Root
		for _, b := range blocks {
			if b.ParentRoot != head || weights[b.Root] < threshold {
				continue
			}
			if w, top := weights[b.Root], weights[best]; best == (types.Root{}) || w > top || w == top && bytes.Compare(b.Root[:], best[:]) > 0 {
				best = b.Root
			}
		}
		if best == (types.Root{}) {
			return head
		}
		head = best
	}
}

func TestHeadMatchesSpec(t *testing.T) {
	for seed := range uint64(3000) {
		r := rand.New(rand.NewPCG(seed, 0))
		newRoot := func() (root types.Root) {
			root[0], root[31] = byte(1+r.IntN(255)), byte(r.IntN(256))
			return root
		}
		tree := New(5, newRoot(), types.Root{})
		for range r.IntN(25) {
			parent := tree.Blocks()[r.IntN(len(tree.Blocks()))]
			if err := tree.Add(parent.Slot+1+types.Slot(r.IntN(3)), newRoot(), parent.Root); err != nil {
				t.Fatal(err)
			}
		}
		check := func() {
			blocks := tree.Blocks()
			votes := make([]types.Root, r.IntN(12))
			for i := range votes {
				votes[i] = blocks[r.IntN(len(blocks))].Root
				if r.IntN(8) == 0 {
					votes[i] = types.Root{0, 1} // not in the tree
				}
			}
			from, threshold := blocks[r.IntN(len(blocks))].Root, r.IntN(5)
			if got, want := tree.Head(from, votes, threshold), specHead(blocks, from, votes, threshold); got != want {
				t.Fatalf("seed %d: head %x, the spec has %x", seed, got, want)
			}
		}
		check()

		before := tree.Blocks()
		first := before[r.IntN(len(before))]
		dropped := tree.Prune(first.Root)
		if len(dropped)+len(tree.Blocks()) != len(before) {
			t.Fatalf("seed %d: %d blocks became %d and %d", seed, len(before), len(dropped), len(tree.Blocks()))
		}
		for _, b := range before {
			at := b
			for at.Root != first.Root && at.parent >= 0 {
				at = before[at.parent]
			}
			if tree.Has(b.Root) != (at.Root == first.Root) {
				t.Fatalf("seed %d: pruning to %x kept %x wrongly", seed, first.Root, b.Root)
			}
		}
		check()
	}
}

func TestAdd(t *testing.T) {
	a, b, c := types.Root{1}, types.Root{2}, types.Root{3}
	tree := New(3, a, types.Root{})
	for _, test := range []struct {
		slot         types.Slot
		root, parent types.Root
		want         error
	}{
		{4, b, a, nil},
		{4, b, a, nil}, // again
		{5, c, types.Root{9}, ErrUnknownParent},
		{4, c, b, ErrNotAfter},
	} {
		if err := tree.Add(test.slot, test.root, test.parent); !errors.Is(err, test.want) {
			t.Errorf("block %x at %d: %v", test.root[:1], test.slot, err)
		}
	}
	if n := len(tree.Blocks()); n != 2 {
		t.Errorf("%d blocks", n)
	}
	if head := tree.Head(types.Root{9}, nil, 0); head != (types.Root{9}) {
		t.Errorf("head from an unknown block: %x", head)
	}
}
