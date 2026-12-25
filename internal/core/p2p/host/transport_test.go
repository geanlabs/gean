package host

import (
	"context"
	"crypto/rand"
	"strings"
	"testing"

	"github.com/libp2p/go-libp2p"
	mplex "github.com/libp2p/go-libp2p-mplex"
	libp2pcrypto "github.com/libp2p/go-libp2p/core/crypto"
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
