package syncer

import (
	"errors"
	"testing"
	"time"

	"github.com/geanlabs/gean/internal/chain"
	"github.com/geanlabs/gean/internal/core/clock"
	"github.com/geanlabs/gean/internal/da"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
	"github.com/geanlabs/gean/testing/testchain"
)

// overTheChange returns a node with a chain of Fulu up to slot 7, whose blocks of slots 2 and 7 have blobs, and of Gloas
// up to slot 20. Slot 4 is empty.
func overTheChange(t *testing.T) (*testchain.Fulu, *simulation, *node) {
	t.Helper()
	f := testchain.NewFulu(t, 1)
	s := newSimulationOn(t, f.Config, anchor{f.Genesis, f.State}, 7)
	n := s.newNode(options{})
	last := f.First()
	for _, slot := range []types.Slot{1, 2, 3, 5, 6, 7} {
		blobs := 0
		if slot == 2 || slot == 7 {
			blobs = 1
		}
		last = f.Build(last, slot, blobs, 0)
		for _, column := range last.Columns {
			held, err := da.FromFulu(f.Config, column)
			if err == nil {
				err = n.chain.AddColumns(t.Context(), []*izar.DataColumnSidecar{held})
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		if err := n.chain.ImportBlock(t.Context(), &versioned.Block{Fulu: last.Signed}); err != nil {
			t.Fatalf("slot %d: %v", slot, err)
		}
	}
	for slot := types.Slot(8); slot <= 20; slot++ {
		start := f.State.GenesisTime()*1000 + uint64(slot)*f.Config.SlotDurationMs
		s.clock.Advance(time.Duration(start-clock.UnixMilli(s.clock)) * time.Millisecond) //nolint:gosec // A slot is short.
		n.eventually("the slot starts", func() bool { return n.chain.CurrentSlot() == slot })
		_, state, err := n.chain.DutyState(t.Context(), types.Epoch(slot/8))
		if err != nil {
			t.Fatal(err)
		}
		proposer, _ := n.chain.Importer.Rules().ProposerAt(state, slot)
		ahead := make(chan struct{})
		go func() {
			// The execution client gets some time to build.
			for {
				select {
				case <-ahead:
					return
				case <-time.After(time.Millisecond):
					s.clock.Advance(5 * time.Millisecond)
				}
			}
		}()
		p, err := n.chain.Produce(t.Context(), slot, chain.Reveal{BLS: f.RevealOf(proposer, types.Epoch(slot/8))}, [32]byte{}, chain.BidTerms{Boost: 100})
		close(ahead)
		if err != nil {
			t.Fatalf("slot %d: %v", slot, err)
		}
		f.SignBlock(p.Block, p.Envelope)
		if err := errors.Join(n.chain.ImportBlock(t.Context(), p.Block), n.chain.ImportPayload(t.Context(), p.Envelope)); err != nil {
			t.Fatalf("slot %d: %v", slot, err)
		}
	}
	if head := n.chain.Status(); head.HeadSlot != 20 {
		t.Fatalf("head at slot %d", head.HeadSlot)
	}
	return f, s, n
}

func TestSyncOverTheChangeToGloas(t *testing.T) {
	_, s, server := overTheChange(t)
	if got := server.slots(server.chain.EnvelopesByRange(0, 100)); len(got) != 13 || got[0] != 8 {
		t.Errorf("envelopes of slots %v", got)
	}
	client := s.newNode(options{})
	client.connect(server)
	client.sync()
	client.eventually("the head", func() bool { return client.chain.Status().HeadRoot == server.chain.Status().HeadRoot })
	client.eventually("the last payload", func() bool { return len(client.slots(client.chain.EnvelopesByRange(20, 1))) == 1 })
	client.same(server, 0)
}

// A node that starts in Gloas gets the blocks of Fulu too, back to the genesis block.
func TestBackfillOverTheChangeToGloas(t *testing.T) {
	_, s, server := overTheChange(t)
	for from, what := range map[types.Slot]string{10: "gloas", 6: "fulu"} {
		t.Run(what, func(t *testing.T) {
			start := anchor{}
			for object, err := range server.chain.BlocksByRange(from, 1) {
				if err != nil {
					t.Fatal(err)
				}
				if start.block, err = versioned.UnmarshalBlock(s.config, s.config.ForkAt(types.Epoch(from/8)), object.SSZ); err != nil {
					t.Fatal(err)
				}
			}
			root, err := s.config.SSZ().HashTreeRoot(start.block.Message())
			if err != nil {
				t.Fatal(err)
			}
			if start.state = server.chain.Importer.RecentState(root); start.state == nil {
				t.Fatal("no state")
			}
			client := s.newNode(options{from: &start})
			client.connect(server)
			client.sync()
			client.eventually("the head", func() bool { return client.chain.Status().HeadRoot == server.chain.Status().HeadRoot })
			client.eventually("the first block", func() bool {
				oldest, err := client.chain.Store.Oldest()
				return err == nil && oldest.Slot == 0
			})
			client.eventually("the last payload", func() bool { return len(client.slots(client.chain.EnvelopesByRange(20, 1))) == 1 })
			client.same(server, 0)
		})
	}
}
