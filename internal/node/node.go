// Package node wires a beacon node together and runs it.
package node

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"runtime/debug"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/geanlabs/gean/internal/api"
	"github.com/geanlabs/gean/internal/chain"
	"github.com/geanlabs/gean/internal/checkpoint"
	"github.com/geanlabs/gean/internal/core/clock"
	"github.com/geanlabs/gean/internal/core/crypto/xmss"
	"github.com/geanlabs/gean/internal/core/httpapi"
	"github.com/geanlabs/gean/internal/core/lifecycle"
	"github.com/geanlabs/gean/internal/core/logger"
	"github.com/geanlabs/gean/internal/core/p2p/discovery"
	"github.com/geanlabs/gean/internal/core/p2p/host"
	"github.com/geanlabs/gean/internal/core/storage"
	"github.com/geanlabs/gean/internal/da"
	"github.com/geanlabs/gean/internal/execution"
	"github.com/geanlabs/gean/internal/importer"
	"github.com/geanlabs/gean/internal/p2p"
	"github.com/geanlabs/gean/internal/p2p/validate"
	"github.com/geanlabs/gean/internal/store"
	"github.com/geanlabs/gean/internal/syncer"
	"github.com/geanlabs/gean/internal/telemetry"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
)

// Config is what the operator decides.
type Config struct {
	// NetworkDir has the network's config.yaml and genesis.ssz, and DataDir what the node keeps.
	NetworkDir, DataDir string
	// ExecutionURL is the Engine API endpoint, and JWTSecretFile the key for it.
	ExecutionURL, JWTSecretFile string
	// CheckpointURL is a Beacon API server whose finalized block an empty store starts from. Without it
	// that is the genesis block.
	CheckpointURL string
	// Port is for libp2p, over UDP and TCP, and DiscoveryPort for discv5 over UDP.
	Port, DiscoveryPort int
	// AdvertiseIP is where peers are told to find the node. Without it, they tell the node.
	AdvertiseIP net.IP
	// Bootnodes are ENRs and multiaddrs besides those of the network.
	Bootnodes []string
	// CustodyGroups is how many groups of data columns to keep, if that is more than nodes have to.
	CustodyGroups uint64
	// APIAddress is where to serve the Beacon API, and MetricsAddress metrics. Either may be empty.
	APIAddress, MetricsAddress string
	// Telemetry is what to send to an OpenTelemetry collector, which the environment names.
	Telemetry telemetry.Events

	// Clock is the system's unless set.
	Clock clock.Clock
	// Verify verifies XMSS signatures unless set.
	Verify transition.SignatureVerifier
}

const (
	checkpointAttempts = 5
	checkpointPause    = 5 * time.Second
)

type node struct {
	config *types.Config
	clock  clock.Clock
	host   *host.Host
	chain  *chain.Chain
	gossip *p2p.Gossip
	peers  *p2p.Service
	syncer *syncer.Syncer
	id     [32]byte
	// custodyGroups is how many groups of columns to keep without validators.
	custodyGroups uint64
}

