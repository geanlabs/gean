package discovery

import (
	"context"
	"crypto/ecdsa"
	"fmt"
	"net"
	"time"

	"github.com/ethereum/go-ethereum/p2p/discover"
	"github.com/ethereum/go-ethereum/p2p/enode"
	"github.com/ethereum/go-ethereum/p2p/enr"
	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/geanlabs/gean/internal/core/logger"
)

const (
	// TargetPeers is the connected-peer count above which discovered peers
	// are no longer dialed.
	TargetPeers = 50
	// redialAfter is how long a discovered peer is left alone after a dial,
	// since a lookup in a small network returns the same nodes again and again.
	redialAfter = 30 * time.Second
	// fullPause is how long the dial loop waits before checking again once the
	// node holds TargetPeers.
	fullPause = 5 * time.Second
)

// Config is what discv5 needs.
type Config struct {
	PrivateKey *ecdsa.PrivateKey
	// Port is the UDP port discv5 listens on. Zero picks a free one.
	Port int
	// AdvertiseIP is the IP put in this node's ENR. Nil leaves it to discv5,
	// which learns it from what its peers see.
	AdvertiseIP net.IP
	// QUICPort and TCPPort are the libp2p ports advertised in the ENR.
	QUICPort  uint16
	TCPPort   uint16
	Bootnodes []*enode.Node
	// Entries are the chain's own ENR entries, such as its subnets.
	Entries []enr.Entry
}

// Service runs discv5 on its own UDP socket.
type Service struct {
	db    *enode.DB
	local *enode.LocalNode
	udp   *discover.UDPv5
}

// Start opens the discv5 socket and joins the network through cfg.Bootnodes.
func Start(cfg Config) (*Service, error) {
	db, err := enode.OpenDB("")
	if err != nil {
		return nil, fmt.Errorf("open node db: %w", err)
	}
	local := enode.NewLocalNode(db, cfg.PrivateKey)
	local.Set(enr.QUIC(cfg.QUICPort))
	local.Set(enr.TCP(cfg.TCPPort))
	for _, entry := range cfg.Entries {
		local.Set(entry)
	}
	if cfg.AdvertiseIP != nil {
		local.SetStaticIP(cfg.AdvertiseIP)
	}

	conn, err := net.ListenUDP("udp", &net.UDPAddr{Port: cfg.Port})
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("listen discv5 on udp port %d: %w", cfg.Port, err)
	}
	local.SetFallbackUDP(conn.LocalAddr().(*net.UDPAddr).Port)

	udp, err := discover.ListenV5(conn, local, discover.Config{
		PrivateKey: cfg.PrivateKey,
		Bootnodes:  cfg.Bootnodes,
	})
	if err != nil {
		conn.Close()
		db.Close()
		return nil, fmt.Errorf("start discv5: %w", err)
	}
	return &Service{db: db, local: local, udp: udp}, nil
}

// Set puts entry in this node's record, replacing any entry under its key.
// The record's sequence number rises, so peers fetch the new record.
func (s *Service) Set(entry enr.Entry) {
	s.local.Set(entry)
}

// Self returns this node's current record.
func (s *Service) Self() *enode.Node {
	return s.udp.Self()
}

// Close stops discv5 and closes its socket.
func (s *Service) Close() {
	s.udp.Close()
	s.db.Close()
}

// Dial walks the network and dials each peer it finds with a libp2p address and,
// when admit is set, that admit accepts, while connected reports fewer than
// TargetPeers, until ctx ends or the service closes.
func (s *Service) Dial(ctx context.Context, admit func(*enode.Node) bool, connected func() int, dial func(context.Context, peer.AddrInfo) error) {
	it := s.udp.RandomNodes()
	if admit != nil {
		it = enode.Filter(it, func(node *enode.Node) bool {
			ok := admit(node)
			if !ok && logger.DebugEnabled() {
				logger.Debug(logger.Network, "refused discovered peer %s", node)
			}
			return ok
		})
	}
	defer it.Close()
	stop := context.AfterFunc(ctx, it.Close)
	defer stop()

	dialed := make(map[enode.ID]time.Time)
	for it.Next() {
		for connected() >= TargetPeers {
			select {
			case <-ctx.Done():
				return
			case <-time.After(fullPause):
			}
		}
		node := it.Node()
		if last, ok := dialed[node.ID()]; ok && time.Since(last) < redialAfter {
			if logger.DebugEnabled() {
				logger.Debug(logger.Network, "peer %s was dialed %s ago", node.ID(), time.Since(last).Round(time.Second))
			}
			continue
		}
		info, err := AddrInfo(node)
		if err != nil {
			logger.Debug(logger.Network, "discovered peer %s has no address: %v", node.ID(), err)
			continue
		}
		dialed[node.ID()] = time.Now()
		if err := dial(ctx, info); err != nil {
			logger.Info(logger.Network, "dial discovered peer %s failed: %v", info.ID, err)
			continue
		}
		logger.Info(logger.Network, "connected to discovered peer %s", info.ID)
	}
}
