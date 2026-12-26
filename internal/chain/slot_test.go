package chain

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/geanlabs/gean/internal/core/clock"
	"github.com/geanlabs/gean/internal/p2p/validate"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/testing/testchain"
)

// jumpingClock moves on by a slot right after it is read for the last time that left counts.
type jumpingClock struct {
	*clock.Fake
	left atomic.Int32
	slot time.Duration
}

func (c *jumpingClock) Now() time.Time {
	now := c.Fake.Now()
	if c.left.Add(-1) == 0 {
		c.Advance(c.slot)
	}
	return now
}

// A slot that starts while the chain does what is due in the one before is not left out.
func TestSlotStartsDuringTheLast(t *testing.T) {
	blocks := testchain.New(t)
	// The chain reads the clock when it is made, when a slot starts, and to see if there is time to confirm a block.
	for reads := int32(2); reads <= 3; reads++ {
		n := newNodeWith(t, blocks, 0, testchain.NewEngine(blocks.Config), testchain.AnySignature, func(o *Options) {
			c := &jumpingClock{Fake: o.Clock.(*clock.Fake), slot: time.Duration(o.Config.SlotDurationMs) * time.Millisecond}
			c.left.Store(reads)
			o.Clock = c
		})
		n.eventually("slot 1 began", func() (began bool) {
			if err := n.Do(t.Context(), func(*validate.Checker) {
				began = n.Importer.ForkChoice().CurrentSlot() == types.Slot(1)
			}); err != nil {
				t.Fatal(err)
			}
			return began
		})
	}
}
