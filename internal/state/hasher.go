package state

import (
	"encoding/binary"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

// Hasher computes state roots, and keeps the Merkle trees of the last state's large fields so the
// next root rehashes only what differs. It finds the differences by comparing the two states, so
// nothing that changes a state has to report it, and any state may follow any other: states of one
// chain are only the fastest. It is safe for concurrent use.
type Hasher struct {
	config *types.Config

	mu     sync.Mutex
	fields []fieldRoot
	active [32]byte // the container's active fields, one bit for each index it uses
}

// fieldRoot returns the root of one field of a state.
type fieldRoot func(s *izar.BeaconState) ([32]byte, error)

// NewHasher returns a hasher for the config's preset.
func NewHasher(c *types.Config) *Hasher {
	large := map[string]fieldRoot{
		"BlockRoots":  vector(func(s *izar.BeaconState) []types.Root { return s.BlockRoots }, c.SlotsPerHistoricalRoot, 1, rootChunk),
		"StateRoots":  vector(func(s *izar.BeaconState) []types.Root { return s.StateRoots }, c.SlotsPerHistoricalRoot, 1, rootChunk),
		"RandaoMixes": vector(func(s *izar.BeaconState) [][32]byte { return s.RandaoMixes }, c.EpochsPerHistoricalVector, 1, mixChunk),
		"Slashings":   vector(func(s *izar.BeaconState) []types.Gwei { return s.Slashings }, c.EpochsPerSlashingsVector, 4, uint64Chunk),

		"Balances":         list(func(s *izar.BeaconState) []types.Gwei { return s.Balances }, 4, uint64Chunk),
		"InactivityScores": list(func(s *izar.BeaconState) []uint64 { return s.InactivityScores }, 4, uint64Chunk),
		"PreviousEpochParticipation": list(func(s *izar.BeaconState) []types.ParticipationFlags {
			return s.PreviousEpochParticipation
		}, 32, byteChunk),
		"CurrentEpochParticipation": list(func(s *izar.BeaconState) []types.ParticipationFlags {
			return s.CurrentEpochParticipation
		}, 32, byteChunk),

		"Validators":      list(func(s *izar.BeaconState) []izar.Validator { return s.Validators }, 1, elementRoot[izar.Validator](c)),
		"Builders":        list(func(s *izar.BeaconState) []izar.Builder { return s.Builders }, 1, elementRoot[izar.Builder](c)),
		"PendingDeposits": list(func(s *izar.BeaconState) []izar.PendingDeposit { return s.PendingDeposits }, 1, elementRoot[izar.PendingDeposit](c)),
	}
	h := &Hasher{config: c}
	state := reflect.TypeFor[izar.BeaconState]()
	for i := range state.NumField() {
		field := state.Field(i)
		index, err := strconv.Atoi(field.Tag.Get("ssz-index"))
		if err != nil {
			panic(fmt.Sprintf("BeaconState.%s has no ssz-index", field.Name))
		}
		h.active[index/8] |= 1 << (index % 8)
		for len(h.fields) < index {
			h.fields = append(h.fields, nil)
		}
		root, ok := large[field.Name]
		if !ok {
			root = whole(c, field, i)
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
func (h *Hasher) Root(s *izar.BeaconState) (types.Root, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	roots := make([][32]byte, len(h.fields))
	for i, field := range h.fields {
		// An index of no field is a zero chunk.
		if field == nil {
			continue
		}
		var err error
		if roots[i], err = field(s); err != nil {
			return types.Root{}, err
		}
	}
	var container progressiveTree
	container.update(len(roots), upTo(len(roots)), func(i int) [32]byte { return roots[i] })
	return hashPair(container.root(), h.active), nil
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
}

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
	chunks := map[int][32]byte{}
	for i := range count {
		if slices.Equal(part(elements, i), part(d.last, i)) {
			continue
		}
		c, err := chunk(part(elements, i))
		if err != nil {
			return [32]byte{}, err
		}
		changed = append(changed, i)
		chunks[i] = c
	}
	d.tree.update(count, changed, func(i int) [32]byte { return chunks[i] })
	d.last = resize(d.last, len(elements))
	for _, i := range changed {
		copy(part(d.last, i), part(elements, i))
	}
	return d.tree.root(), nil
}

// vector returns the root of a field of fixed length.
func vector[T comparable](get func(*izar.BeaconState) []T, length uint64, perChunk uint8, chunk chunkFunc[T]) fieldRoot {
	d := differ[T]{tree: newTree(depthFor((length + uint64(perChunk) - 1) / uint64(perChunk)))}
	return func(s *izar.BeaconState) ([32]byte, error) {
		elements := get(s)
		if uint64(len(elements)) != length {
			return [32]byte{}, fmt.Errorf("state vector of %d elements, want %d", len(elements), length)
		}
		return d.root(elements, int(perChunk), chunk)
	}
}

// list returns the root of a progressive list, which mixes in its length.
func list[T comparable](get func(*izar.BeaconState) []T, perChunk int, chunk chunkFunc[T]) fieldRoot {
	d := differ[T]{tree: &progressiveTree{}}
	return func(s *izar.BeaconState) ([32]byte, error) {
		root, err := d.root(get(s), perChunk, chunk)
		if err != nil {
			return root, err
		}
		var length [32]byte
		binary.LittleEndian.PutUint64(length[:], uint64(len(get(s))))
		return hashPair(root, length), nil
	}
}

// whole returns the root of a field that is hashed afresh each time. The field's own tags say how, in
// a container of that field alone: a container of one field has its field's root.
func whole(c *types.Config, field reflect.StructField, index int) fieldRoot {
	field.Tag = reflect.StructTag(strings.Replace(string(field.Tag),
		`ssz-index:"`+field.Tag.Get("ssz-index")+`"`, "", 1))
	field.Offset, field.Index = 0, nil
	container := reflect.StructOf([]reflect.StructField{field})
	return func(s *izar.BeaconState) ([32]byte, error) {
		v := reflect.New(container)
		v.Elem().Field(0).Set(reflect.ValueOf(s).Elem().Field(index))
		return c.SSZ().HashTreeRoot(v.Interface())
	}
}
