package lightclient

import (
	"testing"

	"github.com/geanlabs/gean/internal/core/storage"
	"github.com/geanlabs/gean/internal/store"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/versioned"
	"github.com/geanlabs/gean/testing/testchain"
)

// States of different epochs and branches have different finalized blocks, one of which may not be here.
func TestFinalizedBlock(t *testing.T) {
	f := testchain.NewFulu(t, types.FarFutureEpoch)
	st := store.New(f.Config, storage.NewInMemoryBackend())
	first := f.Build(f.First(), 1, 0, 0)
	second := f.Build(first, 2, 0, 0)
	for _, b := range []*testchain.FuluBlock{first, second} {
		if err := st.PutBlock(b.Root, &versioned.Block{Fulu: b.Signed}, nil); err != nil {
			t.Fatal(err)
		}
	}
	k := NewKeeper(f.Config, st)
	for _, want := range []struct {
		root types.Root
		slot types.Slot
		here bool
	}{{first.Root, 1, true}, {first.Root, 1, true}, {second.Root, 2, true}, {types.Root{9}, 0, false}, {first.Root, 1, true}} {
		if root, slot, here, err := k.finalizedBlock(want.root); err != nil || root != want.root || slot != want.slot || here != want.here {
			t.Errorf("block %x of slot %d, here %v, want %+v: %v", root, slot, here, want, err)
		}
	}
}
