// Package store keeps the chain on disk: blocks, their payload envelopes and data columns, and the
// states that the rest can be rebuilt from.
//
// Each write is one atomic batch, and a crash loses the last of them at most, so what is on disk is
// always the chain as it was at some moment.
package store

import (
	"encoding/binary"
	"errors"
	"fmt"
	"iter"

	"github.com/geanlabs/gean/internal/core/storage"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

// Slots are big endian in keys, so that these are in slot order.
const (
	// blocks and envelopes have a slot and an encoded container by block root.
	blocks    storage.Table = "blocks"
	envelopes storage.Table = "envelopes"
	// columns has sidecars by slot, block root and column index.
	columns storage.Table = "columns"
	// chain has an Entry by slot and block root. Up to the finalized block it holds the finalized chain
	// alone, and past it every block.
	chain storage.Table = "chain"
	// states has states by slot and block root.
	states storage.Table = "states"
	meta   storage.Table = "meta"
)

// finalizedKey is where meta has the slot and root of the finalized block, and custodyKey what
// the node keeps of the data of blocks.
var finalizedKey, custodyKey = []byte("finalized"), []byte("custody")

// ErrEmpty is of a store that Init has not run on.
var ErrEmpty = errors.New("the store has no chain")

// Entry is a block's place in the chain.
type Entry struct {
	Slot   types.Slot
	Root   types.Root
	Parent types.Root
	// BlockHash is of the block's own payload, and ParentHash of the one it builds on.
	BlockHash, ParentHash types.Hash32
}

// BuildsOnPayload reports whether the block builds on the payload of parent, its parent.
func (e *Entry) BuildsOnPayload(parent *Entry) bool { return e.ParentHash == parent.BlockHash }

// Store is safe for concurrent use, as long as one goroutine at a time writes.
type Store struct {
	config  *types.Config
	backend storage.Backend
}

// New returns the store on a backend, which the caller closes.
func New(c *types.Config, backend storage.Backend) *Store {
	return &Store{config: c, backend: backend}
}

func slotKey(slot types.Slot, rest ...byte) []byte {
	return append(binary.BigEndian.AppendUint64(nil, uint64(slot)), rest...)
}

func blockKey(slot types.Slot, root types.Root) []byte { return slotKey(slot, root[:]...) }

func decodeBlockKey(key []byte) (types.Slot, types.Root, error) {
	if len(key) < 40 {
		return 0, types.Root{}, fmt.Errorf("key of %d bytes", len(key))
	}
	return types.Slot(binary.BigEndian.Uint64(key)), types.Root(key[8:40]), nil
}

func (e *Entry) encode() storage.KV {
	value := make([]byte, 0, 96)
	value = append(value, e.Parent[:]...)
	value = append(value, e.BlockHash[:]...)
	value = append(value, e.ParentHash[:]...)
	return storage.KV{Key: blockKey(e.Slot, e.Root), Value: value}
}

func decodeEntry(key, value []byte) (Entry, error) {
	slot, root, err := decodeBlockKey(key)
	if err != nil {
		return Entry{}, err
	}
	if len(value) != 96 {
		return Entry{}, fmt.Errorf("chain entry of %d bytes", len(value))
	}
	return Entry{
		Slot: slot, Root: root, Parent: types.Root(value[:32]),
		BlockHash: types.Hash32(value[32:64]), ParentHash: types.Hash32(value[64:]),
	}, nil
}

// batch is a write that its methods add to. The first error sticks, and commit returns it.
type batch struct {
	storage.WriteBatch
	config *types.Config
	err    error
}

func (s *Store) write(fill func(*batch)) error {
	w, err := s.backend.BeginWrite()
	if err != nil {
		return err
	}
	b := &batch{WriteBatch: w, config: s.config}
	fill(b)
	if b.err != nil {
		return b.err
	}
	return b.Commit()
}

func (b *batch) put(table storage.Table, key, value []byte) {
	if b.err == nil {
		b.err = b.PutBatch(table, []storage.KV{{Key: key, Value: value}})
	}
}

func (b *batch) delete(table storage.Table, keys ...[]byte) {
	if b.err == nil {
		b.err = b.DeleteBatch(table, keys)
	}
}

// putSSZ stores prefix and the encoding of value after it.
func (b *batch) putSSZ(table storage.Table, key, prefix []byte, value any) {
	encoded, err := b.config.SSZ().MarshalSSZ(value)
	if err != nil {
		b.err = errors.Join(b.err, err)
		return
	}
	b.put(table, key, append(prefix, encoded...))
}

func (b *batch) putBlock(root types.Root, signed *izar.SignedBeaconBlock) {
	block := &signed.Message
	bid := &block.Body.SignedExecutionPayloadBid.Message
	entry := Entry{Slot: block.Slot, Root: root, Parent: block.ParentRoot, BlockHash: bid.BlockHash, ParentHash: bid.ParentBlockHash}
	kv := entry.encode()
	b.put(chain, kv.Key, kv.Value)
	b.putSSZ(blocks, root[:], slotKey(block.Slot), signed)
}

func (b *batch) putEnvelope(slot types.Slot, signed *izar.SignedExecutionPayloadEnvelope) {
	b.putSSZ(envelopes, signed.Message.BeaconBlockRoot[:], slotKey(slot), signed)
}

func (b *batch) putColumn(sidecar *izar.DataColumnSidecar) {
	key := append(blockKey(sidecar.Slot, sidecar.BeaconBlockRoot), byte(sidecar.Index)) //nolint:gosec // There are 128 columns.
	b.putSSZ(columns, key, nil, sidecar)
}

// Init starts the chain of an empty store at a finalized block and its post state.
func (s *Store) Init(root types.Root, block *izar.SignedBeaconBlock, state *izar.BeaconState) error {
	return s.write(func(b *batch) {
		b.putBlock(root, block)
		b.putSSZ(states, blockKey(block.Message.Slot, root), nil, state)
		b.put(meta, finalizedKey, blockKey(block.Message.Slot, root))
	})
}

// PutBlock stores a block, and its post state unless that is nil.
func (s *Store) PutBlock(root types.Root, block *izar.SignedBeaconBlock, state *izar.BeaconState) error {
	return s.write(func(b *batch) {
		b.putBlock(root, block)
		if state != nil {
			b.putSSZ(states, blockKey(block.Message.Slot, root), nil, state)
		}
	})
}

// PutEnvelope stores the payload envelope of a block of slot.
func (s *Store) PutEnvelope(slot types.Slot, envelope *izar.SignedExecutionPayloadEnvelope) error {
	return s.write(func(b *batch) { b.putEnvelope(slot, envelope) })
}

// PutColumns stores data columns, of any blocks.
func (s *Store) PutColumns(sidecars []*izar.DataColumnSidecar) error {
	return s.write(func(b *batch) {
		for _, sidecar := range sidecars {
			b.putColumn(sidecar)
		}
	})
}

// get returns the value of a key, or nil if there is none.
func (s *Store) get(table storage.Table, key []byte) ([]byte, error) {
	r, err := s.backend.BeginRead()
	if err != nil {
		return nil, err
	}
	return r.Get(table, key)
}

// Encoded is an encoded container of a slot.
type Encoded struct {
	Slot types.Slot
	SSZ  []byte
}

// encoded returns what a table by block root has, or nil if it has nothing.
func (s *Store) encoded(table storage.Table, root types.Root) (*Encoded, error) {
	value, err := s.get(table, root[:])
	if err != nil || value == nil {
		return nil, err
	}
	if len(value) < 8 {
		return nil, fmt.Errorf("%s has %d bytes for %x", table, len(value), root)
	}
	return &Encoded{Slot: types.Slot(binary.BigEndian.Uint64(value)), SSZ: value[8:]}, nil
}

// EncodedBlock returns a block, or nil if it is not stored. So do the methods below for what they are
// of.
func (s *Store) EncodedBlock(root types.Root) (*Encoded, error) { return s.encoded(blocks, root) }

// EncodedEnvelope returns a block's payload envelope.
func (s *Store) EncodedEnvelope(root types.Root) (*Encoded, error) {
	return s.encoded(envelopes, root)
}

// EncodedColumn returns a data column of a block of slot.
func (s *Store) EncodedColumn(slot types.Slot, root types.Root, index types.ColumnIndex) ([]byte, error) {
	return s.get(columns, append(blockKey(slot, root), byte(index))) //nolint:gosec // There are 128 columns.
}

func decodeStored[T any](s *Store, encoded *Encoded, err error) (*T, error) {
	if err != nil || encoded == nil {
		return nil, err
	}
	value := new(T)
	return value, s.config.SSZ().UnmarshalSSZ(value, encoded.SSZ)
}

// Block returns a block.
func (s *Store) Block(root types.Root) (*izar.SignedBeaconBlock, error) {
	encoded, err := s.EncodedBlock(root)
	return decodeStored[izar.SignedBeaconBlock](s, encoded, err)
}

// Envelope returns a block's payload envelope.
func (s *Store) Envelope(root types.Root) (*izar.SignedExecutionPayloadEnvelope, error) {
	encoded, err := s.EncodedEnvelope(root)
	return decodeStored[izar.SignedExecutionPayloadEnvelope](s, encoded, err)
}

// State returns the post state of a block of slot.
func (s *Store) State(slot types.Slot, root types.Root) (*izar.BeaconState, error) {
	value, err := s.get(states, blockKey(slot, root))
	if err != nil || value == nil {
		return nil, err
	}
	return decodeStored[izar.BeaconState](s, &Encoded{SSZ: value}, nil)
}

// Finalized returns the slot and root of the finalized block.
func (s *Store) Finalized() (types.Slot, types.Root, error) {
	value, err := s.get(meta, finalizedKey)
	if err != nil {
		return 0, types.Root{}, err
	}
	if value == nil {
		return 0, types.Root{}, ErrEmpty
	}
	return decodeBlockKey(value)
}

// Custody returns what PutCustody was given last, or nil.
func (s *Store) Custody() ([]byte, error) { return s.get(meta, custodyKey) }

// PutCustody stores what the node keeps of the data of blocks, encoded.
func (s *Store) PutCustody(encoded []byte) error {
	return s.write(func(b *batch) { b.put(meta, custodyKey, encoded) })
}

// scan yields an iterator at each key that a table has from start on, in key order.
func (s *Store) scan(table storage.Table, start []byte) iter.Seq2[storage.Iterator, error] {
	return func(yield func(storage.Iterator, error) bool) {
		r, err := s.backend.BeginRead()
		if err != nil {
			yield(nil, err)
			return
		}
		it, err := r.IteratorFrom(table, start)
		if err != nil {
			yield(nil, err)
			return
		}
		defer it.Close()
		for it.Next() {
			if !yield(it, nil) {
				return
			}
		}
		if err := it.Err(); err != nil {
			yield(nil, err)
		}
	}
}

// Chain yields the blocks from a slot on in slot order: up to the finalized block, those of the
// finalized chain, and after it, all.
func (s *Store) Chain(from types.Slot) iter.Seq2[Entry, error] {
	return func(yield func(Entry, error) bool) {
		for it, err := range s.scan(chain, slotKey(from)) {
			var entry Entry
			if err == nil {
				entry, err = decodeEntry(it.Key(), it.Value())
			}
			if !yield(entry, err) || err != nil {
				return
			}
		}
	}
}

// Parent returns the parent of a stored block of slot.
func (s *Store) Parent(slot types.Slot, root types.Root) (types.Root, error) {
	key := blockKey(slot, root)
	value, err := s.get(chain, key)
	if err != nil {
		return types.Root{}, err
	}
	entry, err := decodeEntry(key, value)
	return entry.Parent, err
}

// Oldest returns the first block of the chain, whose parent is not stored.
func (s *Store) Oldest() (Entry, error) {
	for entry, err := range s.Chain(0) {
		return entry, err
	}
	return Entry{}, ErrEmpty
}

// Ancient is a finalized block from before the oldest one, with what belongs to it.
type Ancient struct {
	Root  types.Root
	Block *izar.SignedBeaconBlock
	// Envelope is nil for a block that the chain does not build on the payload of.
	Envelope *izar.SignedExecutionPayloadEnvelope
	Columns  []*izar.DataColumnSidecar
}

// Prepend stores the blocks before the oldest one, newest first and without a gap.
func (s *Store) Prepend(ancients []Ancient) error {
	oldest, err := s.Oldest()
	if err != nil {
		return err
	}
	want := oldest.Parent
	for _, a := range ancients {
		if a.Root != want {
			return fmt.Errorf("block %x before the oldest, want %x", a.Root, want)
		}
		want = a.Block.Message.ParentRoot
	}
	return s.write(func(b *batch) {
		for _, a := range ancients {
			b.putBlock(a.Root, a.Block)
			if a.Envelope != nil {
				b.putEnvelope(a.Block.Message.Slot, a.Envelope)
			}
			for _, sidecar := range a.Columns {
				b.putColumn(sidecar)
			}
		}
	})
}
