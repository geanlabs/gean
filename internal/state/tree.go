package state

import (
	"math/bits"
	"slices"

	"github.com/pk910/hashtree-bindings"

	"github.com/geanlabs/gean/internal/types"
)

// zeroHashes holds the root of an empty tree of each depth.
var zeroHashes = func() (zero [64][32]byte) {
	for depth := range len(zero) - 1 {
		hashPairs(zero[depth+1:depth+2], [][32]byte{zero[depth], zero[depth]})
	}
	return zero
}()

// hashPairs writes the hash of each pair of chunks to dst.
func hashPairs(dst, chunks [][32]byte) {
	if err := hashtree.Hash(dst, chunks); err != nil {
		panic(err) // the lengths do not match, which is a bug here
	}
}

// tree is a binary Merkle tree of fixed depth that keeps every node, so a changed chunk rehashes
// only the nodes above it. Chunks past the last are zero.
type tree struct {
	// layers holds the chunks first and the root last.
	layers [][][32]byte
}

func newTree(depth int) *tree { return &tree{layers: make([][][32]byte, depth+1)} }

// update sets the tree to count chunks, of which the ones at changed, in ascending order, are read
// from chunk. It must list every chunk that differs from the last update, new ones included.
func (t *tree) update(count int, changed []int, chunk func(i int) [32]byte) {
	leaves := resize(t.layers[0], count)
	for _, i := range changed {
		leaves[i] = chunk(i)
	}
	shrunk := count < len(t.layers[0])
	t.layers[0] = leaves
	if shrunk && count > 0 {
		// The last node of each layer covers what was cut off.
		if len(changed) == 0 || changed[len(changed)-1] != count-1 {
			changed = append(slices.Clone(changed), count-1)
		}
	}
	var pairs, hashes [][32]byte
	for depth := range len(t.layers) - 1 {
		below := t.layers[depth]
		above := resize(t.layers[depth+1], (len(below)+1)/2)
		parents := make([]int, 0, len(changed))
		pairs = pairs[:0]
		for _, i := range changed {
			parent := i / 2
			if len(parents) > 0 && parents[len(parents)-1] == parent {
				continue
			}
			parents = append(parents, parent)
			right := zeroHashes[depth]
			if 2*parent+1 < len(below) {
				right = below[2*parent+1]
			}
			pairs = append(pairs, below[2*parent], right)
		}
		hashes = resize(hashes, len(parents))
		if len(parents) > 0 {
			hashPairs(hashes, pairs)
		}
		for n, parent := range parents {
			above[parent] = hashes[n]
		}
		t.layers[depth+1] = above
		changed = parents
	}
}

func (t *tree) root() [32]byte {
	depth := len(t.layers) - 1
	if len(t.layers[depth]) == 0 {
		return zeroHashes[depth]
	}
	return t.layers[depth][0]
}

// branch returns the siblings of the nodes from chunk i up to the root, the lowest first.
func (t *tree) branch(i int) []types.Root {
	var branch []types.Root
	for depth, layer := range t.layers[:len(t.layers)-1] {
		sibling := zeroHashes[depth]
		if i^1 < len(layer) {
			sibling = layer[i^1]
		}
		branch = append(branch, sibling)
		i /= 2
	}
	return branch
}

// resize returns s with n elements, keeping the ones it has.
func resize[T any](s []T, n int) []T {
	if n <= len(s) {
		return s[:n]
	}
	return append(s, make([]T, n-len(s))...)
}

// progressiveTree is a progressive Merkle tree: binary trees of 1, 4, 16 and so on chunks, each
// paired with the rest.
type progressiveTree struct{ parts []*tree }

func (p *progressiveTree) update(count int, changed []int, chunk func(i int) [32]byte) {
	start, used := 0, 0
	for ; start < count; used++ {
		if used == len(p.parts) {
			p.parts = append(p.parts, newTree(2*used))
		}
		size := 1 << (2 * used)
		n, _ := slices.BinarySearch(changed, start+size)
		local := make([]int, n)
		for i := range local {
			local[i] = changed[i] - start
		}
		changed = changed[n:]
		p.parts[used].update(min(size, count-start), local, func(i int) [32]byte { return chunk(start + i) })
		start += size
	}
	p.parts = p.parts[:used]
}

func (p *progressiveTree) root() [32]byte { return p.rootFrom(0) }

// rootFrom returns the hash of a part and those after it.
func (p *progressiveTree) rootFrom(first int) [32]byte {
	var root [32]byte
	for _, part := range slices.Backward(p.parts[first:]) {
		root = hashPair(part.root(), root)
	}
	return root
}

// branch is that of tree, for a chunk that the tree has.
func (p *progressiveTree) branch(i int) []types.Root {
	n := 0
	for ; i >= 1<<(2*n); n++ {
		i -= 1 << (2 * n)
	}
	branch := append(p.parts[n].branch(i), p.rootFrom(n+1))
	for _, part := range slices.Backward(p.parts[:n]) {
		branch = append(branch, part.root())
	}
	return branch
}

func hashPair(a, b [32]byte) [32]byte {
	var out [1][32]byte
	hashPairs(out[:], [][32]byte{a, b})
	return out[0]
}

// depthFor returns the depth of the smallest binary tree that holds chunks.
func depthFor(chunks uint64) int {
	if chunks <= 1 {
		return 0
	}
	return bits.Len64(chunks - 1)
}
