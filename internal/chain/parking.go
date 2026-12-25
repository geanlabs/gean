package chain

import (
	"github.com/geanlabs/gean/internal/p2p/validate"
	"github.com/geanlabs/gean/internal/types"
)

const (
	// parkSlots is how long something waits for a block or payload.
	parkSlots = 4
	// maxParked is how many things wait at once, and maxLargeParked how many of them may be blocks,
	// envelopes or columns, which take megabytes. Nobody has checked their signatures yet.
	maxParked      = 16384
	maxLargeParked = 256
)

// parking holds what waits for a block, or for the payload of one.
type parking struct {
	spots        map[validate.Missing][]spot
	total, large int
}

type spot struct {
	until types.Slot
	large bool
	retry func()
}

// add has retry called when missing arrives. It returns false if there is no place left.
func (p *parking) add(missing validate.Missing, slot types.Slot, large bool, retry func()) bool {
	if p.total >= maxParked || large && p.large >= maxLargeParked {
		return false
	}
	if p.spots == nil {
		p.spots = map[validate.Missing][]spot{}
	}
	p.spots[missing] = append(p.spots[missing], spot{slot + parkSlots, large, retry})
	p.count(large, 1)
	return true
}

func (p *parking) count(large bool, by int) {
	p.total += by
	if large {
		p.large += by
	}
}

// release calls what waited for something, in the order it came.
func (p *parking) release(arrived validate.Missing) {
	spots := p.spots[arrived]
	delete(p.spots, arrived)
	for _, s := range spots {
		p.count(s.large, -1)
	}
	for _, s := range spots {
		s.retry()
	}
}

// prune drops what has waited too long.
func (p *parking) prune(slot types.Slot) {
	for missing, spots := range p.spots {
		kept := spots[:0]
		for _, s := range spots {
			if s.until >= slot {
				kept = append(kept, s)
			} else {
				p.count(s.large, -1)
			}
		}
		clear(spots[len(kept):])
		if len(kept) == 0 {
			delete(p.spots, missing)
		} else {
			p.spots[missing] = kept
		}
	}
}
