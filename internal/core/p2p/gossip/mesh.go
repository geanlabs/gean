package gossip

import (
	"sync"
	"time"

	pubsub "github.com/libp2p/go-libp2p-pubsub"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/core/protocol"
)

// Mesh follows which peers gossipsub has in the mesh of each topic, which it does not tell otherwise. The zero value is
// ready to use.
type Mesh struct {
	mu     sync.Mutex
	topics map[string]map[peer.ID]bool
}

// Sizes returns how many peers the mesh of each topic has.
func (m *Mesh) Sizes() map[string]int {
	m.mu.Lock()
	defer m.mu.Unlock()
	sizes := make(map[string]int, len(m.topics))
	for topic, peers := range m.topics {
		sizes[topic] = len(peers)
	}
	return sizes
}

func (m *Mesh) Join(topic string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.topics == nil {
		m.topics = map[string]map[peer.ID]bool{}
	}
	m.topics[topic] = map[peer.ID]bool{}
}

func (m *Mesh) Leave(topic string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.topics, topic)
}

func (m *Mesh) Graft(p peer.ID, topic string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if peers := m.topics[topic]; peers != nil {
		peers[p] = true
	}
}

func (m *Mesh) Prune(p peer.ID, topic string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.topics[topic], p)
}

// OnClosedOutboundStream drops a peer that is gone from every mesh, as gossipsub does without a Prune.
func (m *Mesh) OnClosedOutboundStream(p peer.ID) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, peers := range m.topics {
		delete(peers, p)
	}
}

func (m *Mesh) OnNewOutboundStream(peer.ID, protocol.ID)             {}
func (m *Mesh) ValidateMessage(*pubsub.Message)                      {}
func (m *Mesh) DeliverMessage(*pubsub.Message)                       {}
func (m *Mesh) RejectMessage(*pubsub.Message, string)                {}
func (m *Mesh) DuplicateMessage(*pubsub.Message)                     {}
func (m *Mesh) ThrottlePeer(peer.ID)                                 {}
func (m *Mesh) RecvRPC(*pubsub.RPC)                                  {}
func (m *Mesh) SendRPC(*pubsub.RPC, peer.ID)                         {}
func (m *Mesh) SendRPCCompleted(*pubsub.RPC, peer.ID, time.Duration) {}
func (m *Mesh) DropRPC(*pubsub.RPC, peer.ID)                         {}
func (m *Mesh) UndeliverableMessage(*pubsub.Message)                 {}
