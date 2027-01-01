// Package node wires a beacon node together and runs it.
package node

import (
	"context"
	"errors"
	"fmt"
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
	"github.com/geanlabs/gean/internal/core/version"
	"github.com/geanlabs/gean/internal/da"
	"github.com/geanlabs/gean/internal/execution"
	"github.com/geanlabs/gean/internal/importer"
	"github.com/geanlabs/gean/internal/network"
	"github.com/geanlabs/gean/internal/p2p"
	"github.com/geanlabs/gean/internal/p2p/validate"
	"github.com/geanlabs/gean/internal/store"
	"github.com/geanlabs/gean/internal/syncer"
	"github.com/geanlabs/gean/internal/telemetry"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
)

// Config is what the operator decides.
type Config struct {
	// Network is the name of a public network, or a directory with the config.yaml and genesis.ssz of another.
	Network string
	// DataDir has what the node keeps.
	DataDir string
	// ExecutionURL is the Engine API endpoint, and JWTSecretFile the key for it.
	ExecutionURL, JWTSecretFile string
	// CheckpointURL is a Beacon API server whose finalized block an empty store starts from. Without it
	// that is the genesis block, which a public network cannot start from.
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

// garbagePercent is how much garbage there may be for what is in use. Go's own 100 is a balance for memory full of
// pointers, which take long to follow. That of a node is states: some gigabytes of few, large arrays without any.
const garbagePercent = 40

// LimitGarbage has the garbage collected often, unless the operator set GOGC.
func LimitGarbage() {
	if os.Getenv("GOGC") == "" {
		debug.SetGCPercent(garbagePercent)
	}
}

// Run runs a node until ctx is done, or until it cannot go on.
func Run(asked context.Context, cfg Config) (err error) {
	ctx, cancel := context.WithCancel(asked)
	defer cancel()
	LimitGarbage()
	if cfg.Clock == nil {
		cfg.Clock = clock.Real{}
	}
	if cfg.Verify == nil {
		cfg.Verify = xmss.Verify
	}
	files, err := loadNetwork(cfg.Network, cfg.Bootnodes)
	if err != nil {
		return fmt.Errorf("network files: %w", err)
	}
	secret, err := execution.ReadSecret(cfg.JWTSecretFile)
	if err != nil {
		return err
	}
	c, genesis := files.config, files.genesis
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return err
	}
	backend, err := storage.NewPebbleBackend(filepath.Join(cfg.DataDir, "chain"))
	if err != nil {
		return fmt.Errorf("open the store: %w", err)
	}
	defer func() { err = errors.Join(err, backend.Close()) }()
	defer func() {
		// Being told to stop while it starts is no failure.
		if asked.Err() != nil && errors.Is(err, context.Canceled) {
			err = nil
		}
	}()
	st := store.New(c, backend)
	defer st.Close()
	i, err := openChain(ctx, &cfg, files, st)
	if err != nil {
		return err
	}

	keyPath := filepath.Join(cfg.DataDir, "node.key")
	if err := host.EnsureKey(keyPath); err != nil {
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
			Events: cfg.Telemetry, Config: c, GenesisRoot: genesis.ValidatorsRoot, GenesisTime: genesis.Time,
			Version: version.String(), Registry: registry,
		})
		if err != nil {
			return fmt.Errorf("telemetry: %w", err)
		}
		go recorder.Run()
		// All that measures has stopped by then.
		defer recorder.Close()
	}
	engine := execution.NewClient(c, cfg.ExecutionURL, secret, cfg.Clock)
	n.chain, err = chain.New(ctx, chain.Options{
		Config: c, Importer: i, Store: st, Clock: cfg.Clock, Engine: engine,
		GenesisRoot: genesis.ValidatorsRoot, GenesisTimeMs: genesis.Time * 1000,
		Sampled: sampled, Custody: custody,
		Wanted:    func(from peer.ID, missing validate.Missing) { n.syncer.Want(from, missing) },
		Submit:    func(ctx context.Context, column any) error { return n.gossip.Submit(ctx, column) },
		Telemetry: recorder,
	})
	if err != nil {
		return err
	}
	n.peers = p2p.New(ctx, c, n.host, genesis.ValidatorsRoot, time.Unix(int64(genesis.Time), 0), n.chain) //nolint:gosec // A Unix time.
	n.gossip = p2p.NewGossip(c, n.host, genesis.ValidatorsRoot, n.chain, cfg.Clock, recorder)
	n.syncer = syncer.New(ctx, n.chain, n.peers)

	var servers []*httpapi.Server
	if cfg.APIAddress != "" {
		handler := api.Handler(api.Options{
			Chain: n.chain, Host: n.host, Gossip: n.gossip, Behind: n.syncer.Behind,
			Version: version.String(), ExecutionVersion: engine.ClientVersions,
		})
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
	if err := n.host.StartDiscovery(cfg.DiscoveryPort, cfg.AdvertiseIP, files.nodes, n.peers.Admits); err != nil {
		return err
	}
	group.Go(func() { n.host.ConnectBootnodes(ctx, files.peers) })
	n.host.StartBootnodeRedial(ctx, files.peers)
	group.Go(n.syncer.Run)
	group.Go(func() { n.everySlot(ctx, epoch, genesis.Time*1000) })

	select {
	case <-ctx.Done():
		logger.Info(logger.Node, "stopping")
		return nil
	case err := <-failed:
		return err
	}
}

