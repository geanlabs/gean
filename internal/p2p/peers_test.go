package p2p

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/p2p/enode"
	"github.com/ethereum/go-ethereum/p2p/enr"
	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/geanlabs/gean/internal/core/p2p/exchange"
	"github.com/geanlabs/gean/internal/core/p2p/host"
	"github.com/geanlabs/gean/internal/types"
)

// eventually waits for something that another goroutine does.
func eventually(t testing.TB, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !done(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("waited in vain for %s", what)
		}
	}
}

var quick = timing{
	greeting: 50 * time.Millisecond, check: 30 * time.Millisecond, status: 60 * time.Millisecond,
	settle: 200 * time.Millisecond, goodbye: time.Second,
}

// pair is two connected services that check on each other often. The first dialed.
type pair struct {
	hosts    [2]*host.Host
	nodes    [2]*testNode
	services [2]*Service
	genesis  time.Time
}

func newPair(t *testing.T, change func(*pair)) *pair {
	t.Helper()
	config := testConfig(t)
	p := &pair{hosts: newHosts(t, config)}
	for i := range p.nodes {
		p.nodes[i] = newTestNode(t, config)
	}
	change(p)
	for i := range p.services {
		if p.nodes[i] != nil {
			p.services[i] = New(t.Context(), config, p.hosts[i], genesisRoot, p.genesis, p.nodes[i])
			p.services[i].timing = quick
		}
	}
	if err := p.hosts[0].ConnectPeer(t.Context(), peer.AddrInfo{ID: p.hosts[1].PeerID(), Addrs: p.hosts[1].Addrs()}); err != nil {
		t.Fatal(err)
	}
	return p
}

func (p *pair) connected() bool {
	return p.hosts[0].ConnectedPeers() > 0 || p.hosts[1].ConnectedPeers() > 0
}

// Each learns what the other says of itself, and what of it changes.
func TestPeersAreKnown(t *testing.T) {
	p := newPair(t, func(*pair) {})
	knows := func(i int, head types.Slot, columns int) func() bool {
		return func() bool {
			peers := p.services[i].Peers()
			return len(peers) == 1 && peers[0].ID == p.hosts[1-i].PeerID() && peers[0].Status.HeadSlot == head &&
				len(peers[0].Columns) == columns && slices.IsSorted(peers[0].Columns)
		}
	}
	eventually(t, "the dialer to know its peer", knows(0, 6, 4))
	eventually(t, "the other to know the dialer", knows(1, 6, 4))

	p.nodes[1].set(func(n *testNode) {
		n.status.HeadSlot = 9
		n.metaData.SeqNumber, n.metaData.CustodyGroupCount = 4, 128
	})
	eventually(t, "the changes to arrive", knows(0, 9, 128))

	p.hosts[1].Close()
	eventually(t, "the peer to be forgotten", func() bool { return len(p.services[0].Peers()) == 0 })
}

func TestUselessPeersAreDisconnected(t *testing.T) {
	for name, change := range map[string]func(*pair){
		"another fork digest":          func(p *pair) { p.nodes[1].status.ForkDigest = types.ForkDigest{1} },
		"another finalized block":      func(p *pair) { p.nodes[0].conflicts = true },
		"the dialer's finalized block": func(p *pair) { p.nodes[1].conflicts = true },
		"impossible custody":           func(p *pair) { p.nodes[1].metaData.CustodyGroupCount = 129 },
		"a peer that is no node":       func(p *pair) { p.nodes[1], p.genesis = nil, time.Now().Add(time.Hour) },
		"a dialer that is no node":     func(p *pair) { p.nodes[0] = nil },
	} {
		t.Run(name, func(t *testing.T) {
			p := newPair(t, change)
			eventually(t, "the peer to go", func() bool { return !p.connected() })
		})
	}
}

