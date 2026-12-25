package host

import (
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/multiformats/go-multiaddr"
)

func (h *Host) PeerID() peer.ID {
	return h.host.ID()
}

func (h *Host) Addrs() []multiaddr.Multiaddr {
	return h.host.Addrs()
}

func (h *Host) ConnectedPeers() int {
	return h.peerStore.Count()
}

// MeshPeers returns how many peers gossipsub has in the mesh of each joined topic.
func (h *Host) MeshPeers() map[string]int { return h.mesh.Sizes() }

// Connection is how a peer is connected.
type Connection struct {
	ID       peer.ID
	Address  multiaddr.Multiaddr
	Outbound bool
}

// Connections returns one connection of each peer.
func (h *Host) Connections() []Connection {
	h.connectedMu.Lock()
	defer h.connectedMu.Unlock()
	var list []Connection
	for id, p := range h.connected {
		// The notice that the last one closed may be under way.
		if conns := h.host.Network().ConnsToPeer(id); len(conns) > 0 {
			list = append(list, Connection{id, conns[0].RemoteMultiaddr(), p.outbound})
		}
	}
	return list
}

func (h *Host) Peers() []peer.ID {
	return h.peerStore.AllPeers()
}

// Close shuts the host down and waits for its gossip validators, req/resp
// handlers and other goroutines to return.
func (h *Host) Close() {
	h.cancel()
	h.enrMu.Lock()
	if h.discovery != nil {
		h.discovery.Close()
	}
	h.enrMu.Unlock()
	h.host.Close()
	h.tasks.Close()
}
