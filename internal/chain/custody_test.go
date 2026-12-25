package chain

import (
	"slices"
	"testing"
	"time"

	"github.com/geanlabs/gean/internal/core/storage"
	"github.com/geanlabs/gean/internal/store"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/testing/testchain"
)

func TestKeepMore(t *testing.T) {
	blocks := testchain.New(t)
	n := newNode(t, blocks, 5)
	n.importAll(blocks.Extend(blocks.Genesis, 5)...)
	four, six := []types.ColumnIndex{0, 1, 2, 3}, []types.ColumnIndex{0, 1, 2, 3, 4, 5}
	for _, step := range []struct {
		name    string
		groups  uint64
		sampled []types.ColumnIndex
		advance types.Slot
		more    bool
		// number and kept are of the metadata, and now and later the columns of blocks of this slot and of the one after next.
		number, kept uint64
		now, later   int
		since        types.Slot
	}{
		{"the same columns", 4, four, 0, true, 1, 4, 4, 4, 0},
		{"fewer", 2, four[:2], 0, false, 1, 4, 4, 4, 0},
		{"more", 6, six, 0, true, 2, 6, 4, 6, 7},
		{"still more before that starts", 8, six, 1, false, 2, 6, 4, 6, 7},
		{"once it has started", 8, six, 1, true, 3, 8, 6, 6, 7},
	} {
		n.clock.Advance(time.Duration(uint64(step.advance)*n.Config.SlotDurationMs) * time.Millisecond)
		more, err := n.KeepMore(t.Context(), step.groups, step.sampled)
		if err != nil || more != step.more {
			t.Fatalf("%s: %t, %v", step.name, more, err)
		}
		slot, got := n.CurrentSlot(), n.MetaData()
		if got.SeqNumber != step.number || got.CustodyGroupCount != step.kept || n.custody.Load().Since != step.since ||
			len(n.Sampled(slot)) != step.now || len(n.Sampled(slot+joining)) != step.later {
			t.Errorf("%s: metadata %+v, since slot %d, columns %v and then %v", step.name, got, n.custody.Load().Since, n.Sampled(slot), n.Sampled(slot+joining))
		}
	}
	// It is the same after a restart.
	stored, err := LoadCustody(n.Config, n.Store, 4)
	if err != nil || stored != n.custody.Load().Custody {
		t.Errorf("stored %+v, want %+v, %v", stored, n.custody.Load().Custody, err)
	}
}

// Peers ask for the metadata again when its number rises, so it only does with a change.
func TestSetAttnets(t *testing.T) {
	n := newNode(t, testchain.New(t), 1)
	before := n.MetaData()
	for _, attnets := range [][8]byte{{6}, {6}, {1}} {
		if err := n.SetAttnets(t.Context(), attnets); err != nil {
			t.Fatal(err)
		}
		if got := n.MetaData().Attnets; got != attnets {
			t.Errorf("subnets %x, want %x", got, attnets)
		}
	}
	if got := n.MetaData().SeqNumber; got != before.SeqNumber+2 {
		t.Errorf("number %d, want %d", got, before.SeqNumber+2)
	}
	if stored, err := LoadCustody(n.Config, n.Store, 4); err != nil || stored != n.custody.Load().Custody {
		t.Errorf("stored %+v, %v, want %+v", stored, err, n.custody.Load().Custody)
	}
}

// A number that is refused is not stored.
func TestTooManyCustodyGroups(t *testing.T) {
	c := testchain.Config(t)
	st := store.New(c, storage.NewInMemoryBackend())
	if _, err := LoadCustody(c, st, c.NumberOfCustodyGroups+1); err == nil {
		t.Error("took more custody groups than there are")
	}
	if kept, err := LoadCustody(c, st, 4); err != nil || kept.MetaData.CustodyGroupCount != 4 {
		t.Errorf("then %+v, %v", kept, err)
	}
}

func TestAttached(t *testing.T) {
	n := newNode(t, testchain.New(t), 0)
	if got := n.Attached(); len(got) != 0 {
		t.Errorf("validators %v at first", got)
	}
	n.Prefer(map[types.ValidatorIndex]PayloadPreference{3: {}, 9: {}})
	n.Prefer(map[types.ValidatorIndex]PayloadPreference{9: {}})
	if got := slices.Sorted(slices.Values(n.Attached())); !slices.Equal(got, []types.ValidatorIndex{3, 9}) {
		t.Errorf("validators %v, want 3 and 9", got)
	}
}
