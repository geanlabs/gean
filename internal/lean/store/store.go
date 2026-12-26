// Package store keeps a lean chain on disk: its blocks, and enough of its states to make the others
// from.
package store

import (
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/geanlabs/gean/internal/core/storage"
	"github.com/geanlabs/gean/internal/lean/types"
)

// The tables. The keys of those by place start with the slot, so they are in the order of the chain.
const (
	slots     storage.Table = "lean_slots"     // root -> slot
	summaries storage.Table = "lean_summaries" // place -> Summary
	blocks    storage.Table = "lean_blocks"    // place -> types.Block
	proofs    storage.Table = "lean_proofs"    // place -> the proof of the block's signatures
	states    storage.Table = "lean_states"    // place -> types.State after the block
	finalized storage.Table = "lean_finalized" // slot -> root of the finalized chain's block
	meta      storage.Table = "lean_meta"
)

var (
	networkKey = []byte("network")
	rootKey    = []byte("root")
	oldestKey  = []byte("oldest")
)

// Summary is a block without its content, and the checkpoints of the state after it.
type Summary struct {
	Slot                 types.Slot
	Root, Parent         types.Root
	Justified, Finalized types.Checkpoint
}

type Store struct{ db storage.Backend }

func New(db storage.Backend) *Store { return &Store{db} }

// Start makes b, the block of state, the first block of an empty store. network says which network the
// store is of. before are blocks of its chain that the store is only to know the slots of.
func (s *Store) Start(network []byte, b Summary, state *types.State, before ...types.Checkpoint) error {
	encoded, err := state.MarshalSSZ()
	if err != nil {
		return err
	}
	key := place(b.Slot, b.Root)
	return s.write(func(w *writer) {
		w.put(meta, networkKey, network)
		w.put(meta, rootKey, b.Root[:])
		w.put(meta, oldestKey, slotKey(b.Slot))
		w.put(summaries, key, b.encode())
		w.put(states, key, encoded)
		for _, known := range append(before, types.Checkpoint{Root: b.Root, Slot: b.Slot}) {
			w.put(slots, known.Root[:], slotKey(known.Slot))
			w.put(finalized, slotKey(known.Slot), known.Root[:])
		}
	})
}

// Load returns the network that the store is of, or nil if it is empty, and the last block given to Start
// or Finalize with every block after it, in the order of their slots.
func (s *Store) Load() (network []byte, chain []Summary, err error) {
	if network, err = s.get(meta, networkKey); err != nil || network == nil {
		return nil, nil, err
	}
	root, err := s.get(meta, rootKey)
	if err != nil {
		return nil, nil, err
	}
	slot, ok, err := s.Slot(types.Root(root))
	if err != nil || !ok {
		return nil, nil, errors.Join(err, fmt.Errorf("no slot for finalized block %x", root))
	}
	err = s.each(summaries, slotKey(slot), func(it storage.Iterator) (bool, error) {
		b, err := decodeSummary(it.Key(), it.Value())
		if b.Slot > slot || b.Root == types.Root(root) {
			chain = append(chain, b)
		}
		return true, err
	})
	return network, chain, err
}

// AddBlock keeps a block, and the state after it unless that is nil.
func (s *Store) AddBlock(b Summary, block *types.SignedBlock, state *types.State) error {
	encoded, err := block.Block.MarshalSSZ()
	if err != nil {
		return err
	}
	var encodedState []byte
	if state != nil {
		if encodedState, err = state.MarshalSSZ(); err != nil {
			return err
		}
	}
	key := place(b.Slot, b.Root)
	return s.write(func(w *writer) {
		w.put(slots, b.Root[:], slotKey(b.Slot))
		w.put(summaries, key, b.encode())
		w.put(blocks, key, encoded)
		w.put(proofs, key, block.Proof.Proof)
		if state != nil {
			w.put(states, key, encodedState)
		}
	})
}

// Slot returns the slot of a block, and whether the store has it.
func (s *Store) Slot(root types.Root) (types.Slot, bool, error) {
	value, err := s.get(slots, root[:])
	if err != nil || value == nil {
		return 0, false, err
	}
	return decodeSlot(value), true, nil
}

// Block returns a block, or nil if the store does not have it: it never has the one it started from.
func (s *Store) Block(root types.Root) (*types.Block, error) {
	key, err := s.find(root)
	if err != nil || key == nil {
		return nil, err
	}
	value, err := s.get(blocks, key)
	if err != nil || value == nil {
		return nil, err
	}
	b := new(types.Block)
	return b, b.UnmarshalSSZ(value)
}

// SignedBlock is Block with its proof. Without the proof, as of an old block, there is none.
func (s *Store) SignedBlock(root types.Root) (*types.SignedBlock, error) {
	key, err := s.find(root)
	if err != nil || key == nil {
		return nil, err
	}
	proof, err := s.get(proofs, key)
	if err != nil || proof == nil {
		return nil, err
	}
	b, err := s.Block(root)
	if err != nil || b == nil {
		return nil, err
	}
	return &types.SignedBlock{Block: *b, Proof: types.MultiMessageAggregate{Proof: proof}}, nil
}

// State returns the state after a block, or nil if the store does not have it.
func (s *Store) State(slot types.Slot, root types.Root) (*types.State, error) {
	value, err := s.get(states, place(slot, root))
	if err != nil || value == nil {
		return nil, err
	}
	state := new(types.State)
	return state, state.UnmarshalSSZ(value)
}

// Finalized returns the root of the finalized chain's block at slot, and whether there is one.
func (s *Store) Finalized(slot types.Slot) (types.Root, bool, error) {
	value, err := s.get(finalized, slotKey(slot))
	if err != nil || value == nil {
		return types.Root{}, false, err
	}
	return types.Root(value), true, nil
}