// Run runs a node until ctx is done, or until it cannot go on.
func Run(ctx context.Context, cfg Config) (err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if cfg.Clock == nil {
		cfg.Clock = clock.Real{}
	}
	if cfg.Verify == nil {
		cfg.Verify = xmss.Verify
	}
	network, err := loadNetwork(cfg.NetworkDir, cfg.Bootnodes)
	if err != nil {
		return fmt.Errorf("network files: %w", err)
	}
	secret, err := execution.ReadSecret(cfg.JWTSecretFile)
	if err != nil {
		return err
	}
	c, genesis := network.config, network.genesis.State
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return err
	}
	backend, err := storage.NewPebbleBackend(filepath.Join(cfg.DataDir, "chain"))
	if err != nil {
		return fmt.Errorf("open the store: %w", err)
	}
	defer func() { err = errors.Join(err, backend.Close()) }()
	st := store.New(c, backend)
	i, err := openChain(ctx, &cfg, network, st)
	if err != nil {
		return err
	}

	keyPath := filepath.Join(cfg.DataDir, "node.key")
	if err := ensureKey(keyPath); err != nil {
		return err
	}
	n := &node{config: c, clock: cfg.Clock}
	n.host, err = host.New(ctx, host.Config{
		NodeKeyPath: keyPath, ListenPort: cfg.Port, Scoring: p2p.Scoring(c),
		SeenTTL: time.Duration(2*c.SlotsPerEpoch*c.SlotDurationMs) * time.Millisecond, //nolint:gosec // It is minutes.
	})
	if err != nil {
		return err
	}
	defer n.host.Close()
	id, err := discovery.NodeID(n.host.PeerID())
	if err != nil {
		return err
	}
	n.id, n.custodyGroups = id, max(cfg.CustodyGroups, c.CustodyRequirement)
	custody, err := chain.LoadCustody(c, st, n.custodyGroups)
	if err != nil {
		return err
	}
	sampled, err := da.SampledColumns(c, id, custody.MetaData.CustodyGroupCount)
	if err != nil {
		return err
	}

	if err := da.LoadSetup(); err != nil {
		return fmt.Errorf("load the KZG trusted setup: %w", err)
	}
	registry := n.newRegistry()
	var recorder *telemetry.Recorder
	if !cfg.Telemetry.None() {
		recorder, err = telemetry.New(telemetry.Options{
			Events: cfg.Telemetry, Config: c, GenesisRoot: genesis.GenesisValidatorsRoot, GenesisTime: genesis.GenesisTime,
			Version: Version(), Registry: registry,
		})
		if err != nil {
			return fmt.Errorf("telemetry: %w", err)
		}
		go recorder.Run()
		// All that measures has stopped by then.
		defer recorder.Close()
	}
	n.chain, err = chain.New(ctx, chain.Options{
		Config: c, Importer: i, Store: st, Clock: cfg.Clock,
		Engine:      execution.NewClient(c, cfg.ExecutionURL, secret, cfg.Clock),
		GenesisRoot: genesis.GenesisValidatorsRoot, GenesisTimeMs: genesis.GenesisTime * 1000,
		Sampled: sampled, Custody: custody,
		Wanted:    func(from peer.ID, missing validate.Missing) { n.syncer.Want(from, missing) },
		Submit:    func(ctx context.Context, column any) error { return n.gossip.Submit(ctx, column) },
		Telemetry: recorder,
	})
	if err != nil {
		return err
	}
	n.peers = p2p.New(ctx, c, n.host, genesis.GenesisValidatorsRoot, n.chain)
	n.gossip = p2p.NewGossip(c, n.host, genesis.GenesisValidatorsRoot, n.chain, cfg.Clock, recorder)
	n.syncer = syncer.New(ctx, n.chain, n.peers)

	var servers []*httpapi.Server
	if cfg.APIAddress != "" {
		handler := api.Handler(api.Options{Chain: n.chain, Host: n.host, Gossip: n.gossip, Behind: n.syncer.Behind, Version: Version()})
		servers = append(servers, httpapi.New("beacon API", cfg.APIAddress, handler, 0))
	}
	if cfg.MetricsAddress != "" {
		servers = append(servers, httpapi.New("metrics", cfg.MetricsAddress, httpapi.MetricsHandler(registry), time.Second))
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
		// Streams of events end with the chain.
		cancel()
		for _, server := range servers {
			server.Shutdown()
		}
	}()
	group.Go(n.chain.Run)
	epoch := transition.ComputeEpochAtSlot(c, n.chain.CurrentSlot())
	if err := n.updateTopics(ctx, epoch); err != nil {
		return err
	}
	if err := n.host.StartDiscovery(cfg.DiscoveryPort, cfg.AdvertiseIP, network.nodes, n.peers.Admits); err != nil {
		return err
	}
	group.Go(func() { n.host.ConnectBootnodes(ctx, network.peers) })
	n.host.StartBootnodeRedial(ctx, network.peers)
	group.Go(n.syncer.Run)
	group.Go(func() { n.everySlot(ctx, epoch, genesis.GenesisTime*1000) })

	select {
	case <-ctx.Done():
		logger.Info(logger.Node, "stopping")
		return nil
	case err := <-failed:
		return err
	}
}

// version names the client and the commit it was built from, if that is known.
// Version names the program and the commit that it was built from.
func Version() string {
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range info.Settings {
			if setting.Key == "vcs.revision" {
				return "gean/" + setting.Value[:min(8, len(setting.Value))]
			}
		}
	}
	return "gean"
}

// openChain returns the importer of the chain in the store, after starting one if there is none.
func openChain(ctx context.Context, cfg *Config, network *network, st *store.Store) (*importer.Importer, error) {
	c, genesis := network.config, network.genesis.State
	i, err := importer.Open(c, st, cfg.Verify)
	if errors.Is(err, store.ErrEmpty) {
		anchor := network.genesis
		if cfg.CheckpointURL != "" {
			if anchor, err = fetchCheckpoint(ctx, c, cfg.CheckpointURL, genesis); err != nil {
				return nil, fmt.Errorf("checkpoint: %w", err)
			}
		}
		i, err = importer.New(c, st, &versioned.Block{Izar: anchor.Block}, &versioned.State{Izar: anchor.State}, cfg.Verify)
	}
	if err != nil {
		return nil, err
	}
	root := i.ForkChoice().Finalized().Root
	s, err := versioned.IzarState(i.State(root))
	if err != nil {
		return nil, err
	}
	if s.GenesisTime != genesis.GenesisTime || s.GenesisValidatorsRoot != genesis.GenesisValidatorsRoot {
		return nil, fmt.Errorf("%s has the chain of another network", cfg.DataDir)
	}
	now := clock.UnixMilli(cfg.Clock)
	epoch := transition.ComputeEpochAtSlot(c, types.Slot((now-min(now, genesis.GenesisTime*1000))/c.SlotDurationMs))
	recent, err := transition.WithinWeakSubjectivityPeriod(c, s, epoch)
	if err != nil {
		return nil, err
	}
	if !recent {
		logger.Warn(logger.Node, "the finalized block %x of slot %d is so old that peers could show a false chain after it: "+
			"compare the head with a source you trust, or start an empty data directory from a checkpoint", root, s.Slot)
	}
	logger.Info(logger.Node, "starting from finalized block %x of slot %d", root, s.Slot)
	if err := i.OnTick(max(now, genesis.GenesisTime*1000)); err != nil {
		return nil, err
	}
	return i, i.Replay()
}

