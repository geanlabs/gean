package store

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/geanlabs/gean/internal/core/storage"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
)

func testConfig(t *testing.T) *types.Config {
	t.Helper()
	data, err := os.ReadFile("../../testing/spectest/configs/minimal.yaml")
	if err != nil {
		t.Fatal(err)
	}
	// Every fork from genesis, as a devnet sets them.
	c, err := types.ParseConfig([]byte(strings.ReplaceAll(string(data), "_FORK_EPOCH: 18446744073709551615", "_FORK_EPOCH: 0")))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func testState(c *types.Config, slot types.Slot) *versioned.State {
	ptc := make([][]types.ValidatorIndex, 3*c.SlotsPerEpoch)
	for i := range ptc {
		ptc[i] = make([]types.ValidatorIndex, c.PTCSizeIzar)
	}
	return &versioned.State{Izar: &izar.BeaconState{
		Slot: slot, BlockRoots: make([]types.Root, c.SlotsPerHistoricalRoot), StateRoots: make([]types.Root, c.SlotsPerHistoricalRoot),
		RandaoMixes: make([][32]byte, c.EpochsPerHistoricalVector), Slashings: make([]types.Gwei, c.EpochsPerSlashingsVector),
		ProposerLookahead:            make([]types.ValidatorIndex, 2*c.SlotsPerEpoch),
		ExecutionPayloadAvailability: make([]byte, c.SlotsPerHistoricalRoot/8),
		BuilderPendingPayments:       make([]izar.BuilderPendingPayment, 2*c.SlotsPerEpoch),
		PTCWindow:                    ptc, AttestingSets: make([]izar.AttestingSet, 3),
	}}
}

func testBlock(slot types.Slot, parent byte) *versioned.Block {
	block := &izar.SignedBeaconBlock{Message: izar.BeaconBlock{Slot: slot, ParentRoot: types.Root{parent}}}
	bid := &block.Message.Body.SignedExecutionPayloadBid.Message
	bid.BlockHash, bid.ParentBlockHash = types.Hash32{byte(slot)}, types.Hash32{parent}
	return &versioned.Block{Izar: block}
}

// newTestStore returns a store that starts at block 10 of slot 10, its number being the first byte of
// its root, with these blocks on it:
//
//	10 - 11 - 13 - 14 - 16
//	 |    \ 12 (slot 13)   \ 17
//	  \ 15 (slot 15)
func newTestStore(t *testing.T, backend storage.Backend) *Store {
	t.Helper()
	c := testConfig(t)
	s := New(c, backend)
	if _, _, err := s.Finalized(); !errors.Is(err, ErrEmpty) {
		t.Fatalf("empty store: %v, want %v", err, ErrEmpty)
	}
	if err := s.Init(types.Root{10}, testBlock(10, 9), testState(c, 10)); err != nil {
		t.Fatal(err)
	}
	for _, b := range []struct {
		root   byte
		slot   types.Slot
		parent byte
	}{{11, 11, 10}, {12, 13, 11}, {13, 13, 11}, {14, 14, 13}, {15, 15, 10}, {16, 16, 14}, {17, 17, 14}} {
		envelope := &versioned.Envelope{Izar: &izar.SignedExecutionPayloadEnvelope{
			Message: izar.ExecutionPayloadEnvelope{BeaconBlockRoot: types.Root{b.root}},
		}}
		if err := errors.Join(
			s.PutBlock(types.Root{b.root}, testBlock(b.slot, b.parent)),
			s.PutEnvelope(b.slot, envelope),
			s.PutColumns([]*izar.DataColumnSidecar{
				{Slot: b.slot, BeaconBlockRoot: types.Root{b.root}, Index: 3}, {Slot: b.slot, BeaconBlockRoot: types.Root{b.root}, Index: 127},
			}),
		); err != nil {
			t.Fatal(err)
		}
		if b.root%2 == 1 {
			s.SaveState(b.slot, types.Root{b.root}, testState(c, b.slot))
		}
	}
	s.Wait()
	return s
}

// finalize makes a block of slot the finalized one, once its state is stored.
func finalize(s *Store, slot types.Slot, root byte) error {
	if err := s.Settle(types.Root{root}); err != nil {
		return err
	}
	s.SaveState(slot, types.Root{root}, largeState(s.config, slot))
	s.Wait()
	return s.Finalize(slot, types.Root{root})
}

// check compares which blocks are held, each with all that belongs to it, and which have a state.
func check(t *testing.T, s *Store, step string, blocks, states []byte) {
	t.Helper()
	var got, gotStates []byte
	for entry, err := range s.Chain(0) {
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, entry.Root[0])
	}
	if !slices.Equal(got, blocks) {
		t.Errorf("%s: chain has blocks %v, want %v", step, got, blocks)
	}
	slots := map[byte]types.Slot{12: 13}
	for root := byte(7); root < 20; root++ {
		slot, ok := slots[root]
		if !ok {
			slot = types.Slot(root)
		}
		block, err1 := s.Block(types.Root{root})
		envelope, err2 := s.Envelope(types.Root{root})
		first, err3 := s.EncodedColumn(slot, types.Root{root}, 3)
		last, err4 := s.EncodedColumn(slot, types.Root{root}, 127)
		state, err5 := s.State(slot, types.Root{root})
		if err := errors.Join(err1, err2, err3, err4, err5); err != nil {
			t.Fatal(err)
		}
		held := slices.Contains(blocks, root)
		if (block != nil) != held || block != nil && block.Slot() != slot {
			t.Errorf("%s: block %d is held: %t, want %t", step, root, block != nil, held)
		}
		// The first block came without the rest.
		if root != 10 && ((envelope != nil) != held || (first != nil) != held || (last != nil) != held) {
			t.Errorf("%s: block %d has an envelope: %t, columns: %t and %t, want %t", step, root, envelope != nil, first != nil, last != nil, held)
		}
		if state != nil {
			gotStates = append(gotStates, root)
			if state.Slot() != slot {
				t.Errorf("%s: state of block %d is of slot %d", step, root, state.Slot())
			}
		}
	}
	if !slices.Equal(gotStates, states) {
		t.Errorf("%s: blocks %v have states, want %v", step, gotStates, states)
	}
}

