package importer

import (
	"slices"

	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/geanlabs/gean/internal/lean/types"
)

// waiting is something that waits for a block.
type waiting struct {
	block types.Root
	slot  types.Slot // its own
	from  peer.ID
	again func() error
}

// queue holds up to max of them. When it is full the newest go first if keepOld, or else the oldest.
type queue struct {
	max     int
	keepOld bool
	items   []waiting
}

func (q *queue) add(w waiting, finalized types.Slot) {
	q.items = slices.DeleteFunc(q.items, func(w waiting) bool { return w.slot <= finalized })
	q.items = append(q.items, w)
	if len(q.items) <= q.max {
		return
	}
	drop := 0
	for n, w := range q.items {
		if newer := w.slot > q.items[drop].slot; w.slot != q.items[drop].slot && newer == q.keepOld {
			drop = n
		}
	}
	q.items = slices.Delete(q.items, drop, drop+1)
}

func (q *queue) take(block types.Root) (ready []waiting) {
	q.items = slices.DeleteFunc(q.items, func(w waiting) bool {
		if w.block == block {
			ready = append(ready, w)
		}
		return w.block == block
	})
	return ready
}
