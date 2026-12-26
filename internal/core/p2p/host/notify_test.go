package host

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/geanlabs/gean/internal/core/p2p/memnet"
)

// newHosts returns two hosts that can dial each other.
func newHosts(t *testing.T) (hosts [2]*Host) {
	t.Helper()
	net := memnet.New()
	t.Cleanup(func() { _ = net.Close() })
	for i, key := range []string{"01", "02"} {
		path := filepath.Join(t.TempDir(), "node.key")
		if err := os.WriteFile(path, []byte(strings.Repeat(key, 32)), 0o600); err != nil {
			t.Fatal(err)
		}
		h, err := New(t.Context(), Config{NodeKeyPath: path, Network: net, SeenTTL: time.Minute})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(h.Close)
		hosts[i] = h
	}
	return hosts
}

// Every time that a peer connects is handled anew, however soon after the last.
func TestPeerHandlerFollowsConnection(t *testing.T) {
	hosts := newHosts(t)
	began, ended := make(chan bool, 10), make(chan peer.ID, 10)
	id, info := hosts[1].PeerID(), peer.AddrInfo{ID: hosts[1].PeerID(), Addrs: hosts[1].Addrs()}
	next := func(what string, received func() bool) {
		t.Helper()
		if !received() {
			t.Fatalf("no %s", what)
		}
	}
	handled := func() bool {
		select {
		case <-began:
			return true
		case <-time.After(10 * time.Second):
			return false
		}
	}
	gone := func() bool {
		select {
		case got := <-ended:
			return got == id
		case <-time.After(10 * time.Second):
			return false
		}
	}

	if err := hosts[0].ConnectPeer(t.Context(), info); err != nil {
		t.Fatal(err)
	}
	// It is handled though it connected first.
	hosts[0].SetPeerHandler(func(ctx context.Context, id peer.ID, outbound bool) {
		began <- outbound
		<-ctx.Done()
		ended <- id
	})
	if outbound := <-began; !outbound {
		t.Error("a dialed peer is not outbound")
	}
	for range 20 {
		if err := hosts[0].Disconnect(id); err != nil {
			t.Fatal(err)
		}
		next("end of the handler", gone)
		if err := hosts[0].ConnectPeer(t.Context(), info); err != nil {
			t.Fatal(err)
		}
		next("handler of a peer that is back", handled)
	}

	hosts[1].Close()
	next("end of the handler of a peer that closed", gone)
}

func TestBan(t *testing.T) {
	hosts := newHosts(t)
	bad, good := hosts[1], hosts[0]
	info := func(h *Host) peer.AddrInfo { return peer.AddrInfo{ID: h.PeerID(), Addrs: h.Addrs()} }
	if err := good.ConnectPeer(t.Context(), info(bad)); err != nil {
		t.Fatal(err)
	}
	if err := good.Ban(bad.PeerID()); err != nil {
		t.Fatal(err)
	}
	if err := good.ConnectPeer(t.Context(), info(bad)); !errors.Is(err, errBanned) {
		t.Errorf("dialed a banned peer: %v", err)
	}
	handled := make(chan peer.ID, 2)
	good.SetPeerHandler(func(_ context.Context, id peer.ID, _ bool) { handled <- id })
	alone := func(h *Host) {
		t.Helper()
		for end := time.Now().Add(10 * time.Second); len(h.host.Network().Peers()) > 0; time.Sleep(time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal("a banned peer is connected")
			}
		}
	}
	alone(bad)
	_ = bad.ConnectPeer(t.Context(), info(good)) // It may be closed before it is up.
	alone(bad)
	alone(good)
	if len(handled) > 0 || good.ConnectedPeers() > 0 {
		t.Error("took a banned peer that dialed in")
	}

	good.connectedMu.Lock()
	good.banned[bad.PeerID()] = time.Now()
	good.connectedMu.Unlock()
	if err := bad.ConnectPeer(t.Context(), info(good)); err != nil {
		t.Fatal(err)
	}
	select {
	case <-handled:
	case <-time.After(10 * time.Second):
		t.Error("the ban does not end")
	}
}
