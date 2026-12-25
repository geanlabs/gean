package host

import (
	"context"
	"crypto/rand"
	"strings"
	"testing"

	"github.com/libp2p/go-libp2p"
	mplex "github.com/libp2p/go-libp2p-mplex"
	libp2pcrypto "github.com/libp2p/go-libp2p/core/crypto"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/p2p/muxer/yamux"
	"github.com/multiformats/go-multiaddr"
)

// Another client may reach a host over either transport, and with either
// multiplexer on TCP. This needs real sockets, on the loopback interface.
func TestTransports(t *testing.T) {
	key, _, err := libp2pcrypto.GenerateSecp256k1Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	h, err := newLibP2PHost(key, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()

	tests := []struct {
		name, transport, muxer string
		option                 libp2p.Option
	}{
		{"quic", "/quic-v1", "", libp2p.DefaultMuxers},
		{"tcp with mplex", "/tcp/", mplex.ID, libp2p.Muxer(mplex.ID, mplex.DefaultTransport)},
		{"tcp with yamux", "/tcp/", yamux.ID, libp2p.Muxer(yamux.ID, yamux.DefaultTransport)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			other, err := libp2p.New(libp2p.NoListenAddrs, tt.option)
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()
			info := peer.AddrInfo{ID: h.ID(), Addrs: multiaddr.FilterAddrs(h.Addrs(), func(addr multiaddr.Multiaddr) bool {
				return strings.Contains(addr.String(), "/ip4/127.0.0.1/") && strings.Contains(addr.String(), tt.transport)
			})}
			if err := other.Connect(context.Background(), info); err != nil {
				t.Fatal(err)
			}
			state := other.Network().ConnsToPeer(h.ID())[0].ConnState()
			if string(state.StreamMultiplexer) != tt.muxer {
				t.Errorf("multiplexer %q, want %q", state.StreamMultiplexer, tt.muxer)
			}
		})
	}
}

// A request that is about to open a stream to a peer when the host disconnects
// it does not connect it again. The in-memory network dials regardless.
func TestStreamDoesNotDial(t *testing.T) {
	var hosts [2]*Host
	for i := range hosts {
		key, _, err := libp2pcrypto.GenerateSecp256k1Key(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		h, err := newLibP2PHost(key, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer h.Close()
		hosts[i] = &Host{host: h}
	}
	other := hosts[1].host
	other.SetStreamHandler("/test", func(s network.Stream) { _ = s.Close() })
	if err := hosts[0].ConnectPeer(t.Context(), peer.AddrInfo{ID: other.ID(), Addrs: other.Addrs()}); err != nil {
		t.Fatal(err)
	}
	if _, err := hosts[0].NewStream(t.Context(), other.ID(), "/test"); err != nil {
		t.Fatalf("stream to a connected peer: %v", err)
	}
	if err := hosts[0].Disconnect(other.ID()); err != nil {
		t.Fatal(err)
	}
	if _, err := hosts[0].NewStream(t.Context(), other.ID(), "/test"); err == nil {
		t.Error("a stream connected the peer again")
	}
}
