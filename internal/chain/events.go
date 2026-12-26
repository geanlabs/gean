package chain

import (
	"context"
	"sync"

	"github.com/geanlabs/gean/internal/forkchoice"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

// The kinds of events are the values that a subscriber gets.
type (
	// HeadEvent is of a block that became the head, or of the head whose payload status changed.
	HeadEvent struct {
		Slot   types.Slot
		Root   types.Root
		Status forkchoice.PayloadStatus
		// PayloadChanged says that the block was the head already.
		PayloadChanged bool
		// Duties of the head's epoch change if PreviousDependentRoot does, and those of the next epoch if
		// CurrentDependentRoot does.
		PreviousDependentRoot, CurrentDependentRoot types.Root
		// EpochTransition says that the last head was of an earlier epoch.
		EpochTransition, Optimistic bool
	}
	// ReorgEvent is of a new head that is not on the old one.
	ReorgEvent struct {
		Slot             types.Slot
		OldHead, NewHead types.Root
		// Depth is how many slots the old head was after the last block that both have.
		Depth      types.Slot
		Optimistic bool
	}
	// BlockEvent is of an imported block.
	BlockEvent struct {
		Slot types.Slot
		Root types.Root
		// Bid is nil for a block of Fulu.
		Bid        *izar.ExecutionPayloadBid
		Optimistic bool
	}
	// PayloadEvent is of an imported payload, whose blobs are available.
	PayloadEvent struct {
		Slot         types.Slot
		Root         types.Root
		BuilderIndex types.BuilderIndex
		BlockHash    types.Hash32
		Optimistic   bool
	}
	// ConfirmedEvent is of the fast confirmation rule, whether or not it confirmed another block.
	ConfirmedEvent struct {
		Slot        types.Slot
		Root        types.Root
		CurrentSlot types.Slot
	}
	// FinalizedEvent is of a new finalized checkpoint.
	FinalizedEvent struct {
		izar.Checkpoint
		Optimistic bool
	}
)

// eventBacklog is how many events a subscriber may be behind.
const eventBacklog = 256

// gossipBacklog is that of a subscriber that also gets gossip. The votes of a slot come nearly at once.
const gossipBacklog = 16384

type events struct {
	mu sync.Mutex
	// subscribers are by whether they get gossip messages.
	subscribers map[chan any]bool
}

// Subscribe returns a channel with the events from now on, until stop is called. The channel is closed if
// its reader falls too far behind, or the chain stops.
func (c *Chain) Subscribe() (subscriber <-chan any, stop func()) { return c.subscribe(false) }

// SubscribeGossip is Subscribe, and the channel also has every message that passed the gossip checks, or
// that this node's validators made, as the pointer to its container that Receive took.
func (c *Chain) SubscribeGossip() (subscriber <-chan any, stop func()) { return c.subscribe(true) }

func (c *Chain) subscribe(gossip bool) (subscriber <-chan any, stop func()) {
	backlog := eventBacklog
	if gossip {
		backlog = gossipBacklog
	}
	ch := make(chan any, backlog)
	c.events.mu.Lock()
	defer c.events.mu.Unlock()
	c.events.subscribers[ch] = gossip
	cancel := context.AfterFunc(c.ctx, func() { c.events.drop(ch) })
	return ch, func() {
		cancel()
		c.events.drop(ch)
	}
}

func (e *events) drop(ch chan any) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, ok := e.subscribers[ch]; ok {
		delete(e.subscribers, ch)
		close(ch)
	}
}

func (e *events) send(event any) { e.deliver(event, false) }

// sendGossip sends a message that passed the gossip checks to those who get them.
func (e *events) sendGossip(message any) { e.deliver(message, true) }

func (e *events) deliver(event any, gossip bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for ch, getsGossip := range e.subscribers {
		if gossip && !getsGossip {
			continue
		}
		select {
		case ch <- event:
		default:
			delete(e.subscribers, ch)
			close(ch)
		}
	}
}

// tellChanges sends the events of a view that follows another.
func (c *Chain) tellChanges(before, after *view) {
	store := c.Importer.ForkChoice()
	if before.head != after.head {
		if before.head.Root != after.head.Root && !after.recent[before.head.Root] {
			// Blocks that were finalized away are not on the new chain either.
			common := after.finalizedSlot
			for root := range store.Ancestors(before.head.Root) {
				if after.recent[root] {
					common, _ = store.Slot(root)
					break
				}
			}
			c.events.send(ReorgEvent{
				Slot: after.headSlot, OldHead: before.head.Root, NewHead: after.head.Root,
				Depth: before.headSlot - min(before.headSlot, common), Optimistic: after.optimistic,
			})
		}
		epoch := transition.ComputeEpochAtSlot(c.Config, after.headSlot)
		event := HeadEvent{
			Slot: after.headSlot, Root: after.head.Root, Status: after.head.Status, Optimistic: after.optimistic,
			EpochTransition: epoch > transition.ComputeEpochAtSlot(c.Config, before.headSlot),
			PayloadChanged:  before.head.Root == after.head.Root,
		}
		event.PreviousDependentRoot, _ = store.DependentRoot(after.head.Root, epoch)
		event.CurrentDependentRoot, _ = store.DependentRoot(after.head.Root, epoch+1)
		c.events.send(event)
	}
	if before.finalized != after.finalized {
		c.events.send(FinalizedEvent{after.finalized, after.optimistic})
	}
}
