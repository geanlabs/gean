package exchange

import (
	"context"
	"errors"
	"sync"

	"github.com/libp2p/go-libp2p/core/peer"
)

// maxConcurrentRequests is how many requests of one protocol may run at once between two nodes, each
// way.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/p2p-interface.md#configs
const maxConcurrentRequests = 2

var errBusy = errors.New("too many requests are waiting")

// gate holds requests to maxConcurrentRequests for each peer and protocol. More wait their turn.
type gate struct {
	// maxWaiting is how many requests of a peer and protocol may wait.
	maxWaiting int

	mu    sync.Mutex
	lanes map[laneKey]*lane
}

type laneKey struct {
	peer     peer.ID
	protocol string
}

type lane struct {
	places chan struct{}
	// users is how many requests run or wait.
	users int
}

func newGate(maxWaiting int) *gate {
	return &gate{maxWaiting: maxWaiting, lanes: map[laneKey]*lane{}}
}

// enter waits for a place. The caller calls leave when it returns nil.
func (g *gate) enter(ctx context.Context, id peer.ID, p *Protocol) error {
	key := laneKey{id, p.Name}
	g.mu.Lock()
	l := g.lanes[key]
	if l == nil {
		l = &lane{places: make(chan struct{}, maxConcurrentRequests)}
		g.lanes[key] = l
	}
	if l.users >= maxConcurrentRequests+g.maxWaiting {
		g.mu.Unlock()
		return errBusy
	}
	l.users++
	g.mu.Unlock()

	select {
	case l.places <- struct{}{}:
		return nil
	case <-ctx.Done():
		g.forget(key, l)
		return ctx.Err()
	}
}

func (g *gate) leave(id peer.ID, p *Protocol) {
	key := laneKey{id, p.Name}
	g.mu.Lock()
	l := g.lanes[key]
	g.mu.Unlock()
	<-l.places
	g.forget(key, l)
}

func (g *gate) forget(key laneKey, l *lane) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if l.users--; l.users == 0 {
		delete(g.lanes, key)
	}
}
