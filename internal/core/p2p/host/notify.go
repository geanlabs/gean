package host

import (
	"context"
	"time"

	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/geanlabs/gean/internal/core/logger"
)

// PeerHandler does what a chain does with a connected peer. ctx ends when the
// peer disconnects. outbound is whether this host dialed it.
type PeerHandler func(ctx context.Context, id peer.ID, outbound bool)

// connectedPeer is a peer from its first connection to the end of its last.
type connectedPeer struct {
	ctx      context.Context
	cancel   context.CancelFunc
	outbound bool
}

// SetPeerHandler sets what runs, as one of the host's tasks, for each peer that
// connects, and runs it for those that have.
func (h *Host) SetPeerHandler(handle PeerHandler) {
	h.connectedMu.Lock()
	defer h.connectedMu.Unlock()
	h.peerHandler = handle
	for id, p := range h.connected {
		h.tasks.Go(func() { handle(p.ctx, id, p.outbound) })
	}
}

// Disconnect closes every connection to a peer. The peer is gone when it
// returns: should it come back, even before libp2p tells of the closed
// connections, it is a new one.
func (h *Host) Disconnect(id peer.ID) error {
	h.connectedMu.Lock()
	p := h.connected[id]
	h.forgetPeer(id)
	h.connectedMu.Unlock()
	if p != nil {
		h.reportDisconnect(id, p, "local_close")
	}
	return h.host.Network().ClosePeer(id)
}

// refusal is how long a banned peer is kept out. It is short, as this node may be the one that is wrong.
const refusal = time.Minute

// Ban disconnects a peer that broke the protocol or does not answer, and keeps it out for a minute.
func (h *Host) Ban(id peer.ID) error {
	now := time.Now()
	h.connectedMu.Lock()
	for other, until := range h.banned {
		if now.After(until) {
			delete(h.banned, other)
		}
	}
	h.banned[id] = now.Add(refusal)
	h.connectedMu.Unlock()
	return h.Disconnect(id)
}

func (h *Host) isBanned(id peer.ID) bool {
	h.connectedMu.Lock()
	defer h.connectedMu.Unlock()
	return time.Now().Before(h.banned[id])
}

func (h *Host) installPeerNotifier() {
	h.host.Network().Notify(&network.NotifyBundle{
		ConnectedF: func(_ network.Network, conn network.Conn) {
			peerID := conn.RemotePeer()
			if h.isBanned(peerID) {
				h.tasks.Go(func() { _ = conn.Close() })
				return
			}
			h.addPeer(peerID, conn.Stat().Direction == network.DirOutbound)
			count := h.peerStore.Count()

			logger.Info(logger.Network, "peer connected peer_id=%s direction=%s peers=%d",
				peerID, conn.Stat().Direction, count)
			if h.hooks.PeerConnected != nil {
				h.hooks.PeerConnected(directionLabel(conn.Stat().Direction == network.DirOutbound))
			}
			if h.hooks.PeerCount != nil {
				h.hooks.PeerCount(count)
			}
		},
		DisconnectedF: func(_ network.Network, conn network.Conn) {
			h.connectionClosed(conn.RemotePeer())
		},
	})
}

func (h *Host) addPeer(id peer.ID, outbound bool) {
	h.connectedMu.Lock()
	defer h.connectedMu.Unlock()
	if h.connected[id] != nil {
		return
	}
	ctx, cancel := context.WithCancel(h.ctx)
	p := &connectedPeer{ctx: ctx, cancel: cancel, outbound: outbound}
	h.connected[id] = p
	h.peerStore.AddNew(id)
	if handle := h.peerHandler; handle != nil {
		h.tasks.Go(func() { handle(p.ctx, id, p.outbound) })
	}
}

// connectionClosed forgets a peer without a connection left. The lock is held
// while it looks for one: the notice of a newer connection waits for it, and so
// finds the peer forgotten and adds it again.
func (h *Host) connectionClosed(id peer.ID) {
	h.connectedMu.Lock()
	p := h.connected[id]
	if p == nil || h.host.Network().Connectedness(id) == network.Connected {
		h.connectedMu.Unlock()
		return
	}
	h.forgetPeer(id)
	h.connectedMu.Unlock()
	h.reportDisconnect(id, p, "remote_close")
}

// forgetPeer ends what runs for a peer, with connectedMu held.
func (h *Host) forgetPeer(id peer.ID) {
	if p := h.connected[id]; p != nil {
		p.cancel()
		delete(h.connected, id)
		h.peerStore.Remove(id)
	}
}

func (h *Host) reportDisconnect(id peer.ID, p *connectedPeer, reason string) {
	count := h.peerStore.Count()
	logger.Info(logger.Network, "peer disconnected peer_id=%s reason=%s peers=%d", id, reason, count)
	if h.hooks.PeerDisconnected != nil {
		h.hooks.PeerDisconnected(directionLabel(p.outbound), reason)
	}
	if h.hooks.PeerCount != nil {
		h.hooks.PeerCount(count)
	}
}

func directionLabel(outbound bool) string {
	if outbound {
		return "outbound"
	}
	return "inbound"
}
