package chain

import (
	"testing"
	"time"

	"github.com/geanlabs/gean/internal/forkchoice"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/testing/testchain"
)

// nextEvent returns the next event of a kind.
func nextEvent[T any](t *testing.T, events <-chan any) T {
	t.Helper()
	timeout := time.After(10 * time.Second)
	for {
		select {
		case event, ok := <-events:
			if !ok {
				t.Fatal("the events ended")
			}
			if wanted, ok := event.(T); ok {
				return wanted
			}
		case <-timeout:
			t.Fatalf("no %T", *new(T))
		}
	}
}

func TestReorgEvent(t *testing.T) {
	blocks := testchain.New(t)
	n := newNode(t, blocks, 5)
	first := blocks.Build(blocks.Genesis, 1, testchain.Options{})
	long := blocks.Extend(first, 2)
	n.importAll(first, long[0], long[1])
	other := blocks.Build(first, 4, testchain.Options{NoVotes: true})
	n.importAll(other)
	n.waitForHead(long[1])

	events, stop := n.Subscribe()
	defer stop()
	// The votes of one slot would only draw level.
	for _, vote := range append(blocks.SingleVotes(other, 4), blocks.SingleVotes(other, 5)...) {
		if err := n.gossip(vote); err != nil {
			t.Fatal(err)
		}
	}
	n.clock.Advance(time.Duration(n.Config.SlotDurationMs) * time.Millisecond)
	want := ReorgEvent{Slot: 4, OldHead: long[1].Root, NewHead: other.Root, Depth: 2}
	if got := nextEvent[ReorgEvent](t, events); got != want {
		t.Errorf("reorg %+v, want %+v", got, want)
	}
	if got := nextEvent[HeadEvent](t, events); got.Root != other.Root || got.EpochTransition {
		t.Errorf("head %+v, want block %x", got, other.Root)
	}
}

func TestEventsOfALongChain(t *testing.T) {
	blocks := testchain.New(t)
	n := newNode(t, blocks, 40)
	events, stop := n.Subscribe()
	defer stop()
	list := blocks.Extend(blocks.Genesis, 40)
	n.importAll(list...)
	transitions, payloads := map[types.Slot]bool{}, 0
	for {
		event := nextEvent[HeadEvent](t, events)
		// The head's payload comes after its block.
		if event.PayloadChanged {
			if event.Status != forkchoice.Full || event.EpochTransition {
				t.Errorf("payload of the head %+v", event)
			}
			payloads++
			continue
		}
		transitions[event.Slot] = event.EpochTransition
		if event.Root == list[39].Root {
			break
		}
	}
	if payloads == 0 {
		t.Error("no payload of the head")
	}
	for slot, transition := range transitions {
		if want := slot%8 == 0; transition != want {
			t.Errorf("slot %d: epoch transition %t, want %t", slot, transition, want)
		}
	}
}

func TestFinalizedEvent(t *testing.T) {
	blocks := testchain.New(t)
	n := newNode(t, blocks, 40)
	events, stop := n.Subscribe()
	defer stop()
	n.importAll(blocks.Extend(blocks.Genesis, 40)...)
	event := nextEvent[FinalizedEvent](t, events)
	if root, ok, err := n.CanonicalRoot(types.Slot(event.Epoch) * 8); err != nil || !ok || event.Epoch == 0 || root != event.Root {
		t.Errorf("finalized %+v, want the block %x that starts the epoch, %v", event, root, err)
	}
}

// One subscriber cannot hold up the chain, and none is left waiting when it stops.
func TestSubscriptionsEnd(t *testing.T) {
	// This one does not run, so it has no events of its own.
	n := &Chain{ctx: t.Context(), events: events{subscribers: map[chan any]bool{}}}
	slow, stop := n.Subscribe()
	defer stop()
	for range eventBacklog + 1 {
		n.events.send(HeadEvent{})
	}
	for range eventBacklog {
		<-slow
	}
	if _, ok := <-slow; ok {
		t.Error("a subscriber that fell behind goes on")
	}
	stopped, stop := n.Subscribe()
	stop()
	stop()
	if _, ok := <-stopped; ok {
		t.Error("an event after the subscription ended")
	}
}

// Gossip goes only to those who ask for it, as it may be a thousand messages a slot.
func TestGossipSubscriptions(t *testing.T) {
	// This one does not run, so it has no events of its own.
	n := &Chain{ctx: t.Context(), events: events{subscribers: map[chan any]bool{}}}
	plain, stop := n.Subscribe()
	defer stop()
	gossip, stopGossip := n.SubscribeGossip()
	defer stopGossip()
	vote := &izar.SingleAttestation{AttesterIndex: 7}
	n.events.sendGossip(vote)
	n.events.send(HeadEvent{})
	if got := <-plain; got != (HeadEvent{}) {
		t.Errorf("without gossip: %v first, want the head", got)
	}
	if got := <-gossip; got != vote {
		t.Errorf("with gossip: %v first, want the vote", got)
	}
	<-gossip
	// A slot's votes come faster than they can be sent on.
	const votes = 10_000
	for range votes {
		n.events.sendGossip(vote)
	}
	for i := range votes {
		if got := <-gossip; got != vote {
			t.Fatalf("message %d is %v, want a vote", i, got)
		}
	}
}