// openChain returns the importer of the chain in the store, after starting one if there is none.
func openChain(ctx context.Context, cfg *Config, files *chainFiles, st *store.Store) (*importer.Importer, error) {
	c, genesis := files.config, files.genesis
	i, err := importer.Open(c, st, cfg.Verify)
	if errors.Is(err, store.ErrEmpty) {
		anchor := files.genesisAnchor
		if cfg.CheckpointURL != "" {
			if anchor, err = fetchCheckpoint(ctx, c, cfg.CheckpointURL, genesis); err != nil {
				return nil, fmt.Errorf("checkpoint: %w", err)
			}
		} else if anchor == nil {
			return nil, fmt.Errorf("%s needs --checkpoint-sync-url, as gean does not run the forks that it started with", cfg.Network)
		}
		i, err = importer.New(c, st, anchor.Block, anchor.State, cfg.Verify)
	}
	if err != nil {
		return nil, err
	}
	root := i.ForkChoice().Finalized().Root
	s, err := i.State(root)
	if err != nil {
		return nil, err
	}
	if checkpoint.GenesisOf(s) != genesis {
		return nil, fmt.Errorf("%s has the chain of another network", cfg.DataDir)
	}
	now := clock.UnixMilli(cfg.Clock)
	epoch := transition.ComputeEpochAtSlot(c, types.Slot((now-min(now, genesis.Time*1000))/c.SlotDurationMs))
	recent, err := i.Rules().WithinWeakSubjectivityPeriod(s, epoch)
	if err != nil {
		return nil, err
	}
	if !recent {
		logger.Warn(logger.Node, "the finalized block %x of slot %d is so old that peers could show a false chain after it: "+
			"compare the head with a source you trust, or start an empty data directory from a checkpoint", root, s.Slot())
	}
	logger.Info(logger.Node, "starting from finalized block %x of slot %d", root, s.Slot())
	if err := i.OnTick(max(now, genesis.Time*1000)); err != nil {
		return nil, err
	}
	return i, i.Replay()
}

// fetchCheckpoint tries a few times, as the server may be starting too.
func fetchCheckpoint(ctx context.Context, c *types.Config, url string, genesis network.Genesis) (*checkpoint.Anchor, error) {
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
// https://github.com/ethereum/consensus-specs/blob/fcc2faa420e03a279afd49b439e8cc03d510c324/specs/fulu/validator.md#validator-custody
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
		if epoch := transition.ComputeEpochAtSlot(n.config, slot); epoch != updated || more || stale || n.gossip.Outdated() {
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
