package duties

import (
	"github.com/geanlabs/gean/internal/core/logger"
	"github.com/geanlabs/gean/internal/lean/types"
)

const (
	// maxLag is how many slots the head may trail the clock, and maxLead how many it may trail the heads of
	// peers. Beyond both, the node is syncing.
	maxLag, maxLead = 4, 1
	// slack is how far below maxLag the head has to get for syncing to be over, so that it does not start
	// and stop from slot to slot.
	slack = 2
	// patience is for how many slots a node goes by peers whose blocks never come.
	patience = 16
)

// gate tells whether the node knows the chain well enough to vote and propose. What it would say while it
// syncs helps nobody. But when the head trails the clock only because nobody proposes, validators have to
// go on, or nobody ever will.
type gate struct {
	syncing bool
	head    types.Slot
	// waited is in how many slots peers were ahead since the head last moved.
	waited int
}

// update is called once a slot. network is the highest head of peers that is not here, or 0. It returns
// whether the node is syncing.
func (g *gate) update(now, head, network types.Slot) bool {
	if head != g.head {
		g.head, g.waited = head, 0
	}
	lag := types.Slot(maxLag)
	if g.syncing {
		lag -= slack
	}
	behind := now > head+lag && network > head+maxLead
	if behind {
		g.waited++
	}
	syncing := behind && g.waited <= patience
	if syncing != g.syncing {
		logger.Info(logger.Sync, "syncing %t: slot %d, head at slot %d, peers at %d", syncing, now, head, network)
	} else if behind && g.waited == patience+1 {
		logger.Warn(logger.Sync, "peers say their head is at slot %d, but do not send it: going on from slot %d", network, head)
	}
	g.syncing = syncing
	return syncing
}
