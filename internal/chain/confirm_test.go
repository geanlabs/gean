package chain

import (
	"testing"
	"time"

	"github.com/geanlabs/gean/internal/p2p/validate"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/testing/testchain"
)

// With every vote in time, the block of the last slot is confirmed, and the payload it builds on is safe. After a slot in
// which the rule could not run in time, it starts over from the finalized block.
func TestFastConfirmation(t *testing.T) {
	blocks := testchain.New(t)
	n := newNode(t, blocks, 0)
	events, stop := n.Subscribe()
	defer stop()
	slotTime := time.Duration(n.Config.SlotDurationMs) * time.Millisecond
	advance := func(d time.Duration) {
		t.Helper()
		// The chain waits for the next slot again once it does something else.
		if err := n.Do(t.Context(), func(*validate.Checker) {}); err != nil {
			t.Fatal(err)
		}
		n.clock.Advance(d)
	}
	confirmed := func(slot types.Slot) ConfirmedEvent {
		t.Helper()
		for {
			if event := nextEvent[ConfirmedEvent](t, events); event.CurrentSlot >= slot {
				if event.CurrentSlot > slot {
					t.Fatalf("ran in slot %d, but not in %d", event.CurrentSlot, slot)
				}
				return event
			}
		}
	}
	last := blocks.Genesis
	next := func(slot types.Slot) {
		t.Helper()
		last = blocks.Build(last, slot, testchain.Options{})
		n.importAll(last)
		for _, vote := range blocks.SingleVotes(last, slot) {
			if err := n.gossip(vote); err != nil {
				t.Fatal(err)
			}
		}
	}

	const slots = 36
	for slot := types.Slot(1); slot <= slots; slot++ {
		advance(slotTime)
		event := confirmed(slot)
		if slot > 24 {
			if event.Root != last.Root || event.Slot != slot-1 {
				t.Errorf("slot %d: confirmed %x of slot %d, want %x", slot, event.Root, event.Slot, last.Root)
			}
			safe := last.Signed.Message.Body.SignedExecutionPayloadBid.Message.ParentBlockHash
			n.eventually("the execution client was told", func() (told bool) {
				n.engine.set(func() { told = n.engine.head.Safe == safe })
				return told
			})
		}
		next(slot)
	}
	finalized := n.Status().FinalizedRoot

	advance(slotTime + slotTime/2)
	if err := n.Do(t.Context(), func(*validate.Checker) {}); err != nil {
		t.Fatal(err)
	}
	next(slots + 1)
	advance(slotTime / 2)
	if event := confirmed(slots + 2); event.Root != finalized {
		t.Errorf("confirmed %x of slot %d after a slot without a run, want the finalized block %x", event.Root, event.Slot, finalized)
	}
}

// While the node is far behind, votes that it has yet to see may have come in time.
func TestNothingIsConfirmedWhileSyncing(t *testing.T) {
	blocks := testchain.New(t)
	n := newNode(t, blocks, 40)
	ran := func() (ran bool) {
		t.Helper()
		if err := n.Do(t.Context(), func(*validate.Checker) { ran = n.Importer.FastConfirmation().RanIn(40) }); err != nil {
			t.Fatal(err)
		}
		return ran
	}
	if ran() {
		t.Error("ran 40 slots after the head")
	}
	n.importAll(blocks.Extend(blocks.Genesis, 40)...)
	n.eventually("ran once in sync", ran)
}