// fetchCheckpoint tries a few times, as the server may be starting too.
func fetchCheckpoint(ctx context.Context, c *types.Config, url string, genesis *izar.BeaconState) (*checkpoint.Anchor, error) {
	for attempt := 1; ; attempt++ {
		anchor, err := checkpoint.Fetch(ctx, c, url, genesis)
		if err == nil || attempt == checkpointAttempts {
			return anchor, err
		}
		logger.Warn(logger.Node, "fetch the checkpoint, attempt %d of %d: %v", attempt, checkpointAttempts, err)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(checkpointPause):
		}
	}
}

// ensureKey makes the node's key if there is none.
func ensureKey(path string) error {
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	// All but one in 2^128 values are keys.
	var key [32]byte
	if _, err := rand.Read(key[:]); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(hex.EncodeToString(key[:])), 0o600)
}

// subnets returns those of the sampled columns.
func (n *node) subnets() []uint64 {
	var subnets []uint64
	for _, column := range n.chain.Sampled(^types.Slot(0)) {
		subnets = append(subnets, da.SubnetForColumn(n.config, column))
	}
	return subnets
}

// keepMore has the node keep as many columns as it was told to, or as its validators call for if that is more. It
// reports whether these are more than before. Those of blocks that are still to be synced are not changed.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/fulu/validator.md#validator-custody
func (n *node) keepMore(ctx context.Context) (bool, error) {
	if n.syncer.Behind() {
		return false, nil
	}
	groups := n.custodyGroups
	if attached := n.chain.Attached(); len(attached) > 0 {
		finalized, err := n.chain.FinalizedState(ctx)
		if err != nil {
			return false, err
		}
		groups = max(groups, da.ValidatorsCustodyRequirement(n.config, finalized, attached))
	}
	if groups <= n.chain.MetaData().CustodyGroupCount {
		return false, nil
	}
	sampled, err := da.SampledColumns(n.config, n.id, groups)
	if err != nil {
		return false, err
	}
	return n.chain.KeepMore(ctx, groups, sampled)
}

// updateTopics has the node in the topics of an epoch, and tells peers.
func (n *node) updateTopics(ctx context.Context, epoch types.Epoch) error {
	err := n.chain.SetAttnets(ctx, p2p.Attnets(p2p.AttestationSubnets(n.config, n.id, epoch)))
	return errors.Join(err, n.peers.UpdateRecord(epoch), n.gossip.Update(epoch, n.subnets()))
}

// everySlot logs how the chain stands, and keeps topics and the discovery record up to date.
func (n *node) everySlot(ctx context.Context, updated types.Epoch, genesisMs uint64) {
	timer := n.clock.NewTimer(0)
	defer timer.Stop()
	// stale is set until the topics and the record are up to date.
	stale := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C():
		}
		slot, status := n.chain.CurrentSlot(), n.chain.Status()
		logger.Info(logger.Node, "slot %d: head %x of slot %d, finalized epoch %d, %d peers, syncing %t",
			slot, status.HeadRoot[:4], status.HeadSlot, status.FinalizedEpoch, n.host.ConnectedPeers(), n.syncer.Behind())
		more, err := n.keepMore(ctx)
		if err != nil && ctx.Err() == nil {
			logger.Error(logger.Node, "find out how many columns to keep: %v", err)
		}
		if epoch := transition.ComputeEpochAtSlot(n.config, slot); epoch != updated || more || stale {
			err := n.updateTopics(ctx, epoch)
			if stale = err != nil; stale {
				logger.Error(logger.Node, "update topics and record: %v", err)
			}
			updated = epoch
		}
		// Halfway into the next slot, when its block has had time to come.
		next := genesisMs + uint64(slot+1)*n.config.SlotDurationMs + n.config.SlotDurationMs/2
		timer.Reset(clock.FromUnixMilli(next).Sub(n.clock.Now()))
	}
}
