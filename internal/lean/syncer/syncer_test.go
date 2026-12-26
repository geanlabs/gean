package syncer

import (
	"context"
	"encoding/binary"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/geanlabs/gean/internal/core/p2p/exchange"
	"github.com/geanlabs/gean/internal/core/p2p/host"
	"github.com/geanlabs/gean/internal/lean/chain"
	"github.com/geanlabs/gean/internal/lean/importer"
	"github.com/geanlabs/gean/internal/lean/leantest"
	"github.com/geanlabs/gean/internal/lean/p2p"
	"github.com/geanlabs/gean/internal/lean/types"
)

// slot is short, for peers to ask each other for their status often.
const slot = 100 * time.Millisecond

type node struct {
	*chain.Chain
	host     *host.Host
	network  *p2p.Service
	syncer   *Syncer
	importer *importer.Importer
}

// start returns a node that syncs in windows of 3 slots once run is called.
func start(t *testing.T, n *leantest.Network, h *host.Host) *node {
	c := n.Open(t)
	network := p2p.New(t.Context(), h, c, slot)
	s, i := New(t.Context(), c, network, slot, func(types.ValidatorIndex) bool { return false })
	s.poll, s.window, s.maxAncestors = 10*time.Millisecond, 3, 2
	return &node{c, h, network, s, i}
}

func (n *node) run(t *testing.T) {
	ctx, cancel := context.WithCancel(n.syncer.ctx)
	n.syncer.ctx = ctx
	done := make(chan struct{})
	go func() { defer close(done); n.syncer.Run() }()
	t.Cleanup(func() { cancel(); <-done })
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%s: not after 10 seconds", what)
		}
	}
}

func (n *node) knows(t *testing.T, id peer.ID, head types.Checkpoint) {
	t.Helper()
	eventually(t, "the peer's head is known", func() bool {
		for _, p := range n.network.Peers() {
			if p.ID == id && p.Head == head {
				return true
			}
		}
		return false
	})
}

func networkHead(t *testing.T, n *node) types.Slot {
	t.Helper()
	head, err := n.syncer.NetworkHead()
	if err != nil {
		t.Fatal(err)
	}
	return head
}

func TestCatchUp(t *testing.T) {
	t.Parallel()
	n := leantest.New(t, 4, 31)
	hosts := leantest.Hosts(t, 2)
	ours, theirs := start(t, n, hosts[0]), start(t, n, hosts[1])
	n.Extend(t, theirs.Chain, 5)
	// Slots with no block, and a window with none at all.
	leantest.Tick(t, 12, theirs.Chain)
	n.Propose(t, theirs.Chain, 12)
	leantest.Tick(t, 12, ours.Chain)
	leantest.Connect(t, hosts[0], hosts[1])
	ours.knows(t, hosts[1].PeerID(), theirs.Status().Head)
	if got := networkHead(t, ours); got != 12 {
		t.Errorf("network head %d", got)
	}
	ours.run(t)
	eventually(t, "it caught up", func() bool { return ours.Status().Head == theirs.Status().Head })
	if got := networkHead(t, ours); got != 0 {
		t.Errorf("network head %d of a peer that has nothing new", got)
	}
}

// The peer's chain leaves ours further back than a lookup goes.
func TestCatchUpFork(t *testing.T) {
	t.Parallel()
	n := leantest.New(t, 4, 31)
	hosts := leantest.Hosts(t, 2)
	ours, theirs := start(t, n, hosts[0]), start(t, n, hosts[1])
	n.Extend(t, ours.Chain, 4)
	for slot := types.Slot(5); slot < 12; slot++ {
		leantest.Tick(t, slot, theirs.Chain)
		n.Propose(t, theirs.Chain, slot)
	}
	leantest.Tick(t, 11, ours.Chain)
	// Ours goes on to slot 9, so that what is asked for first starts in the middle of the peer's chain.
	n.Propose(t, ours.Chain, 9)
	leantest.Connect(t, hosts[0], hosts[1])
	ours.run(t)
	head := theirs.Status().Head.Root
	eventually(t, "it has the peer's chain", func() bool {
		here, err := ours.Has(head)
		if err != nil {
			t.Fatal(err)
		}
		return here
	})
}

func TestLookUp(t *testing.T) {
	t.Parallel()
	n := leantest.New(t, 4, 15)
	hosts := leantest.Hosts(t, 3)
	ours, theirs, other := start(t, n, hosts[0]), start(t, n, hosts[1]), start(t, n, hosts[2])
	leantest.Tick(t, 3, ours.Chain)
	leantest.Connect(t, hosts[0], hosts[1])
	leantest.Connect(t, hosts[0], hosts[2])
	ours.knows(t, hosts[1].PeerID(), theirs.Status().Head)
	ours.knows(t, hosts[2].PeerID(), other.Status().Head)
	blocks := n.Extend(t, theirs.Chain, 3)

	// The one that sends the last block does not have the others.
	if err := ours.importer.Block(hosts[2].PeerID(), blocks[2]); err == nil {
		t.Error("imported a block without its parent")
	}
	eventually(t, "it has the block", func() bool { return ours.Status().Head.Slot == 3 })
	if ours.syncer.isCooling(hosts[2].PeerID()) {
		t.Error("a peer is left alone for what it does not have")
	}
	if ours.syncer.isCooling(hosts[1].PeerID()) {
		t.Error("the peer that has the blocks is left alone")
	}
}

