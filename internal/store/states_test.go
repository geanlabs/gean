package store

import (
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/geanlabs/gean/internal/core/storage"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
)

// slow is a disk that takes each write only when it is let, and fails it with what it is let with.
type slow struct {
	storage.Backend
	let chan error
}

type slowBatch struct {
	storage.WriteBatch
	disk *slow
}

func (s *slow) BeginWrite() (storage.WriteBatch, error) {
	b, err := s.Backend.BeginWrite()
	return &slowBatch{b, s}, err
}

func (b *slowBatch) Commit() error {
	if err := <-b.disk.let; err != nil {
		return err
	}
	return b.WriteBatch.Commit()
}

// largeState returns a state of three pieces.
func largeState(c *types.Config, slot types.Slot) *versioned.State {
	s := testState(c, slot)
	s.Izar.Balances = make([]types.Gwei, 5*pieceSize/16)
	for i := range s.Izar.Balances {
		s.Izar.Balances[i] = types.Gwei(i) //nolint:gosec // It is small.
	}
	s.Izar.Validators = []izar.Validator{}
	return s
}

func wantStored(t *testing.T, s *Store, slot types.Slot, want *versioned.State) {
	t.Helper()
	root := types.Root{byte(slot)}
	stored, err1 := s.HasState(slot, root)
	got, err2 := s.State(slot, root)
	if err := errors.Join(err1, err2); err != nil {
		t.Fatal(err)
	}
	if stored != (want != nil) || (got != nil) != (want != nil) {
		t.Fatalf("slot %d: stored %t, state %t, want %t", slot, stored, got != nil, want != nil)
	}
	if want == nil {
		return
	}
	gotRoot, err1 := s.config.SSZ().HashTreeRoot(got.Value())
	wantRoot, err2 := s.config.SSZ().HashTreeRoot(want.Value())
	if err := errors.Join(err1, err2); err != nil || gotRoot != wantRoot {
		t.Fatalf("slot %d: state %x, want %x (%v)", slot, gotRoot, wantRoot, err)
	}
}

func TestSaveState(t *testing.T) {
	disk := &slow{storage.NewInMemoryBackend(), make(chan error)}
	s := New(testConfig(t), disk)
	state := largeState(s.config, 1)
	root := types.Root{1}
	s.SaveState(1, root, state)
	// It is of three pieces and its length.
	for part := range 4 {
		if !s.Saving(root) {
			t.Fatalf("not being saved after %d parts", part)
		}
		if got, err := s.State(1, root); err != nil || got != state {
			t.Fatalf("after %d parts the state is %p, %v, want the one being saved", part, got, err)
		}
		// All that another run would find is a part of it.
		wantStored(t, New(s.config, disk), 1, nil)
		disk.let <- nil
	}
	s.Wait()
	if s.Saving(root) {
		t.Error("still being saved")
	}
	wantStored(t, s, 1, state)
}

// A disk that is too slow holds up who saves, so that the states that wait do not fill the memory.
func TestSaveStateWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		disk := &slow{storage.NewInMemoryBackend(), make(chan error)}
		s := New(testConfig(t), disk)
		for slot := range types.Slot(maxSaves) {
			s.SaveState(slot, types.Root{byte(slot)}, testState(s.config, slot))
		}
		// One that is there already needs no place.
		s.SaveState(0, types.Root{0}, testState(s.config, 0))
		var taken atomic.Bool
		go func() {
			s.SaveState(maxSaves, types.Root{maxSaves}, testState(s.config, maxSaves))
			taken.Store(true)
		}()
		synctest.Wait()
		if taken.Load() {
			t.Fatal("a state more than may wait was taken")
		}
		disk.let <- nil
		disk.let <- nil
		synctest.Wait()
		if !taken.Load() {
			t.Fatal("a state was not taken after another was stored")
		}
		close(disk.let)
		s.Wait()
		for slot := range types.Slot(maxSaves + 1) {
			wantStored(t, s, slot, testState(s.config, slot))
		}
	})
}

// A node that stops does not wait for whole states.
func TestCloseWhileSaving(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		disk := &slow{storage.NewInMemoryBackend(), make(chan error)}
		s := New(testConfig(t), disk)
		for slot := range types.Slot(2) {
			s.SaveState(slot, types.Root{byte(slot)}, largeState(s.config, slot))
		}
		synctest.Wait()
		var closed atomic.Bool
		go func() {
			s.Close()
			closed.Store(true)
		}()
		synctest.Wait()
		if closed.Load() {
			t.Fatal("closed during a write")
		}
		disk.let <- nil
		synctest.Wait()
		if !closed.Load() {
			t.Fatal("not closed after the write")
		}
		for slot := range types.Slot(2) {
			wantStored(t, s, slot, nil)
		}
	})
}

// A state of which the disk took only a part does not count, can be saved again, and is deleted with those before the
// finalized one.
func TestSaveStateFails(t *testing.T) {
	disk := &slow{storage.NewInMemoryBackend(), make(chan error)}
	close(disk.let)
	s := newTestStore(t, disk)
	disk.let = make(chan error, 2)
	for _, slot := range []types.Slot{12, 14} {
		disk.let <- nil
		disk.let <- errors.New("the disk is full")
		s.SaveState(slot, types.Root{byte(slot)}, largeState(s.config, slot))
		s.Wait()
		wantStored(t, s, slot, nil)
	}
	close(disk.let)
	if err := s.Settle(types.Root{14}); err != nil {
		t.Fatal(err)
	}
	if err := s.Finalize(14, types.Root{14}); err == nil {
		t.Fatal("finalized a block without its state")
	}
	state := largeState(s.config, 14)
	s.SaveState(14, types.Root{14}, state)
	s.Wait()
	wantStored(t, s, 14, state)
	if err := s.Finalize(14, types.Root{14}); err != nil {
		t.Fatal(err)
	}
	for it, err := range s.scan(states, nil) {
		if err != nil {
			t.Fatal(err)
		}
		if slot, _, err := decodeBlockKey(it.Key()); err != nil || slot < 14 {
			t.Errorf("a part of the state of slot %d is left: %v", slot, err)
		}
	}
}
