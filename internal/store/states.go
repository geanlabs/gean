package store

import (
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/geanlabs/gean/internal/core/logger"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/versioned"
)

const (
	// pieceSize is how much of a state one batch has. The backend writes one batch at a time, so those
	// of the chain wait for as long as a piece takes, where a whole state takes seconds. With its key it
	// fits in the largest buffer that Pebble uses again, of 1 MiB.
	pieceSize = 1<<20 - 1<<10
	// maxSaves is how many states may be on their way to the disk: one being saved, and two that wait.
	maxSaves = 3
)

var errClosed = errors.New("the store is closed")

// saves are the states on their way to the disk, oldest first.
type saves struct {
	mu    sync.Mutex
	queue []*save
	// saved is told when one leaves the queue.
	saved  *sync.Cond
	closed atomic.Bool
}

type save struct {
	slot  types.Slot
	root  types.Root
	state *versioned.State
}

func pieceKey(key []byte, number uint32) []byte {
	return binary.BigEndian.AppendUint32(slices.Clone(key), number)
}

// afterPieces is a key past those of a state and its pieces.
func afterPieces(key []byte) []byte { return append(slices.Clone(key), 0xff) }

// SaveState stores the post state of a block of slot in the background. State returns it at once. It
// waits if too many are being saved, so that a slow disk does not fill the memory. The state must not
// change anymore.
func (s *Store) SaveState(slot types.Slot, root types.Root, state *versioned.State) {
	q := &s.saves
	q.mu.Lock()
	defer q.mu.Unlock()
	if slices.ContainsFunc(q.queue, func(of *save) bool { return of.root == root }) {
		return
	}
	for len(q.queue) >= maxSaves {
		q.saved.Wait()
	}
	q.queue = append(q.queue, &save{slot, root, state})
	if len(q.queue) == 1 {
		go s.saveAll()
	}
}

// Saving reports whether the state of a block is on its way to the disk.
func (s *Store) Saving(root types.Root) bool { return s.saves.find(root) != nil }

// Wait returns once no state is being saved.
func (s *Store) Wait() {
	q := &s.saves
	q.mu.Lock()
	defer q.mu.Unlock()
	for len(q.queue) > 0 {
		q.saved.Wait()
	}
}

// Close stops saving after the piece that is being written, and returns once it is. States that are not
// whole by then are as good as not there.
func (s *Store) Close() {
	s.saves.closed.Store(true)
	s.Wait()
}

// find returns the state of a block if it is in the queue.
func (q *saves) find(root types.Root) *versioned.State {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, of := range q.queue {
		if of.root == root {
			return of.state
		}
	}
	return nil
}

// saveAll saves the states of the queue until it is empty.
func (s *Store) saveAll() {
	q := &s.saves
	q.mu.Lock()
	defer q.mu.Unlock()
	for len(q.queue) > 0 {
		first := q.queue[0]
		q.mu.Unlock()
		// The chain can do without: the state can be made from an earlier one, and that of the finalized block is saved
		// until it is stored.
		if err := s.save(blockKey(first.slot, first.root), first.state); err != nil && !errors.Is(err, errClosed) {
			logger.Error(logger.Chain, "save the state of slot %d: %v", first.slot, err)
		}
		q.mu.Lock()
		// It leaves the queue after it is stored, so that it can be had all the time.
		q.queue = slices.Delete(q.queue, 0, 1)
		q.saved.Broadcast()
	}
}

// save stores a state in pieces. Its length comes last, as the state is whole if that is there.
func (s *Store) save(key []byte, state *versioned.State) error {
	encoded, err := s.config.SSZ().MarshalSSZ(state.Value())
	if err != nil {
		return err
	}
	number := uint32(0)
	for piece := range slices.Chunk(encoded, pieceSize) {
		if s.saves.closed.Load() {
			return errClosed
		}
		if err := s.write(func(b *batch) { b.put(states, pieceKey(key, number), piece) }); err != nil {
			return err
		}
		number++
	}
	length := binary.BigEndian.AppendUint64(nil, uint64(len(encoded)))
	return s.write(func(b *batch) { b.put(states, key, length) })
}

// HasState reports whether the post state of a block of slot is on the disk.
func (s *Store) HasState(slot types.Slot, root types.Root) (bool, error) {
	r, err := s.backend.BeginRead()
	if err != nil {
		return false, err
	}
	return r.Has(states, blockKey(slot, root))
}

// State returns the post state of a block of slot. It must not be changed, as others may have it too.
func (s *Store) State(slot types.Slot, root types.Root) (*versioned.State, error) {
	if state := s.saves.find(root); state != nil {
		return state, nil
	}
	encoded, err := s.encodedState(blockKey(slot, root))
	if err != nil || encoded == nil {
		return nil, err
	}
	return versioned.DecodeState(s.config, slot, encoded)
}

func (s *Store) encodedState(key []byte) ([]byte, error) {
	r, err := s.backend.BeginRead()
	if err != nil {
		return nil, err
	}
	it, err := r.PrefixIterator(states, key)
	if err != nil {
		return nil, err
	}
	defer it.Close()
	if !it.Next() || len(it.Key()) > len(key) {
		// Without its length it is not whole.
		return nil, it.Err()
	}
	length := it.Value()
	if len(length) != 8 {
		return nil, fmt.Errorf("the length of state %x is stored in %d bytes, want 8", key, len(length))
	}
	size := binary.BigEndian.Uint64(length)
	encoded := make([]byte, 0, size)
	for it.Next() {
		encoded = append(encoded, it.Value()...)
	}
	if err := it.Err(); err != nil {
		return nil, err
	}
	if uint64(len(encoded)) != size {
		return nil, fmt.Errorf("%d bytes are stored of state %x, want %d", len(encoded), key, size)
	}
	return encoded, nil
}