// fake is a peer that says its head is at a slot, and that answers a request for blocks from a slot on with
// what blocks returns.
func fake(t *testing.T, h *host.Host, genesis, head types.Checkpoint, blocks func(start types.Slot) []*types.SignedBlock) {
	status := types.Status{Finalized: genesis, Head: head}
	e := exchange.New(h, exchange.Limits{Answer: 1 << 30, Rate: 1 << 30, Burst: 1 << 30})
	e.Handle(t.Context(), &exchange.Protocol{ID: "/leanconsensus/req/status/1/ssz_snappy", Name: "status", RequestSize: 80}, func(peer.ID, []byte) exchange.Answer {
		return func(yield func(exchange.Chunk, error) bool) {
			payload, err := status.MarshalSSZ()
			yield(exchange.Chunk{Payload: payload}, err)
		}
	})
	e.Handle(t.Context(), &exchange.Protocol{ID: "/leanconsensus/req/blocks_by_range/1/ssz_snappy", Name: "blocks_by_range", RequestSize: 16}, func(_ peer.ID, request []byte) exchange.Answer {
		return func(yield func(exchange.Chunk, error) bool) {
			for _, b := range blocks(types.Slot(binary.LittleEndian.Uint64(request))) {
				payload, err := b.MarshalSSZ()
				if !yield(exchange.Chunk{Payload: payload}, err) {
					return
				}
			}
		}
	})
}

// A peer may send less than what was asked for, and has to be asked again.
func TestShortAnswers(t *testing.T) {
	t.Parallel()
	n := leantest.New(t, 4, 15)
	hosts := leantest.Hosts(t, 2)
	ours, theirs := start(t, n, hosts[0]), n.Open(t)
	blocks := n.Extend(t, theirs, 3)
	leantest.Tick(t, 3, ours.Chain)
	ours.syncer.window = 64
	fake(t, hosts[1], ours.Status().Head, theirs.Status().Head, func(start types.Slot) []*types.SignedBlock {
		if start > 3 {
			return nil
		}
		return blocks[start-1 : start]
	})
	leantest.Connect(t, hosts[0], hosts[1])
	ours.run(t)
	eventually(t, "it caught up", func() bool { return ours.Status().Head == theirs.Status().Head })
}

func TestLiars(t *testing.T) {
	t.Parallel()
	n := leantest.New(t, 4, 15)
	hosts := leantest.Hosts(t, 4)
	ours, theirs := start(t, n, hosts[0]), start(t, n, hosts[1])
	blocks := n.Extend(t, theirs.Chain, 2)
	leantest.Tick(t, 3, ours.Chain)
	genesis := ours.Status().Head
	forged := *blocks[0]
	forged.Proof.Proof = blocks[1].Proof.Proof
	bad, future := hosts[2], hosts[3]
	badHead, futureHead := types.Checkpoint{Root: types.Root{9}, Slot: 3}, types.Checkpoint{Root: types.Root{9}, Slot: 9}
	fake(t, bad, genesis, badHead, func(start types.Slot) []*types.SignedBlock {
		if start > 1 {
			return nil
		}
		return []*types.SignedBlock{&forged}
	})
	fake(t, future, genesis, futureHead, func(types.Slot) []*types.SignedBlock { return nil })
	leantest.Connect(t, hosts[0], bad)
	leantest.Connect(t, hosts[0], future)
	ours.knows(t, bad.PeerID(), badHead)
	ours.knows(t, future.PeerID(), futureHead)
	if got := networkHead(t, ours); got != 3 {
		t.Errorf("network head %d", got)
	}
	ours.run(t)
	eventually(t, "the one with a forged block is gone", func() bool { return bad.ConnectedPeers() == 0 })
	if future.ConnectedPeers() != 1 {
		t.Error("the one with a head in the future is gone")
	}
	// Now its head may be, and it does not send it.
	leantest.Tick(t, 9, ours.Chain)
	eventually(t, "it is left alone", func() bool { return ours.syncer.isCooling(future.PeerID()) })
	if got := networkHead(t, ours); got != 0 {
		t.Errorf("network head %d of a peer that lies", got)
	}
	if future.ConnectedPeers() != 1 {
		t.Error("a peer without the blocks is disconnected")
	}
}
