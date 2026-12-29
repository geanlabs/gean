package chain

import (
	"testing"
	"time"

	"github.com/geanlabs/gean/internal/p2p/validate"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/versioned"
	"github.com/geanlabs/gean/testing/testchain"
)

// prepared returns the head's state at the start of a slot's epoch if it was prepared, and waits for it.
func (n *testNode) prepared(slot types.Slot) *versioned.State {
	n.t.Helper()
	var state func() (*versioned.State, error)
	if err := n.Do(n.t.Context(), func(*validate.Checker) {
		state = n.Importer.Prepared(n.Importer.ForkChoice().Head().Root, slot)
	}); err != nil {
		n.t.Fatal(err)
	}
	if state == nil {
		return nil
	}
	s, err := state()
	if err != nil {
		n.t.Fatal(err)
	}
	return s
}

// An epoch is prepared once the last slot before it has a block, or two thirds of that slot are over, but not by a node
// that syncs.
func TestPrepareEpoch(t *testing.T) {
	blocks := testchain.New(t)
	epoch := types.Slot(blocks.Config.SlotsPerEpoch)
	chain := blocks.Extend(blocks.Genesis, 2*int(epoch))
	twoThirds := time.Duration(blocks.Config.SlotDurationMs*2/3) * time.Millisecond

	t.Run("each epoch", func(t *testing.T) {
		n := newNode(t, blocks, epoch-1)
		n.importAll(chain[:epoch-2]...)
		if n.prepared(epoch) != nil {
			t.Error("prepared before the last slot's block")
		}
		n.importAll(chain[epoch-2])
		state := n.prepared(epoch)
		if state == nil {
			t.Fatal("not prepared once the last slot had its block")
		}
		n.nextSlot()
		n.eventually("the next slot", func() bool { return n.CurrentSlot() == epoch })
		if s, err := n.stateAt(t.Context(), chain[epoch-2].Root, epoch); err != nil || s != state {
			t.Errorf("duties do not use the prepared state: %v", err)
		}
		n.importAll(chain[epoch-1])
		n.waitForHead(chain[epoch-1])
		n.clock.Advance(time.Duration(uint64(epoch-1)*n.Config.SlotDurationMs) * time.Millisecond)
		n.eventually("the last one is done", func() (done bool) {
			if err := n.Do(t.Context(), func(*validate.Checker) { done = !n.preparing }); err != nil {
				t.Fatal(err)
			}
			return done
		})
		n.importAll(chain[epoch : 2*epoch-1]...)
		if n.prepared(2*epoch) == nil {
			t.Error("the epoch after it is not prepared")
		}
	})
	t.Run("no block in the last slot", func(t *testing.T) {
		n := newNode(t, blocks, epoch-1)
		n.importAll(chain[:epoch-2]...)
		n.clock.Advance(twoThirds)
		n.eventually("prepared", func() bool { return n.prepared(epoch) != nil })
	})
	t.Run("a late block", func(t *testing.T) {
		n := newNode(t, blocks, epoch)
		n.importAll(chain[:epoch-1]...)
		if n.prepared(epoch) == nil {
			t.Error("not prepared")
		}
	})
	t.Run("a late block while another head is prepared", func(t *testing.T) {
		n := newNode(t, blocks, epoch-1)
		n.importAll(chain[:epoch-2]...)
		if err := n.Do(t.Context(), func(*validate.Checker) {
			n.prepareEpoch(epoch)
			// The preparation cannot end before this does.
			if err := n.Importer.OnBlock(&versioned.Block{Izar: chain[epoch-2].Signed}); err != nil {
				t.Error(err)
			}
			n.prepareEpoch(epoch)
		}); err != nil {
			t.Fatal(err)
		}
		n.eventually("prepared", func() bool { return n.prepared(epoch) != nil })
	})
	t.Run("a node that syncs", func(t *testing.T) {
		// The head is too old for fast confirmation, which would ask for the state itself.
		n := newNode(t, blocks, 3*epoch-1)
		n.importAll(chain[:epoch-1]...)
		if err := n.Do(t.Context(), func(*validate.Checker) { n.prepareEpoch(3 * epoch) }); err != nil {
			t.Fatal(err)
		}
		if n.prepared(epoch) != nil || n.prepared(3*epoch) != nil {
			t.Error("prepared an epoch for an old head")
		}
	})
}
