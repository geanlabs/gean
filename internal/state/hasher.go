package state

import (
	"encoding/binary"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/sync/errgroup"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/fulu"
	"github.com/geanlabs/gean/internal/types/gloas"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
)

type (
	// Hasher is for states of Izar.
	Hasher = hasher[izar.BeaconState]
	// HezeHasher is for states of Heze.
	HezeHasher = hasher[heze.BeaconState]
	// GloasHasher is for states of Gloas.
	GloasHasher = hasher[gloas.BeaconState]
	// FuluHasher is for states of Fulu.
	FuluHasher = hasher[fulu.BeaconState]
)

// hasher computes the roots of a fork's states, and keeps the Merkle trees of the last state's large
// fields so the next root rehashes only what differs. It finds the differences by comparing the two
// states, so nothing that changes a state has to report it, and any state may follow any other: states
// of one chain are only the fastest. It is safe for concurrent use.
type hasher[S any] struct {
	config *types.Config

	trees  *trees
	fields []fieldRoot[S]
	// active has one bit for each index that a progressive container uses. The state of Fulu is a plain one.
	active      [32]byte
	progressive bool
}

// trees holds the differ of each large field by the field's name and its elements' type. Hashers of several forks that
// have the same trees keep a field in one tree, if its type is the same in those forks.
type trees struct {
	mu      sync.Mutex
	differs map[treeKey]any
}

type treeKey struct {
	field   string
	element reflect.Type
	limit   uint64 // of a list that is not progressive
}

// differOf returns the differ of a field, which has an empty tree from newTree if no hasher asked for it before.
func differOf[T comparable](t *trees, field string, limit uint64, newTree func() merkleTree) *differ[T] {
	key := treeKey{field, reflect.TypeFor[T](), limit}
	if d, ok := t.differs[key]; ok {
		return d.(*differ[T])
	}
	d := &differ[T]{tree: newTree()}
	t.differs[key] = d
	return d
}

// Hashers has a hasher for each fork. They share the trees of the fields that the forks have in common, so the first
// root after a fork is not hashed from nothing.
type Hashers struct {
	Fulu  *FuluHasher
	Gloas *GloasHasher
	Heze  *HezeHasher
	Izar  *Hasher
}

// NewHashers returns hashers for the config's preset.
func NewHashers(c *types.Config) *Hashers {
	t := &trees{differs: map[treeKey]any{}}
	h := &Hashers{Fulu: newFuluHasher(c, t), Gloas: newGloasHasher(c, t), Heze: newHezeHasher(c, t), Izar: newIzarHasher(c, t)}
	// A fork's own trees go when its hasher does.
	t.differs = nil
	return h
}

// fieldRoot returns the root of one field of a state.
type fieldRoot[S any] func(s *S) ([32]byte, error)

// NewHasher returns a hasher for the config's preset.
func NewHasher(c *types.Config) *Hasher { return NewHashers(c).Izar }

// NewHezeHasher returns a hasher for the config's preset.
func NewHezeHasher(c *types.Config) *HezeHasher { return NewHashers(c).Heze }

// NewGloasHasher returns a hasher for the config's preset.
func NewGloasHasher(c *types.Config) *GloasHasher { return NewHashers(c).Gloas }

// NewFuluHasher returns a hasher for the config's preset.
func NewFuluHasher(c *types.Config) *FuluHasher { return NewHashers(c).Fulu }

func newIzarHasher(c *types.Config, t *trees) *Hasher {
	return newHasher(c, t, map[string]fieldRoot[izar.BeaconState]{
		"Validators": list[izar.BeaconState](t, "Validators", 1, elementRoot[izar.Validator](c)),
		"Builders":   list[izar.BeaconState](t, "Builders", 1, elementRoot[izar.Builder](c)),
	})
}

func newHezeHasher(c *types.Config, t *trees) *HezeHasher {
	return newHasher(c, t, map[string]fieldRoot[heze.BeaconState]{
		"Validators": list[heze.BeaconState](t, "Validators", 1, elementRoot[heze.Validator](c)),
		"Builders":   list[heze.BeaconState](t, "Builders", 1, elementRoot[heze.Builder](c)),
		"ValidatorPQRegistrations": list[heze.BeaconState](t, "ValidatorPQRegistrations", 1,
			elementRoot[heze.ValidatorPQRegistration](c)),
	})
}

func newGloasHasher(c *types.Config, t *trees) *GloasHasher {
	return newHasher(c, t, map[string]fieldRoot[gloas.BeaconState]{
		"Validators": list[gloas.BeaconState](t, "Validators", 1, elementRoot[heze.Validator](c)),
		"Builders":   list[gloas.BeaconState](t, "Builders", 1, elementRoot[heze.Builder](c)),
	})
}

func newFuluHasher(c *types.Config, t *trees) *FuluHasher {
	return newHasher(c, t, map[string]fieldRoot[fulu.BeaconState]{
		"Validators": list[fulu.BeaconState](t, "Validators", 1, elementRoot[heze.Validator](c)),
	})
}

