package importer

import (
	"cmp"
	"maps"
	"slices"
	"sync"

	bits "github.com/geanlabs/gean/internal/transition"
	"github.com/geanlabs/gean/internal/types"
	hezetypes "github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
)

// maxValidatorLists is how many lists of validators the states held may have in all, besides those that others are told
// by. A state has its parent's unless its block changed a validator, and on a large network each takes as much memory as
// all else of ten states. One operator that leaves with many validators has all blocks for hours change some.
const maxValidatorLists = 4

// maxChanges is how many validators may differ from the list that a state's are told by, before a newer list serves. On a
// small network it is half of them.
const maxChanges = 1 << 14

// heldStates holds states by their blocks. The oldest have only what differs of their validators, if there would be too
// many lists of them. It takes a copy of one list to get such a state, where to rebuild it takes many blocks.
type heldStates struct {
	whole  map[types.Root]*versioned.State
	packed map[types.Root]*packedState
	// Those packed last are told by these.
	heze []hezetypes.Validator
	izar []izar.Validator
}

func newHeldStates(states map[types.Root]*versioned.State) *heldStates {
	return &heldStates{whole: states, packed: map[types.Root]*packedState{}}
}

// packedState is a state without its validators, and how to get those.
type packedState struct {
	rest *versioned.State
	heze listChanges[hezetypes.Validator]
	izar listChanges[izar.Validator]
}

// listChanges is a list, told by another.
type listChanges[T comparable] struct {
	base   []T
	length int
	// changed has the elements that differ from those of base, or are past its end.
	changed map[int]T
}

func (h *heldStates) put(root types.Root, s *versioned.State) { h.whole[root] = s }

func (h *heldStates) remove(root types.Root) {
	delete(h.whole, root)
	delete(h.packed, root)
}

// bySlot has the slot of each state's block.
func (h *heldStates) bySlot() map[types.Root]types.Slot {
	slots := map[types.Root]types.Slot{}
	for root, p := range h.packed {
		slots[root] = p.rest.Slot()
	}
	for root, s := range h.whole {
		slots[root] = s.Slot()
	}
	return slots
}

// get returns a state, or nil if it is not held.
func (h *heldStates) get(root types.Root) *versioned.State {
	if s := h.whole[root]; s != nil {
		return s
	}
	p := h.packed[root]
	if p == nil {
		return nil
	}
	s := p.unpack()
	h.whole[root] = s
	h.limit(root)
	return s
}

// limit packs the oldest states until the others have few enough lists of validators. That of one block stays whole.
func (h *heldStates) limit(keep types.Root) {
	lists := map[any]bool{}
	if s := h.whole[keep]; s != nil {
		lists[s.ValidatorList()] = true
	}
	newestFirst := slices.SortedFunc(maps.Keys(h.whole), func(a, b types.Root) int {
		return cmp.Compare(h.whole[b].Slot(), h.whole[a].Slot())
	})
	for _, root := range newestFirst {
		list := h.whole[root].ValidatorList()
		if lists[list] || len(lists) < maxValidatorLists {
			lists[list] = true
			continue
		}
		if h.packed[root] == nil {
			h.packed[root] = h.pack(h.whole[root])
		}
		delete(h.whole, root)
	}
}

func (h *heldStates) pack(s *versioned.State) *packedState {
	p := &packedState{rest: new(versioned.State)}
	switch {
	case s.Fulu != nil:
		rest := *s.Fulu
		p.heze, rest.Validators, p.rest.Fulu = changesOf(&h.heze, rest.Validators), nil, &rest
	case s.Gloas != nil:
		rest := *s.Gloas
		p.heze, rest.Validators, p.rest.Gloas = changesOf(&h.heze, rest.Validators), nil, &rest
	case s.Heze != nil:
		rest := *s.Heze
		p.heze, rest.Validators, p.rest.Heze = changesOf(&h.heze, rest.Validators), nil, &rest
	default:
		rest := *s.Izar
		p.izar, rest.Validators, p.rest.Izar = changesOf(&h.izar, rest.Validators), nil, &rest
	}
	return p
}

func (p *packedState) unpack() *versioned.State {
	switch {
	case p.rest.Fulu != nil:
		s := *p.rest.Fulu
		s.Validators = p.heze.list()
		return &versioned.State{Fulu: &s}
	case p.rest.Gloas != nil:
		s := *p.rest.Gloas
		s.Validators = p.heze.list()
		return &versioned.State{Gloas: &s}
	case p.rest.Heze != nil:
		s := *p.rest.Heze
		s.Validators = p.heze.list()
		return &versioned.State{Heze: &s}
	}
	s := *p.rest.Izar
	s.Validators = p.izar.list()
	return &versioned.State{Izar: &s}
}

// changesOf tells a list by the last base, or makes it the base if it differs too much from that.
func changesOf[T comparable](base *[]T, list []T) listChanges[T] {
	if c, ok := compare(*base, list); ok {
		return c
	}
	*base = list
	return listChanges[T]{base: list, length: len(list)}
}

// compare returns false if too many elements differ.
func compare[T comparable](base, list []T) (listChanges[T], bool) {
	c := listChanges[T]{base: base, length: len(list), changed: map[int]T{}}
	most := min(maxChanges, len(base)/2)
	if len(list) > len(base)+most {
		return c, false
	}
	both := min(len(base), len(list))
	var mu sync.Mutex
	bits.InParts(both, func(start, end int) {
		changed := map[int]T{}
		for i := start; i < end && len(changed) <= most; i++ {
			if base[i] != list[i] {
				changed[i] = list[i]
			}
		}
		mu.Lock()
		defer mu.Unlock()
		maps.Copy(c.changed, changed)
	})
	for i := both; i < len(list); i++ {
		c.changed[i] = list[i]
	}
	return c, len(c.changed) <= most
}

func (c *listChanges[T]) list() []T {
	if len(c.changed) == 0 && c.length == len(c.base) {
		return c.base
	}
	list := make([]T, c.length)
	copy(list, c.base)
	for i, element := range c.changed {
		list[i] = element
	}
	return list
}