// Before genesis, a peer that answers with an error may not be ready yet.
func TestPeerWithoutStatusStaysUntilGenesis(t *testing.T) {
	p := newPair(t, func(p *pair) {
		p.genesis = time.Now().Add(time.Second)
		p.nodes[1] = nil
		exchange.New(p.hosts[1], limits).Handle(t.Context(), statusProtocol.wire(testConfig(t)), func(peer.ID, []byte) exchange.Answer {
			return func(yield func(exchange.Chunk, error) bool) { yield(exchange.Chunk{}, errors.New("not ready")) }
		})
	})
	eventually(t, "the peer to connect", p.connected)
	eventually(t, "the peer to go", func() bool { return !p.connected() })
	if time.Now().Before(p.genesis) {
		t.Fatal("the peer went before genesis")
	}
}

// At a change of fork digest, a peer whose clock is behind still has the old one for a moment.
func TestPeerThatIsLateToForkStays(t *testing.T) {
	p := newPair(t, func(*pair) {})
	eventually(t, "the peers to know each other", func() bool { return len(p.services[0].Peers()) == 1 && len(p.services[1].Peers()) == 1 })
	fork := func(n *testNode) { n.status.ForkDigest = types.ForkDigest{1} }
	p.nodes[0].set(fork)
	time.Sleep(quick.settle / 2)
	p.nodes[1].set(fork)
	time.Sleep(3 * quick.settle)
	for i, s := range p.services {
		if peers := s.Peers(); len(peers) != 1 || peers[0].Status.ForkDigest != (types.ForkDigest{1}) {
			t.Errorf("service %d has peers %+v", i, peers)
		}
	}
}

func TestRecord(t *testing.T) {
	config := testConfig(t)
	path := filepath.Join(t.TempDir(), "node.key")
	if err := os.WriteFile(path, []byte(strings.Repeat("03", 32)), 0o600); err != nil {
		t.Fatal(err)
	}
	h, err := host.New(t.Context(), host.Config{NodeKeyPath: path, SeenTTL: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.Close)
	node := newTestNode(t, config)
	s := New(t.Context(), config, h, genesisRoot, time.Time{}, node)
	digests := [2]types.ForkDigest{config.ComputeForkDigest(genesisRoot, 0), config.ComputeForkDigest(genesisRoot, 1)}
	version := config.ForkVersion(types.Izar)

	if err := s.UpdateRecord(0); err != nil {
		t.Fatal(err)
	}
	if err := h.StartDiscovery(0, net.IPv4(127, 0, 0, 1), nil, s.Admits); err != nil {
		t.Fatal(err)
	}
	check := func(eth2, nfd []byte) {
		t.Helper()
		record := h.Node()
		for key, want := range map[string][]byte{"eth2": eth2, "nfd": nfd, "attnets": {1, 0, 0, 0, 0, 0, 0, 0}, "cgc": {4}} {
			var got []byte
			if err := record.Load(enr.WithEntry(key, &got)); err != nil || !slices.Equal(got, want) {
				t.Errorf("%s is %x, %v, want %x", key, got, err, want)
			}
		}
	}
	// The blob limit changes at epoch 1, without a new fork version.
	check(slices.Concat(digests[0][:], version[:], []byte{1, 0, 0, 0, 0, 0, 0, 0}), digests[1][:])
	node.set(func(n *testNode) { n.status.ForkDigest = digests[0] })
	if !s.Admits(h.Node()) {
		t.Error("a node of this chain is not admitted")
	}

	if err := s.UpdateRecord(1); err != nil {
		t.Fatal(err)
	}
	check(slices.Concat(digests[1][:], version[:], slices.Repeat([]byte{0xff}, 8)), make([]byte, 4))
	if s.Admits(h.Node()) {
		t.Error("a node with another fork digest is admitted")
	}
	if bare := enode.SignNull(new(enr.Record), enode.ID{1}); s.Admits(bare) {
		t.Error("a node without an eth2 entry is admitted")
	}
}
