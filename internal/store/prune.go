package store

import (
	"bytes"
	"errors"
	"fmt"

	"github.com/geanlabs/gean/internal/types"
)

// deleteBlock deletes a block and all that belongs to it.
func (s *Store) deleteBlock(b *batch, entry *Entry) {
	key := blockKey(entry.Slot, entry.Root)
	b.delete(chain, key)
	b.deleteRange(states, key, afterPieces(key))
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

// Settle deletes the blocks that neither lead to a finalized block nor descend from it. Finalize
// follows once the state of the block is stored.
func (s *Store) Settle(root types.Root) error {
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
	return s.write(func(b *batch) {
		for i := range since {
			if entry := &since[i]; !leads[entry.Root] && !descends[entry.Root] {
				s.deleteBlock(b, entry)
			}
		}
	})
}

// Finalize makes a settled block the one that the chain starts from, and deletes the states before its own, which has to
// be stored.
func (s *Store) Finalize(slot types.Slot, root types.Root) error {
	if stored, err := s.HasState(slot, root); err != nil {
		return err
	} else if !stored {
		return fmt.Errorf("the state of the block to finalize, %x, is not stored", root)
	}
	return s.write(func(b *batch) {
		// Some may be of blocks that are gone, or in part, as they were being saved when their block went or the node
		// crashed.
		b.deleteRange(states, nil, slotKey(slot))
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
