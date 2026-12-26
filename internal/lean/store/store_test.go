package store

import (
	"path/filepath"
	"testing"

	"github.com/geanlabs/gean/internal/core/storage"
	"github.com/geanlabs/gean/internal/lean/types"
)

func TestStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	db, err := storage.NewPebbleBackend(path)
	if err != nil {
		t.Fatal(err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	s := New(db)
	if network, chain, err := s.Load(); network != nil || chain != nil || err != nil {
		t.Fatalf("an empty store has %x, %v, %v", network, chain, err)
	}

	// Two blocks at slot 2, of which the first is finalized, and one after it.
	at := func(slot types.Slot, id, parent byte) Summary {
		return Summary{
			Slot: slot, Root: types.Root{id}, Parent: types.Root{parent},
			Justified: types.Checkpoint{Root: types.Root{id, 1}, Slot: slot}, Finalized: types.Checkpoint{Root: types.Root{id, 2}, Slot: 300},
		}
	}
	first, a, b, c := at(1, 9, 0), at(2, 5, 9), at(2, 6, 9), at(300, 1, 5)
	must(s.Start([]byte("net"), first, &types.State{Slot: 1}))
	for i, sum := range []Summary{a, b, c} {
		block := &types.SignedBlock{Block: types.Block{Slot: sum.Slot, ParentRoot: sum.Parent}}
		block.Proof.Proof = []byte{byte(i)}
		must(s.AddBlock(sum, block))
		must(s.AddState(sum.Slot, sum.Root, &types.State{Slot: sum.Slot}))
	}
	must(s.Finalize([]Summary{a}, []Summary{b}))
	must(db.Close())

	if db, err = storage.NewPebbleBackend(path); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	s = New(db)
	network, chain, err := s.Load()
	if err != nil || string(network) != "net" || len(chain) != 2 || chain[0] != a || chain[1] != c {
		t.Fatalf("loaded %q, %+v, %v", network, chain, err)
	}
	for _, test := range []struct {
		Summary
		has, state bool
	}{{first, true, false}, {a, true, true}, {b, false, false}, {c, true, true}} {
		_, has, err := s.Slot(test.Root)
		must(err)
		state, err := s.State(test.Slot, test.Root)
		must(err)
		if has != test.has || (state != nil) != test.state {
			t.Errorf("block %x: there %t, state %t", test.Root[:1], has, state != nil)
		}
	}
	if root, ok, err := s.Finalized(2); err != nil || !ok || root != a.Root {
		t.Errorf("finalized at slot 2: %x, %t, %v", root, ok, err)
	}
	if _, ok, err := s.Finalized(300); err != nil || ok {
		t.Errorf("slot 300 is finalized: %v", err)
	}
	must(s.PruneProofs(300))
	if got, err := s.SignedBlock(a.Root); err != nil || got != nil {
		t.Errorf("old block still has a proof: %v", err)
	}
	if got, err := s.Block(a.Root); err != nil || got == nil || got.ParentRoot != first.Root {
		t.Errorf("old block %+v, %v", got, err)
	}
	if got, err := s.SignedBlock(c.Root); err != nil || got == nil || got.Proof.Proof[0] != 2 {
		t.Errorf("new block %+v, %v", got, err)
	}
}
