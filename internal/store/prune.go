package store

import (
	"bytes"
	"errors"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/versioned"
)

// deleteBlock deletes a block and all that belongs to it.
func (s *Store) deleteBlock(b *batch, entry *Entry) {
	key := blockKey(entry.Slot, entry.Root)
	b.delete(chain, key)
	b.delete(states, key)
	b.delete(bootstraps, key)
	b.delete(blocks, entry.Root[:])
	b.delete(envelopes, entry.Root[:])
	for it, err := range s.scan(columns, key) {
		if err != nil {
			b.err = errors.Join(b.err, err)
			return
		}
		if !bytes.HasPrefix(it.Key(), key) {
			return
		}
		b.delete(columns, it.Key())
	}
}

// Finalize makes a stored block the finalized one. It deletes the blocks that neither lead to it nor
// descend from it, and the states before its own.
func (s *Store) Finalize(slot types.Slot, root types.Root, state *versioned.State) error {
	last, lastRoot, err := s.Finalized()
	if err != nil || root == lastRoot {
		return err
	}
	var since []Entry
	for entry, err := range s.Chain(last) {
		if err != nil {
			return err
		}
		since = append(since, entry)
	}
	// A block comes after its parent, so one pass back finds the ancestors and one forward the
	// descendants.
	leads, descends := map[types.Root]bool{root: true}, map[types.Root]bool{root: true}
	for i := len(since) - 1; i >= 0; i-- {
		if leads[since[i].Root] {
			leads[since[i].Parent] = true
		}
	}
	if !leads[lastRoot] {
		return errors.New("the block to finalize does not descend from the finalized one")
	}
	for i := range since {
		if descends[since[i].Parent] {
			descends[since[i].Root] = true
		}
	}
	r, err := s.backend.BeginRead()
	if err != nil {
		return err
	}
	// PutBlock may have stored the state, which is so large that writing it again takes seconds.
	stored, err := r.Has(states, blockKey(slot, root))
	if err != nil {
		return err
	}
	return s.write(func(b *batch) {
		// The state is first, as the batch's buffer is made to fit what it begins with.
		if !stored {
			b.putSSZ(states, blockKey(slot, root), nil, state.Value())
		}
		for i := range since {
			switch entry := &since[i]; {
			case !leads[entry.Root] && !descends[entry.Root]:
				s.deleteBlock(b, entry)
			case entry.Slot < slot:
				b.delete(states, blockKey(entry.Slot, entry.Root))
			}
		}
		b.put(meta, finalizedKey, blockKey(slot, root))
	})
}

// Expire deletes the blocks before blockSlot and the data columns before columnSlot, as far as they are
// before the finalized block.
func (s *Store) Expire(blockSlot, columnSlot types.Slot) error {
	finalized, _, err := s.Finalized()
	if err != nil {
		return err
	}
	return s.write(func(b *batch) {
		for entry, err := range s.Chain(0) {
			if err != nil {
				b.err = errors.Join(b.err, err)
				return
			}
			if entry.Slot >= min(blockSlot, finalized) {
				break
			}
			s.deleteBlock(b, &entry)
		}
		s.expireLightClientData(b, min(blockSlot, finalized))
		for it, err := range s.scan(columns, nil) {
			if err != nil {
				b.err = errors.Join(b.err, err)
				return
			}
			if bytes.Compare(it.Key(), slotKey(min(columnSlot, finalized))) >= 0 {
				return
			}
			b.delete(columns, it.Key())
		}
	})
}
