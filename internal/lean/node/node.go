// Package node wires a lean node together and runs it.
package node

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"time"

	"github.com/geanlabs/gean/internal/core/clock"
	"github.com/geanlabs/gean/internal/core/httpapi"
	"github.com/geanlabs/gean/internal/core/lifecycle"
	"github.com/geanlabs/gean/internal/core/logger"
	"github.com/geanlabs/gean/internal/core/p2p/host"
	"github.com/geanlabs/gean/internal/core/storage"
	"github.com/geanlabs/gean/internal/core/version"
	"github.com/geanlabs/gean/internal/lean/api"
	"github.com/geanlabs/gean/internal/lean/chain"
	"github.com/geanlabs/gean/internal/lean/checkpoint"
	"github.com/geanlabs/gean/internal/lean/duties"
	"github.com/geanlabs/gean/internal/lean/keys"
	"github.com/geanlabs/gean/internal/lean/p2p"
	"github.com/geanlabs/gean/internal/lean/store"
	"github.com/geanlabs/gean/internal/lean/syncer"
	"github.com/geanlabs/gean/internal/lean/types"
)

// Config is what the operator decides.
type Config struct {
	// NetworkDir has the files that the nodes of a network share, and DataDir what this one keeps.
	NetworkDir, DataDir string
	// Name is the node's in the network's files. They say which validators it has. Without a name it has none.
	Name string
	// NodeKeyFile has the key of the node's identity. Without it that is the file with the node's name in the
	// network's directory, or without a name one in DataDir.
	NodeKeyFile string
	// CheckpointURLs are nodes from which an empty store takes the finalized state to start from. Without
	// them it starts from genesis.
	CheckpointURLs []string
	// Port is for libp2p, over UDP and TCP. DiscoveryPort is for discv5 over UDP, and 0 turns that off.
	Port, DiscoveryPort int
	// AdvertiseIP is where peers are told to find the node. Without it, they tell the node.
	AdvertiseIP net.IP
	// Bootnodes are ENRs and multiaddrs besides those of the network.
	Bootnodes []string
	// APIAddress is where to serve the API, and MetricsAddress metrics. Either may be empty.
	APIAddress, MetricsAddress string

	// Aggregator has the node make proofs of votes, of the subnets AggregateSubnets besides those of its
	// validators. The first one is where it starts.
	Aggregator       bool
	AggregateSubnets []uint64
	// SpareAggregation leaves proofs to other aggregators that would make them too.
	SpareAggregation bool
	// Committees is how many subnets there are for votes. If it is 0 the network's files say.
	Committees uint64
	// MaxProofs is how many proofs of votes to put in a block at most.
	MaxProofs int
	// Ungated has validators vote and propose while the node syncs.
	Ungated bool
}