func TestFinalize(t *testing.T) {
	dir := t.TempDir()
	backend, err := storage.NewPebbleBackend(dir)
	if err != nil {
		t.Fatal(err)
	}
	s := newTestStore(t, backend)
	check(t, s, "at first", []byte{10, 11, 12, 13, 14, 15, 16, 17}, []byte{10, 11, 13, 15, 17})

	if err := finalize(s, 14, 14); err != nil {
		t.Fatal(err)
	}
	// The forks before block 14 are gone, and 15, a later block on an earlier fork. 16 and 17 may
	// still win.
	check(t, s, "finalized 14", []byte{10, 11, 13, 14, 16, 17}, []byte{14, 17})
	if err := s.Settle(types.Root{12}); err == nil {
		t.Error("finalized a block on another chain")
	}

	if err := backend.Close(); err != nil {
		t.Fatal(err)
	}
	if backend, err = storage.NewPebbleBackend(dir); err != nil {
		t.Fatal(err)
	}
	defer backend.Close()
	s = New(s.config, backend)
	if slot, root, err := s.Finalized(); err != nil || slot != 14 || root != (types.Root{14}) {
		t.Errorf("finalized %d %x, %v after opening again", slot, root, err)
	}
	check(t, s, "opened again", []byte{10, 11, 13, 14, 16, 17}, []byte{14, 17})

	// Not all that peers no longer ask for may go: the finalized block is what the chain starts from.
	if err := s.Expire(13, 0); err != nil {
		t.Fatal(err)
	}
	check(t, s, "expired before 13", []byte{13, 14, 16, 17}, []byte{14, 17})
	if err := s.Expire(100, 0); err != nil {
		t.Fatal(err)
	}
	check(t, s, "expired all", []byte{14, 16, 17}, []byte{14, 17})
	if err := s.Expire(0, 100); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		slot types.Slot
		want bool
	}{{13, false}, {14, true}, {16, true}} {
		if column, err := s.EncodedColumn(tt.slot, types.Root{byte(tt.slot)}, 3); err != nil || (column != nil) != tt.want {
			t.Errorf("column of slot %d is held: %t, %v, want %t", tt.slot, column != nil, err, tt.want)
		}
	}
}

func TestPrepend(t *testing.T) {
	s := newTestStore(t, storage.NewInMemoryBackend())
	ancient := func(slot types.Slot, parent byte) Ancient {
		root := types.Root{byte(slot)}
		return Ancient{
			Root: root, Block: testBlock(slot, parent),
			Envelope: &versioned.Envelope{Izar: &izar.SignedExecutionPayloadEnvelope{Message: izar.ExecutionPayloadEnvelope{BeaconBlockRoot: root}}},
			Columns:  []*izar.DataColumnSidecar{{Slot: slot, BeaconBlockRoot: root, Index: 3}, {Slot: slot, BeaconBlockRoot: root, Index: 127}},
		}
	}
	if err := s.Prepend([]Ancient{ancient(8, 7)}); err == nil {
		t.Error("took a block that leaves a gap")
	}
	if err := s.Prepend([]Ancient{ancient(9, 8), ancient(7, 6)}); err == nil {
		t.Error("took blocks with a gap between them")
	}
	if err := s.Prepend([]Ancient{ancient(9, 8), ancient(8, 7)}); err != nil {
		t.Fatal(err)
	}
	check(t, s, "prepended", []byte{8, 9, 10, 11, 12, 13, 14, 15, 16, 17}, []byte{10, 11, 13, 15, 17})
	oldest, err := s.Oldest()
	if err != nil || oldest.Root != (types.Root{8}) || oldest.Parent != (types.Root{7}) || oldest.Slot != 8 {
		t.Errorf("oldest block %+v, %v", oldest, err)
	}
}