// get returns the function that reads a state's field, by its name.
func get[S, T any](name string) func(*S) []T {
	field, ok := reflect.TypeFor[S]().FieldByName(name)
	if !ok {
		panic("BeaconState has no " + name)
	}
	return func(s *S) []T { return *reflect.ValueOf(s).Elem().FieldByIndex(field.Index).Addr().Interface().(*[]T) }
}

// newHasher takes the large fields whose type depends on the fork.
func newHasher[S any](c *types.Config, t *trees, large map[string]fieldRoot[S]) *hasher[S] {
	maps.Copy(large, map[string]fieldRoot[S]{
		"BlockRoots":  vector[S, types.Root](t, "BlockRoots", c.SlotsPerHistoricalRoot, 1, rootChunk),
		"StateRoots":  vector[S, types.Root](t, "StateRoots", c.SlotsPerHistoricalRoot, 1, rootChunk),
		"RandaoMixes": vector[S, [32]byte](t, "RandaoMixes", c.EpochsPerHistoricalVector, 1, mixChunk),
		"Slashings":   vector[S, types.Gwei](t, "Slashings", c.EpochsPerSlashingsVector, 4, uint64Chunk),

		"Balances":                   list[S, types.Gwei](t, "Balances", 4, uint64Chunk),
		"InactivityScores":           list[S, uint64](t, "InactivityScores", 4, uint64Chunk),
		"PreviousEpochParticipation": list[S, types.ParticipationFlags](t, "PreviousEpochParticipation", 32, byteChunk),
		"CurrentEpochParticipation":  list[S, types.ParticipationFlags](t, "CurrentEpochParticipation", 32, byteChunk),
		"PendingDeposits":            list[S, izar.PendingDeposit](t, "PendingDeposits", 1, elementRoot[izar.PendingDeposit](c)),
	})
	state := reflect.TypeFor[S]()
	_, progressive := state.Field(0).Tag.Lookup("ssz-index")
	h := &hasher[S]{config: c, trees: t, progressive: progressive}
	for i := range state.NumField() {
		field := state.Field(i)
		index := i
		if progressive {
			var err error
			if index, err = strconv.Atoi(field.Tag.Get("ssz-index")); err != nil {
				panic(fmt.Sprintf("BeaconState.%s has no ssz-index", field.Name))
			}
		}
		h.active[index/8] |= 1 << (index % 8)
		for len(h.fields) < index {
			h.fields = append(h.fields, nil)
		}
		root, ok := large[field.Name]
		if !ok {
			root = whole[S](c, field, i)
		}
		h.fields = append(h.fields, root)
		delete(large, field.Name)
	}
	if len(large) > 0 {
		panic("a large field is not in BeaconState")
	}
	return h
}

// Root returns the state's hash tree root.
func (h *hasher[S]) Root(s *S) (types.Root, error) {
	fields, err := h.container(s)
	if err != nil {
		return types.Root{}, err
	}
	return h.mixIn(fields.root()), nil
}

// mixIn returns the root of a state, given that of its fields.
func (h *hasher[S]) mixIn(fields [32]byte) types.Root {
	if h.progressive {
		return hashPair(fields, h.active)
	}
	return fields
}

// Branches returns the state's hash tree root, and for each index of a field the hashes that lead to it from the field's
// root, the lowest first.
func (h *hasher[S]) Branches(s *S, indices ...int) (types.Root, [][]types.Root, error) {
	fields, err := h.container(s)
	if err != nil {
		return types.Root{}, nil, err
	}
	branches := make([][]types.Root, len(indices))
	for n, index := range indices {
		if branches[n] = fields.branch(index); h.progressive {
			branches[n] = append(branches[n], h.active)
		}
	}
	return h.mixIn(fields.root()), branches, nil
}

// container returns the tree of the roots of a state's fields.
func (h *hasher[S]) container(s *S) (merkleTree, error) {
	h.trees.mu.Lock()
	defer h.trees.mu.Unlock()
	roots := make([][32]byte, len(h.fields))
	for i, field := range h.fields {
		// An index of no field is a zero chunk.
		if field == nil {
			continue
		}
		var err error
		if roots[i], err = field(s); err != nil {
			return nil, err
		}
	}
	container := newListTree(0)
	if !h.progressive {
		container = newTree(depthFor(uint64(len(roots))))
	}
	container.update(len(roots), upTo(len(roots)), func(i int) [32]byte { return roots[i] })
	return container, nil
}

func upTo(n int) []int {
	all := make([]int, n)
	for i := range all {
		all[i] = i
	}
	return all
}

// chunkFunc returns the chunk that holds elements, which may be fewer than fill it.
type chunkFunc[T any] func(elements []T) ([32]byte, error)

func rootChunk(e []types.Root) ([32]byte, error) { return e[0], nil }

func mixChunk(e [][32]byte) ([32]byte, error) { return e[0], nil }

func uint64Chunk[T ~uint64](elements []T) (chunk [32]byte, err error) {
	for i, e := range elements {
		binary.LittleEndian.PutUint64(chunk[8*i:], uint64(e))
	}
	return chunk, nil
}

