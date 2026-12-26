package types

import "math"

// IntervalsPerSlot is how many equal parts a slot has. Each part has its own duties.
const IntervalsPerSlot = 5

// DefaultSlotMs is how long a slot takes on a network whose config does not say.
const DefaultSlotMs = 4000

// SlotClock turns Unix time in milliseconds into a network's slots and intervals. Any time before
// genesis counts as genesis.
type SlotClock struct {
	GenesisTime uint64 // in seconds
	SlotMs      uint64 // a multiple of IntervalsPerSlot
}

// Slot is the slot that ms is in.
func (c SlotClock) Slot(ms uint64) Slot { return Slot(c.sinceGenesis(ms) / c.SlotMs) }

// Interval is which interval of its slot ms is in.
func (c SlotClock) Interval(ms uint64) uint64 { return c.Intervals(ms) % IntervalsPerSlot }

// Intervals is how many whole intervals have passed since genesis.
func (c SlotClock) Intervals(ms uint64) uint64 { return c.sinceGenesis(ms) / c.intervalMs() }

// NextInterval is when the first interval after ms starts: genesis, if ms is before it.
func (c SlotClock) NextInterval(ms uint64) uint64 {
	genesis := c.genesisMs()
	if ms < genesis {
		return genesis
	}
	return genesis + (c.Intervals(ms)+1)*c.intervalMs()
}

func (c SlotClock) intervalMs() uint64 { return c.SlotMs / IntervalsPerSlot }

func (c SlotClock) sinceGenesis(ms uint64) uint64 {
	return ms - min(ms, c.genesisMs())
}

// genesisMs is genesis in milliseconds. One too late to write that way is never reached.
func (c SlotClock) genesisMs() uint64 {
	if c.GenesisTime > math.MaxUint64/1000 {
		return math.MaxUint64
	}
	return c.GenesisTime * 1000
}