// Run runs a node until ctx is done, or until it cannot go on.
func Run(ctx context.Context, cfg Config) (err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	network, err := loadNetwork(&cfg)
	if err != nil {
		return fmt.Errorf("network files: %w", err)
	}
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return err
	}
	backend, err := storage.NewPebbleBackend(filepath.Join(cfg.DataDir, "chain"))
	if err != nil {
		return fmt.Errorf("open the store: %w", err)
	}
	defer func() { err = errors.Join(err, backend.Close()) }()
	c, err := openChain(ctx, network, store.New(backend), cfg.CheckpointURLs)
	if err != nil {
		return err
	}
	// Only the holder of the store's lock gets here, so no other process signs with this history.
	signer, err := keys.NewSigner(network.validators, cfg.DataDir)
	if err != nil {
		return err
	}

	if cfg.NodeKeyFile == "" {
		cfg.NodeKeyFile = filepath.Join(cfg.DataDir, "node.key")
		if err := host.EnsureKey(cfg.NodeKeyFile); err != nil {
			return err
		}
	}
	slot := time.Duration(network.config.SlotMs) * time.Millisecond //nolint:gosec // It is seconds.
	h, err := host.New(ctx, host.Config{NodeKeyPath: cfg.NodeKeyFile, ListenPort: cfg.Port, SeenTTL: 6 * slot})
	if err != nil {
		return err
	}
	defer h.Close()

	n := &node{chain: c, host: h, network: network, slots: network.config.Clock()}
	peers := p2p.New(ctx, h, c, slot)
	sync, importer := syncer.New(ctx, c, peers, slot, func(i types.ValidatorIndex) bool { return n.duties.KeepsVote(i) })
	own := signer.Validators()
	subnets := p2p.Subnets(own, network.committees, cfg.Aggregator, cfg.AggregateSubnets)
	gossip := p2p.NewGossip(h, importer, network.committees)
	n.duties = duties.New(duties.Options{
		Chain: c, Signer: signer, Publisher: gossip, Clock: clock.Real{}, Slots: n.slots, Validators: len(network.config.Validators),
		NetworkHead: sync.NetworkHead, MaxProofs: cfg.MaxProofs, Subnets: subnets, Ungated: cfg.Ungated,
		Committees: chain.Subnets{Count: network.committees, Own: firstSubnet(cfg.AggregateSubnets, subnets), Spare: cfg.SpareAggregation},
	}, cfg.Aggregator)

	var servers []*httpapi.Server
	if cfg.APIAddress != "" {
		handler := api.Handler(api.Options{Chain: c, Network: network.config, Duties: n.duties, PeerID: h.PeerID().String(), Version: version.String()})
		servers = append(servers, httpapi.New("lean API", cfg.APIAddress, handler, 0))
	}
	if cfg.MetricsAddress != "" {
		servers = append(servers, httpapi.New("metrics", cfg.MetricsAddress, httpapi.MetricsHandler(Registry(c, n.duties, len(own), h.ConnectedPeers)), time.Second))
	}
	if err := httpapi.Listen(servers); err != nil {
		return err
	}

	// The store and the host are closed after all that uses them has returned.
	var group lifecycle.Group
	defer group.Close()
	defer cancel()
	failed := httpapi.Serve(servers, &group)
	defer func() {
		for _, server := range servers {
			server.Shutdown()
		}
	}()
	// Gossip may have it look something up at once.
	group.Go(sync.Run)
	if err := gossip.Join(subnets); err != nil {
		return err
	}
	if cfg.DiscoveryPort != 0 {
		p2p.SetRecord(h, network.committees, subnets, cfg.Aggregator)
		if err := h.StartDiscovery(cfg.DiscoveryPort, cfg.AdvertiseIP, network.nodes, p2p.Admits); err != nil {
			return err
		}
	}
	logger.Info(logger.Node, "%s with %d of %d validators, on vote subnets %v of %d, aggregator %t",
		h.PeerID(), len(own), len(network.config.Validators), subnets, network.committees, cfg.Aggregator)
	bootnodes := network.othersThan(h.PeerID())
	group.Go(func() { h.ConnectBootnodes(ctx, bootnodes) })
	h.StartBootnodeRedial(ctx, bootnodes)
	group.Go(func() { n.duties.Run(ctx) })
	group.Go(func() { n.everySlot(ctx) })

	select {
	case <-ctx.Done():
		logger.Info(logger.Node, "stopping")
		return nil
	case err := <-failed:
		return err
	}
}

type node struct {
	chain   *chain.Chain
	host    *host.Host
	network *network
	slots   types.SlotClock
	duties  *duties.Duties
}

// openChain returns the chain in the store, after starting one if there is none.
func openChain(ctx context.Context, network *network, s *store.Store, checkpoints []string) (*chain.Chain, error) {
	stored, _, err := s.Load()
	if err != nil {
		return nil, err
	}
	var anchor *types.State
	if stored == nil && len(checkpoints) > 0 {
		if anchor, err = checkpoint.Fetch(ctx, checkpoints, network.config); err != nil {
			return nil, fmt.Errorf("checkpoint: %w", err)
		}
	}
	c, err := chain.Open(network.config, s, anchor)
	if err != nil {
		return nil, err
	}
	status := c.Status()
	logger.Info(logger.Node, "starting from finalized block %x of slot %d, with the head at slot %d",
		status.Finalized.Root, status.Finalized.Slot, status.Head.Slot)
	return c, c.Tick(network.config.Clock().Intervals(clock.UnixMilli(clock.Real{})))
}

// firstSubnet returns the subnet that an aggregator starts from.
func firstSubnet(aggregated, subnets []uint64) uint64 {
	switch {
	case len(aggregated) > 0:
		return aggregated[0]
	case len(subnets) > 0:
		return subnets[0]
	default:
		return 0
	}
}

// everySlot logs how the chain stands, halfway into each slot, when its block has had time to come.
func (n *node) everySlot(ctx context.Context) {
	for {
		now := uint64(time.Now().UnixMilli()) //nolint:gosec // after 1970
		next := n.slots.StartOf(uint64(n.slots.Slot(now))*types.IntervalsPerSlot) + n.network.config.SlotMs/2
		if next <= now {
			next += n.network.config.SlotMs
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Until(clock.FromUnixMilli(next))):
		}
		s := n.chain.Status()
		logger.Info(logger.Node, "slot %d: head %x of slot %d, justified slot %d, finalized slot %d, %d peers, syncing %t",
			s.Intervals/types.IntervalsPerSlot, s.Head.Root[:4], s.Head.Slot, s.Justified.Slot, s.Finalized.Slot, n.host.ConnectedPeers(), n.duties.Syncing())
	}
}
