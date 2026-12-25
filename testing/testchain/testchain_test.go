package testchain

import (
	"testing"

	"github.com/geanlabs/gean/internal/core/storage"
	"github.com/geanlabs/gean/internal/execution"
	"github.com/geanlabs/gean/internal/importer"
	"github.com/geanlabs/gean/internal/store"
	"github.com/geanlabs/gean/internal/types/versioned"
)

// The importer takes the chain, which finalizes.
func TestChainFinalizes(t *testing.T) {
	c := New(t)
	i, err := importer.New(c.Config, store.New(c.Config, storage.NewInMemoryBackend()), &versioned.Block{Izar: c.Genesis.Signed}, &versioned.State{Izar: c.Genesis.State}, AnySignature)
	if err != nil {
		t.Fatal(err)
	}
	blocks := c.Extend(c.Genesis, 40)
	if err := i.OnTick(i.ForkChoice().SlotStartMs(40)); err != nil {
		t.Fatal(err)
	}
	for _, b := range blocks {
		if err := i.OnBlock(&versioned.Block{Izar: b.Signed}); err != nil {
			t.Fatal(err)
		}
		if _, err := i.CheckExecutionPayloadEnvelope(&versioned.Envelope{Izar: b.Envelope}); err != nil {
			t.Fatal(err)
		}
		if err := i.OnPayloadStatus(&versioned.Envelope{Izar: b.Envelope}, execution.PayloadStatus{Validity: execution.Valid}); err != nil {
			t.Fatal(err)
		}
	}
	if head := i.ForkChoice().Head(); head.Root != blocks[39].Root {
		t.Errorf("head %x, want %x", head.Root, blocks[39].Root)
	}
	if epoch := i.ForkChoice().Finalized().Epoch; epoch < 2 {
		t.Errorf("finalized epoch %d", epoch)
	}
}
