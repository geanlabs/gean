package chain

import "github.com/geanlabs/gean/internal/lean/types"

// What happens in each interval of a slot. Validators vote in interval 1, and aggregators prove votes
// in interval 2.
const (
	proposeInterval = 0
	safeInterval    = 3
	acceptInterval  = 4
)

// Tick moves the chain's clock on to interval intervals since genesis. proposing says that a validator
// of this node is about to propose, whose block then has the newest votes.
func (c *Chain) Tick(intervals uint64, proposing bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	// After a pause only the last slot matters.
	if intervals > c.intervals+types.IntervalsPerSlot {
		c.intervals = intervals - types.IntervalsPerSlot
	}
	for c.intervals < intervals {
		c.intervals++
		switch interval := c.intervals % types.IntervalsPerSlot; {
		case interval == proposeInterval && proposing && c.intervals == intervals, interval == acceptInterval:
			c.known.take(&c.fresh)
			if err := c.updateHead(); err != nil {
				return err
			}
		case interval == safeInterval:
			// Only votes that came in this slot count, so that the safe block does not move on without
			// validators who are there now.
			threshold := (2*len(c.network.Validators) + 2) / 3
			c.safe = c.tree.Head(c.from(), c.fresh.heads(), threshold)
		}
	}
	return nil
}