// FinalizedRange returns the finalized chain's blocks from slot start up to end, which it leaves out.
func (s *Store) FinalizedRange(start, end types.Slot) (chain []types.Checkpoint, err error) {
	err = s.each(finalized, slotKey(start), func(it storage.Iterator) (bool, error) {
		slot := decodeSlot(it.Key())
		if slot >= end {
			return false, nil
		}
		chain = append(chain, types.Checkpoint{Root: types.Root(it.Value()), Slot: slot})
		return true, nil
	})
	return chain, err
}

// Oldest returns the slot of the block that the store started from.
func (s *Store) Oldest() (types.Slot, error) {
	value, err := s.get(meta, oldestKey)
	if err != nil || value == nil {
		return 0, errors.Join(err, errors.New("the store does not say where it starts"))
	}
	return decodeSlot(value), nil
}

// Finalize makes the last block of chain the first that Load returns. chain is the finalized blocks
// since the one before, and dropped are the blocks that finality left behind. It keeps the last state
// that is not after the finalized block, from which those after it can be made.
func (s *Store) Finalize(chain, dropped []Summary) error {
	last := chain[len(chain)-1]
	var old [][]byte
	err := s.each(states, nil, func(it storage.Iterator) (bool, error) {
		key := it.Key()
		old = append(old, key)
		return decodeSlot(key) <= last.Slot, nil
	})
	if err != nil {
		return err
	}
	return s.write(func(w *writer) {
		w.put(meta, rootKey, last.Root[:])
		for _, b := range chain {
			w.put(finalized, slotKey(b.Slot), b.Root[:])
		}
		left := make(map[string]bool)
		for _, b := range dropped {
			key := place(b.Slot, b.Root)
			left[string(key)] = true
			w.delete(slots, b.Root[:])
			for _, table := range []storage.Table{summaries, blocks, proofs, states} {
				w.delete(table, key)
			}
		}
		var kept []byte
		for _, key := range old {
			if decodeSlot(key) > last.Slot || left[string(key)] {
				continue
			}
			if kept != nil {
				w.delete(states, kept)
			}
			kept = key
		}
	})
}

// PruneProofs drops the proofs of blocks before slot. They are most of what a chain takes on disk.
func (s *Store) PruneProofs(slot types.Slot) error {
	var old [][]byte
	err := s.each(proofs, nil, func(it storage.Iterator) (bool, error) {
		key := it.Key()
		if decodeSlot(key) >= slot {
			return false, nil
		}
		old = append(old, key)
		return true, nil
	})
	if err != nil || len(old) == 0 {
		return err
	}
	return s.write(func(w *writer) {
		for _, key := range old {
			w.delete(proofs, key)
		}
	})
}

func (s *Store) find(root types.Root) (key []byte, err error) {
	slot, ok, err := s.Slot(root)
	if err != nil || !ok {
		return nil, err
	}
	return place(slot, root), nil
}

func (s *Store) get(table storage.Table, key []byte) ([]byte, error) {
	view, err := s.db.BeginRead()
	if err != nil {
		return nil, err
	}
	return view.Get(table, key)
}

// each calls f at each of the table's entries from start on, until f returns false or fails.
func (s *Store) each(table storage.Table, start []byte, f func(it storage.Iterator) (bool, error)) error {
	view, err := s.db.BeginRead()
	if err != nil {
		return err
	}
	it, err := view.IteratorFrom(table, start)
	if err != nil {
		return err
	}
	defer it.Close()
	for it.Next() {
		if more, err := f(it); err != nil || !more {
			return err
		}
	}
	return it.Err()
}

// writer collects what to write at once.
type writer struct {
	batch storage.WriteBatch
	err   error
}

func (w *writer) put(table storage.Table, key, value []byte) {
	if w.err == nil {
		w.err = w.batch.PutBatch(table, []storage.KV{{Key: key, Value: value}})
	}
}

func (w *writer) delete(table storage.Table, key []byte) {
	if w.err == nil {
		w.err = w.batch.DeleteBatch(table, [][]byte{key})
	}
}

func (s *Store) write(f func(w *writer)) error {
	batch, err := s.db.BeginWrite()
	if err != nil {
		return err
	}
	w := &writer{batch: batch}
	if f(w); w.err != nil {
		return w.err
	}
	return batch.Commit()
}

func slotKey(slot types.Slot) []byte { return binary.BigEndian.AppendUint64(nil, uint64(slot)) }

func decodeSlot(key []byte) types.Slot { return types.Slot(binary.BigEndian.Uint64(key)) }

func place(slot types.Slot, root types.Root) []byte { return append(slotKey(slot), root[:]...) }

func (b *Summary) encode() []byte {
	out := append([]byte(nil), b.Parent[:]...)
	for _, c := range []types.Checkpoint{b.Justified, b.Finalized} {
		out = append(append(out, c.Root[:]...), slotKey(c.Slot)...)
	}
	return out
}

func decodeSummary(key, value []byte) (Summary, error) {
	if len(key) != 40 || len(value) != 112 {
		return Summary{}, fmt.Errorf("summary of %d bytes under a key of %d", len(value), len(key))
	}
	checkpoint := func(b []byte) types.Checkpoint {
		return types.Checkpoint{Root: types.Root(b[:32]), Slot: decodeSlot(b[32:])}
	}
	return Summary{
		Slot: decodeSlot(key), Root: types.Root(key[8:]), Parent: types.Root(value[:32]),
		Justified: checkpoint(value[32:72]), Finalized: checkpoint(value[72:]),
	}, nil
}
