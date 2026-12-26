package chain

import "github.com/geanlabs/gean/internal/lean/types"

// What happens in each interval of a slot. Validators propose in interval 0 and vote in interval 1, and aggregators prove votes
// in interval 2.
const (
	safeInterval   = 3
	acceptInterval = 4
)

// Tick moves the chain's clock on to interval intervals since genesis.
func (c *Chain) Tick(intervals uint64) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	// After a pause only the last slot matters.
	if intervals > c.intervals+types.IntervalsPerSlot {
		c.intervals = intervals - types.IntervalsPerSlot
	}
	for c.intervals < intervals {
		c.intervals++
		switch c.intervals % types.IntervalsPerSlot {
		case acceptInterval:
			if err := c.acceptVotes(); err != nil {
				return err
			}
		case safeInterval:
			// Only votes that came in this slot count, so that the safe block does not move on without
			// validators who are there now.
			threshold := (2*len(c.network.Validators) + 2) / 3
			c.safe = c.tree.Head(c.from(), c.fresh.heads(), threshold)
		}
	}
	return nil
}

// AcceptVotes has the votes that came since interval 4 count for the head now.
func (c *Chain) AcceptVotes() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.acceptVotes()
}

func (c *Chain) acceptVotes() error {
	c.known.take(&c.fresh)
	return c.updateHead()
}
