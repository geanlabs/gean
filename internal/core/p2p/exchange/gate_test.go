package exchange

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"
)

func TestGate(t *testing.T) {
	g := newGate(1)
	p := &Protocol{Name: "test"}
	ctx, cancel := context.WithCancel(t.Context())
	for range maxConcurrentRequests {
		if err := g.enter(ctx, "a", p); err != nil {
			t.Fatal(err)
		}
	}
	waiting := make(chan error)
	go func() { waiting <- g.enter(ctx, "a", p) }()
	for {
		g.mu.Lock()
		users := g.lanes[laneKey{"a", "test"}].users
		g.mu.Unlock()
		if users == maxConcurrentRequests+1 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if err := g.enter(ctx, "a", p); !errors.Is(err, errBusy) {
		t.Errorf("one too many: %v, want %v", err, errBusy)
	}
	if err := g.enter(ctx, "b", p); err != nil {
		t.Errorf("another peer: %v", err)
	}
	g.leave("a", p)
	if err := <-waiting; err != nil {
		t.Errorf("the one that waited: %v", err)
	}
	go func() { waiting <- g.enter(ctx, "a", p) }()
	cancel()
	if err := <-waiting; err != nil && !errors.Is(err, context.Canceled) {
		t.Errorf("canceled: %v", err)
	}
	for _, id := range []peer.ID{"a", "a", "b"} {
		g.leave(id, p)
	}
	if len(g.lanes) != 0 {
		t.Errorf("%d lanes left", len(g.lanes))
	}
}