func byteChunk[T ~uint8](elements []T) (chunk [32]byte, err error) {
	for i, e := range elements {
		chunk[i] = byte(e)
	}
	return chunk, nil
}

func elementRoot[T any](c *types.Config) chunkFunc[T] {
	return func(e []T) ([32]byte, error) { return c.SSZ().HashTreeRoot(&e[0]) }
}

// merkleTree is what vector and list differ in.
type merkleTree interface {
	update(count int, changed []int, chunk func(i int) [32]byte)
	root() [32]byte
	// branch returns the hashes that lead from a chunk to the root, the lowest first.
	branch(i int) []types.Root
}

// newListTree returns the tree of a list with room for chunks, or of a progressive one if that is 0.
func newListTree(chunks uint64) merkleTree {
	if chunks == 0 {
		return &progressiveTree{}
	}
	return newTree(depthFor(chunks))
}

// chunksPerTask is how many changed chunks one goroutine hashes. After most blocks that is all of them.
const chunksPerTask = 4096

// differ keeps a field's last elements beside their tree.
type differ[T comparable] struct {
	last []T
	tree merkleTree
}

// root brings the tree up to elements, perChunk of which share a chunk.
func (d *differ[T]) root(elements []T, perChunk int, chunk chunkFunc[T]) ([32]byte, error) {
	count := (len(elements) + perChunk - 1) / perChunk
	part := func(of []T, i int) []T {
		return of[min(i*perChunk, len(of)):min((i+1)*perChunk, len(of))]
	}
	var changed []int
	for i := range count {
		if !slices.Equal(part(elements, i), part(d.last, i)) {
			changed = append(changed, i)
		}
	}
	chunks := make([][32]byte, len(changed))
	var group errgroup.Group
	for start := 0; start < len(changed); start += chunksPerTask {
		group.Go(func() (err error) {
			for n := start; n < min(start+chunksPerTask, len(changed)) && err == nil; n++ {
				chunks[n], err = chunk(part(elements, changed[n]))
			}
			return err
		})
	}
	if err := group.Wait(); err != nil {
		return [32]byte{}, err
	}
	d.tree.update(count, changed, func(i int) [32]byte {
		n, _ := slices.BinarySearch(changed, i)
		return chunks[n]
	})
	d.last = resize(d.last, len(elements))
	for _, i := range changed {
		copy(part(d.last, i), part(elements, i))
	}
	return d.tree.root(), nil
}

// vector returns the root of a field of fixed length.
func vector[S any, T comparable](t *trees, field string, length uint64, perChunk uint8, chunk chunkFunc[T]) fieldRoot[S] {
	get := get[S, T](field)
	d := differOf[T](t, field, 0, func() merkleTree { return newTree(depthFor((length + uint64(perChunk) - 1) / uint64(perChunk))) })
	return func(s *S) ([32]byte, error) {
		elements := get(s)
		if uint64(len(elements)) != length {
			return [32]byte{}, fmt.Errorf("state vector of %d elements, want %d", len(elements), length)
		}
		return d.root(elements, int(perChunk), chunk)
	}
}

// list returns the root of a list, which mixes in its length. The field's own tags say if it is progressive, and else
// what its limit is, which is the same in both presets.
func list[S any, T comparable](t *trees, field string, perChunk int, chunk chunkFunc[T]) fieldRoot[S] {
	get := get[S, T](field)
	limit := listLimit(reflect.TypeFor[S](), field)
	chunks := (limit + uint64(perChunk) - 1) / uint64(perChunk) //nolint:gosec // perChunk is at most 32
	d := differOf[T](t, field, limit, func() merkleTree { return newListTree(chunks) })
	return func(s *S) ([32]byte, error) {
		root, err := d.root(get(s), perChunk, chunk)
		if err != nil {
			return root, err
		}
		var length [32]byte
		binary.LittleEndian.PutUint64(length[:], uint64(len(get(s))))
		return hashPair(root, length), nil
	}
}

// listLimit returns the limit of a state's list, or 0 if the list is progressive.
func listLimit(state reflect.Type, name string) uint64 {
	field, _ := state.FieldByName(name)
	if field.Tag.Get("ssz-type") == "progressive-list" {
		return 0
	}
	limit, err := strconv.ParseUint(field.Tag.Get("ssz-max"), 10, 64)
	if err != nil {
		panic(fmt.Sprintf("BeaconState.%s has no limit", name))
	}
	return limit
}

// whole returns the root of a field that is hashed afresh each time. The field's own tags say how, in
// a container of that field alone: a container of one field has its field's root.
func whole[S any](c *types.Config, field reflect.StructField, index int) fieldRoot[S] {
	field.Tag = reflect.StructTag(strings.Replace(string(field.Tag),
		`ssz-index:"`+field.Tag.Get("ssz-index")+`"`, "", 1))
	field.Offset, field.Index = 0, nil
	container := reflect.StructOf([]reflect.StructField{field})
	return func(s *S) ([32]byte, error) {
		v := reflect.New(container)
		v.Elem().Field(0).Set(reflect.ValueOf(s).Elem().Field(index))
		return c.SSZ().HashTreeRoot(v.Interface())
	}
}
