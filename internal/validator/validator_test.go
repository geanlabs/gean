package validator

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/bits"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/geanlabs/gean/internal/api"
	"github.com/geanlabs/gean/internal/chain"
	"github.com/geanlabs/gean/internal/core/clock"
	"github.com/geanlabs/gean/internal/core/crypto/xmss"
	"github.com/geanlabs/gean/internal/core/p2p/host"
	"github.com/geanlabs/gean/internal/core/p2p/memnet"
	"github.com/geanlabs/gean/internal/core/storage"
	"github.com/geanlabs/gean/internal/crypto/keys"
	"github.com/geanlabs/gean/internal/crypto/vrf"
	"github.com/geanlabs/gean/internal/da"
	"github.com/geanlabs/gean/internal/importer"
	"github.com/geanlabs/gean/internal/p2p"
	"github.com/geanlabs/gean/internal/signer"
	"github.com/geanlabs/gean/internal/store"
	"github.com/geanlabs/gean/internal/telemetry"
	"github.com/geanlabs/gean/internal/transition"
	"github.com/geanlabs/gean/internal/types"
	hezetypes "github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
	"github.com/geanlabs/gean/testing/testchain"
	"github.com/geanlabs/gean/testing/testcollector"
	"github.com/geanlabs/gean/testing/testkeys"
)

// setEnv sets an environment variable that the test reads, and restores it when the test ends. It
// does not use t.Setenv, so the test can run in parallel: no other test here reads these variables.
func setEnv(t *testing.T, key, value string) {
	t.Helper()
	old, had := os.LookupEnv(key)
	if err := os.Setenv(key, value); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if had {
			_ = os.Setenv(key, old)
		} else {
			_ = os.Unsetenv(key)
		}
	})
}

// fastClock is a clock that starts at a time and runs faster than the system's.
type fastClock struct {
	clock.Real
	start, began time.Time
	speed        time.Duration
}

func (c fastClock) Now() time.Time { return c.start.Add(time.Since(c.began) * c.speed) }
func (c fastClock) NewTimer(d time.Duration) clock.Timer {
	return c.Real.NewTimer(d / c.speed)
}
func (c fastClock) TimerAt(t time.Time) clock.Timer { return c.NewTimer(t.Sub(c.Now())) }

// startNode returns the node of a chain that verifies signatures, and its API. Run has to be called.
func startNode(ctx context.Context, t *testing.T, c *types.Config, block *versioned.Block, state *versioned.State, engine *testchain.Engine,
	at clock.Clock, recorder *telemetry.Recorder,
) (*chain.Chain, *store.Store, *p2p.Gossip, http.Handler) {
	t.Helper()
	st := store.New(c, storage.NewInMemoryBackend())
	i, err := importer.New(c, st, block, state, xmss.Verify)
	if err != nil {
		t.Fatal(err)
	}
	n, err := chain.New(ctx, chain.Options{
		Telemetry: recorder,
		Config:    c, Importer: i, Store: st, Engine: engine, Clock: at,
		GenesisRoot: state.GenesisValidatorsRoot(), GenesisTimeMs: state.GenesisTime() * 1000,
	})
	if err != nil {
		t.Fatal(err)
	}
	network := memnet.New()
	t.Cleanup(func() { _ = network.Close() })
	key := filepath.Join(t.TempDir(), "node.key")
	if err := os.WriteFile(key, []byte(strings.Repeat("01", 32)), 0o600); err != nil {
		t.Fatal(err)
	}
	h, err := host.New(ctx, host.Config{NodeKeyPath: key, Network: network, SeenTTL: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.Close() })
	gossip := p2p.NewGossip(c, h, state.GenesisValidatorsRoot(), n, at, nil)
	return n, st, gossip, api.Handler(api.Options{
		Chain: n, Host: h, Gossip: gossip, Behind: func() bool { return false },
	})
}

// The validators of a network, all with one client and node, finalize the chain with real signatures.
func TestValidatorsFinalize(t *testing.T) {
	if testing.Short() {
		t.Skip("runs for half a minute")
	}
	collected := &testcollector.Collector{}
	setEnv(t, "OTEL_EXPORTER_OTLP_LOGS_ENDPOINT", collected.GRPC(t))
	setEnv(t, "OTEL_RESOURCE_ATTRIBUTES", "eth.node.id=node-1")
	t.Parallel()
	dir := t.TempDir()
	cfg := Config{
		Network: dir, DataDir: filepath.Join(dir, "data"), KeysDir: filepath.Join(dir, "keys"), SecretsDir: filepath.Join(dir, "secrets"),
		Leaves: keys.Range{Last: 255}, Slots: keys.Range{Last: 255}, NewKeys: true, FeeRecipient: types.ExecutionAddress{5}, GasLimit: 50_000_000,
		Graffiti: [32]byte{'g'}, MetricsAddress: "127.0.0.1:18064",
		Telemetry: telemetry.Events{Orbit: true}, Version: "gean",
	}
	blocks := testchain.NewWith(t, func(index int) (izar.XMSSPubkey, izar.VRFRoot) {
		return testkeys.Write(t, cfg.KeysDir, cfg.SecretsDir, [32]byte{byte(index)}, cfg.Leaves.Last, cfg.Slots.Last)
	})
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), testchain.ConfigYAML(t), 0o600); err != nil {
		t.Fatal(err)
	}
	c, genesis := blocks.Config, blocks.Genesis
	genesisMs := genesis.State.GenesisTime * 1000
	if err := da.LoadSetup(); err != nil {
		t.Fatal(err)
	}
	// Slots take 750 ms, as a signature takes some 50 ms of a core.
	cfg.Clock = fastClock{start: clock.FromUnixMilli(genesisMs - 4*c.SlotDurationMs), began: time.Now(), speed: time.Duration(c.SlotDurationMs / 750)}

	ctx, cancel := context.WithCancel(t.Context())
	engine := testchain.NewEngine(c)
	engine.SetBlobs(1)
	recorder, err := telemetry.New(telemetry.Options{
		Events: telemetry.Events{Orbit: true}, Config: c, GenesisRoot: genesis.State.GenesisValidatorsRoot, GenesisTime: genesis.State.GenesisTime,
		Version: "gean", Registry: prometheus.NewRegistry(),
	})
	if err != nil {
		t.Fatal(err)
	}
	go recorder.Run()
	n, st, _, handler := startNode(ctx, t, c, &versioned.Block{Izar: genesis.Signed}, &versioned.State{Izar: genesis.State}, engine, cfg.Clock, recorder)
	stopped := make(chan struct{})
	go func() { defer close(stopped); n.Run() }()
	defer func() { cancel(); <-stopped }()
	var gone atomic.Bool
	// Other nodes do not hand out a payload apart from its block, and some answer in JSON only.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/eth/v1/validator/execution_payload_envelopes/") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/eth/v4/validator/blocks/") && strings.ContainsAny(r.URL.Path[len(r.URL.Path)-1:], "13579") {
			r.Header.Set("Accept", "application/json")
		}
		handler.ServeHTTP(w, r)
	}))
	defer server.Close()
	// The preferred node goes away in the first epoch.
	preferred := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if cfg.Clock.Now().After(clock.FromUnixMilli(genesisMs + 5*c.SlotDurationMs)) {
			gone.Store(true)
			panic(http.ErrAbortHandler)
		}
		handler.ServeHTTP(w, r)
	}))
	defer preferred.Close()
	cfg.BeaconNodes = []string{preferred.URL, server.URL}

	events, unsubscribe := n.Subscribe()
	defer unsubscribe()
	client, stopClient := context.WithCancel(ctx)
	defer stopClient()
	done := make(chan error, 1)
	go func() { done <- Run(client, cfg) }()
	timeout := time.After(90 * time.Second)
	imported, payloads := map[types.Slot]types.Root{}, 0
	for finalized := false; !finalized; {
		select {
		case err := <-done:
			t.Fatalf("the client ended: %v", err)
		case <-timeout:
			t.Fatalf("no finality: chain %+v", n.Summary())
		case event := <-events:
			switch e := event.(type) {
			case chain.BlockEvent:
				imported[e.Slot] = e.Root
			case chain.PayloadEvent:
				payloads++
			case chain.FinalizedEvent:
				finalized = true
			}
		}
	}
	if !gone.Load() {
		t.Error("the preferred node was not used after it went away")
	}
	head := n.Summary()
	// A slow machine may miss some.
	if slots := int(head.HeadSlot); len(imported) < slots*3/4 || payloads < slots*3/4 {
		t.Errorf("%d blocks and %d payloads by slot %d", len(imported), payloads, head.HeadSlot)
	}
	kept, attested := 0, 0
	for slot, root := range imported {
		block, err := st.Block(root)
		if err != nil {
			t.Fatal(err)
		}
		if block == nil {
			continue // Finality has dropped it, as it was off the chain.
		}
		kept++
		body := &block.Izar.Message.Body
		if body.Graffiti != cfg.Graffiti {
			t.Errorf("slot %d has graffiti %x", slot, body.Graffiti)
		}
		if len(body.Attestations) > 0 {
			attested++
		}
	}
	if kept < len(imported)*3/4 || attested < kept*3/4 {
		t.Errorf("%d of %d blocks are kept, and %d have attestations", kept, len(imported), attested)
	}
	builds := engine.Builds()
	if last := builds[len(builds)-1]; last.SuggestedFeeRecipient != cfg.FeeRecipient || last.TargetGasLimit != cfg.GasLimit {
		t.Errorf("payload for %x with gas limit %d", last.SuggestedFeeRecipient, last.TargetGasLimit)
	}

	response, err := http.Get("http://" + cfg.MetricsAddress + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close() //nolint:errcheck // It is only read.
	metrics, err := io.ReadAll(response.Body)
	if err != nil || !strings.Contains(string(metrics), `gean_validator_signed_total{message="block"} `) || !strings.Contains(string(metrics), "gean_validator_keys 64") {
		t.Errorf("metrics: %v\n%s", err, metrics)
	}

	stopClient()
	if err := <-done; err != nil {
		t.Errorf("the client ended: %v", err)
	}
	cancel()
	<-stopped
	recorder.Close()
	collected.Save(t)
	checkOrbit(t, collected, len(imported))
	ctx, cancel = context.WithCancel(t.Context())
	defer cancel()
	cfg.NewKeys, cfg.DataDir = false, filepath.Join(dir, "other")
	if err := Run(ctx, cfg); !errors.Is(err, signer.ErrNoHistory) {
		t.Errorf("without the signing history: %v, want %v", err, signer.ErrNoHistory)
	}
}

// The validators of a chain that starts with Gloas sign with their BLS keys, and go on with their XMSS keys from the
// first slot of Izar on. The chain finalizes before and after.
func TestValidatorsAcrossForks(t *testing.T) {
	if testing.Short() {
		t.Skip("runs for most of a minute")
	}
	t.Parallel()
	const hezeEpoch, izarEpoch = 1, 5
	dir := t.TempDir()
	cfg := Config{
		Network: dir, DataDir: filepath.Join(dir, "data"), KeysDir: filepath.Join(dir, "keys"), SecretsDir: filepath.Join(dir, "secrets"),
		BLSKeysDir: filepath.Join(dir, "bls-keys"), BLSSecretsDir: filepath.Join(dir, "bls-secrets"),
		Leaves: keys.Range{Last: 255}, Slots: keys.Range{Last: 255}, NewKeys: true, FeeRecipient: types.ExecutionAddress{5}, GasLimit: 50_000_000,
		MetricsAddress: "127.0.0.1:18065",
	}
	blocks := testchain.NewBLSWith(t, hezeEpoch, izarEpoch, func(index int) (izar.XMSSPubkey, izar.VRFRoot) {
		return testkeys.Write(t, cfg.KeysDir, cfg.SecretsDir, [32]byte{byte(index)}, cfg.Leaves.Last, cfg.Slots.Last)
	})
	for i := range testchain.Validators {
		testkeys.WriteBLS(t, cfg.BLSKeysDir, cfg.BLSSecretsDir, blocks.Secret(i))
	}
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), testchain.BLSConfigYAML(t, hezeEpoch, izarEpoch), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := da.LoadSetup(); err != nil {
		t.Fatal(err)
	}
	c := blocks.Config
	perEpoch := types.Slot(c.SlotsPerEpoch)
	start := clock.FromUnixMilli(blocks.State.GenesisTime()*1000 - 4*c.SlotDurationMs)
	cfg.Clock = fastClock{start: start, began: time.Now(), speed: time.Duration(c.SlotDurationMs / 750)}
	ctx, cancel := context.WithCancel(t.Context())
	engine := testchain.NewEngine(c)
	engine.SetBlobs(1)
	n, st, gossip, handler := startNode(ctx, t, c, blocks.Genesis, blocks.State, engine, cfg.Clock, nil)
	stopped := make(chan struct{})
	go func() { defer close(stopped); n.Run() }()
	defer func() { cancel(); <-stopped }()
	izarStart := clock.FromUnixMilli(blocks.State.GenesisTime()*1000 + izarEpoch*c.SlotsPerEpoch*c.SlotDurationMs)
	// Prysm wants to be told the fork of a block that it makes, and gives no duties of a new fork before that starts.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/eth/v4/validator/blocks/") && r.Header.Get("Eth-Consensus-Version") == "" {
			http.Error(w, "Eth-Consensus-Version header is required", http.StatusBadRequest)
			return
		}
		if strings.Contains(r.URL.Path, "/validator/duties/") && strings.HasSuffix(r.URL.Path, fmt.Sprintf("/%d", izarEpoch)) && cfg.Clock.Now().Before(izarStart) {
			http.Error(w, "the duties are not available until the fork", http.StatusBadRequest)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	defer server.Close()
	cfg.BeaconNodes = []string{server.URL}
	events, unsubscribe := n.Subscribe()
	defer unsubscribe()
	client, stopClient := context.WithCancel(ctx)
	defer stopClient()
	done := make(chan error, 1)
	go func() { done <- Run(client, cfg) }()

	timeout := time.After(150 * time.Second)
	imported, finalizedBefore, registered := map[types.Slot]*versioned.Block{}, false, false
	for finalized := types.Epoch(0); finalized <= izarEpoch; {
		select {
		case err := <-done:
			t.Fatalf("the client ended: %v", err)
		case <-timeout:
			t.Fatalf("no finality after epoch %d: chain %+v", finalized, n.Summary())
		case event := <-events:
			switch e := event.(type) {
			case chain.BlockEvent:
				block, err := st.Block(e.Root)
				if err != nil || block == nil {
					t.Fatalf("block of slot %d: %v", e.Slot, err)
				}
				imported[e.Slot] = block
				if err := gossip.Update(types.Epoch(e.Slot/perEpoch), nil); err != nil {
					t.Fatal(err)
				}
				// The engine has requests in one payload only, whose slot may be missed.
				if block.Heze != nil && len(block.Heze.Message.Body.ParentExecutionRequests.ValidatorPQRegistrations) > 0 {
					registered = true
				}
				if e.Slot >= hezeEpoch*perEpoch && !registered {
					engine.SetRequests(izar.ExecutionRequests{ValidatorPQRegistrations: blocks.Registrations()})
				}
			case chain.FinalizedEvent:
				finalized = e.Epoch
				finalizedBefore = finalizedBefore || finalized > 0 && finalized < izarEpoch
			}
		}
	}
	if !finalizedBefore {
		t.Error("nothing was finalized before Izar")
	}
	signers, voters, slots := 0, 0, 0
	for slot := types.Slot(2); slot < izarEpoch*perEpoch; slot++ {
		block := imported[slot]
		if block == nil {
			continue
		}
		slots++
		var sync *hezetypes.SyncAggregate
		if block.Gloas != nil {
			sync = &block.Gloas.Message.Body.SyncAggregate
		} else {
			sync = &block.Heze.Message.Body.SyncAggregate
		}
		for _, b := range sync.SyncCommitteeBits {
			signers += bits.OnesCount8(b)
		}
		for _, a := range block.Attestations() {
			voters += transition.BitlistCount(a.BLS.AggregationBits)
		}
	}
	// A slow machine may miss some.
	if slots < int(izarEpoch*perEpoch-2)*3/4 || signers < slots*int(c.SyncCommitteeSize)*3/4 || voters < slots*testchain.Validators/int(perEpoch)*3/4 {
		t.Errorf("%d blocks before Izar with %d signatures of sync committees and %d votes", slots, signers, voters)
	}
	if first := imported[izarEpoch*perEpoch]; first == nil || first.Izar == nil {
		t.Error("the first slot of Izar has no block: its proposer did not know")
	}
	response, err := http.Get("http://" + cfg.MetricsAddress + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close() //nolint:errcheck // It is only read.
	text, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"block", "payload", "attestation", "payload_attestation", "sync_message", "aggregate", "contribution"} {
		if !strings.Contains(string(text), `gean_validator_signed_total{message="`+kind+`"} `) {
			t.Errorf("no %s was signed", kind)
		}
	}
	stopClient()
	if err := <-done; err != nil {
		t.Errorf("the client ended: %v", err)
	}
}

// checkOrbit checks what a validator client and its node said of the blocks that were imported.
func checkOrbit(t *testing.T, collected *testcollector.Collector, imported int) {
	t.Helper()
	// A root may be missing, which is not a string.
	made, scheduled := map[string]testcollector.Record{}, map[string]testcollector.Record{}
	id := func(record testcollector.Record, path string) string { return fmt.Sprint(record.At(path)) }
	for _, record := range collected.Records("eth.orbit.proposal_attempt") {
		made[id(record, "data.candidate_root")] = record
	}
	for _, record := range collected.Records("eth.orbit.duty_scheduled") {
		scheduled[id(record, "data.duty.id")] = record
	}
	published, sent, votes := 0, 0, int64(0)
	for _, record := range collected.Records("eth.orbit.duty_completed") {
		if duty := scheduled[id(record, "data.duty.id")]; duty.At("data.slot") != record.At("data.slot") {
			t.Errorf("duty %v was scheduled as %v", record, duty)
		}
		if _, signed := record.At("data.block_root").(string); signed && record.At("data.outcome") == "unknown" {
			sent++
		}
		if record.At("data.outcome") != "published" {
			continue
		}
		published++
		if block := made[id(record, "data.block_root")]; block.At("data.slot") != record.At("data.slot") {
			t.Errorf("block of duty %v was made as %v", record, block)
		}
	}
	verified := collected.Records("eth.orbit.block_verification")
	for _, record := range verified {
		block := made[id(record, "data.block_root")]
		core, _ := block.At("data.packing.selected.core").(int64)
		orbit, _ := block.At("data.packing.selected.orbit").(int64)
		// The node has all votes from before.
		if record.At("data.outcome") != "valid" || record.At("data.input_signatures") != core+orbit || record.At("data.cache_hits") != core+orbit {
			t.Errorf("verification %v of block %v", record, block)
		}
		votes += core + orbit
	}
	// The client may have been stopped before the answer to its last block. On a busy machine, answers also come after the
	// slot of a block is over.
	if published+sent < imported-1 || len(verified) < imported || votes == 0 {
		t.Errorf("%d blocks published, %d sent without an answer and %d verified with %d votes, but %d were imported", published, sent, len(verified), votes, imported)
	}
}

// A client does not follow a node of another network, and does not propose with a VRF key that is not registered.
func TestChecksTheNode(t *testing.T) {
	t.Parallel()
	c := testchain.Config(t)
	answers := map[string]string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer, ok := answers[r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
		}
		_, _ = w.Write([]byte(answer))
	}))
	defer server.Close()
	seed := [32]byte{1}
	proofs, err := vrf.KeyFromSeed(seed, 0, 15)
	if err != nil {
		t.Fatal(err)
	}
	defer proofs.Close()
	key := &keys.Key{PublicKey: xmss.PublicKey{1}, VRF: proofs}
	name := hexString(key.PublicKey[:])
	cl := &client{
		Config: Config{Clock: clock.Real{}}, metrics: newMetrics(), config: c, nodes: usableNodes(t, c, server.URL+"/"), keys: map[string]*keys.Key{name: key},
		byIndex: map[types.ValidatorIndex]account{}, found: map[string]bool{}, cannotPropose: map[types.ValidatorIndex]bool{},
	}

	answers["/eth/v1/beacon/genesis"] = `{"data":{"genesis_time":"1","genesis_validators_root":"0x` + strings.Repeat("11", 32) + `","genesis_fork_version":"0x01020304"}}`
	if _, err := cl.waitForGenesis(t.Context()); err == nil || !strings.Contains(err.Error(), "network") {
		t.Errorf("a node of another network: %v", err)
	}

	validators := "/eth/v1/beacon/states/head/validators"
	answers[validators] = `{"data":[{"index":"7","validator":{"pubkey":"0x99","vrf_root":"0x"}}]}`
	if err := cl.findValidators(t.Context(), 0); err == nil {
		t.Error("took a validator that was not asked for")
	}
	answers[validators] = `{"data":[{"index":"7","validator":{"pubkey":"` + name + `","vrf_root":"0x` + strings.Repeat("22", 40) + `"}}]}`
	if err := cl.findValidators(t.Context(), 0); err != nil || cl.account(7).pq != key {
		t.Fatalf("validator 7 is not found: %v", err)
	}
	cl.known = map[types.Epoch]*epochDuties{0: {proposers: map[types.Slot]types.ValidatorIndex{3: 7}}}
	if err := cl.propose(t.Context(), 3); err == nil || !strings.Contains(err.Error(), "VRF") {
		t.Errorf("proposed with a VRF key that is not registered: %v", err)
	}
}

// A block that the node refuses is not published. One that it does not answer for in time may be.
func TestRefused(t *testing.T) {
	t.Parallel()
	c := testchain.Config(t)
	status := http.StatusBadRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if status == 0 {
			// The server sees that the client is gone only once it has read the body.
			_, _ = io.Copy(io.Discard, r.Body)
			<-r.Context().Done()
			return
		}
		w.WriteHeader(status)
	}))
	defer server.Close()
	node, err := newBeaconNode(c, server.URL)
	if err != nil {
		t.Fatal(err)
	}
	cl := &client{Config: Config{Clock: clock.Real{}}}
	for _, tt := range []struct {
		status         int
		refused, ended bool
	}{{http.StatusBadRequest, true, false}, {http.StatusServiceUnavailable, true, false}, {http.StatusBadGateway, false, false}, {0, false, true}} {
		status = tt.status
		ends := time.Now().Add(time.Minute)
		if tt.ended {
			ends = time.Now().Add(20 * time.Millisecond)
		}
		ctx, cancel := cl.until(t.Context(), ends)
		err := node.publish(ctx, "/blocks", types.Izar, map[string]string{}, &izar.SignedBeaconBlock{})
		cancel()
		if err == nil || refused(err) != tt.refused || errors.Is(err, context.DeadlineExceeded) != tt.ended {
			t.Errorf("status %d: %v, want refused %t, over %t", tt.status, err, tt.refused, tt.ended)
		}
	}
}

// The validators of a chain that starts in Fulu take it to Gloas, and it finalizes there.
func TestValidatorsFromFulu(t *testing.T) {
	if testing.Short() {
		t.Skip("runs for half a minute")
	}
	t.Parallel()
	const gloasEpoch = 2
	dir := t.TempDir()
	cfg := Config{
		Network: dir, DataDir: filepath.Join(dir, "data"), BLSKeysDir: filepath.Join(dir, "bls-keys"), BLSSecretsDir: filepath.Join(dir, "bls-secrets"),
		NewKeys: true, FeeRecipient: types.ExecutionAddress{5}, GasLimit: 50_000_000,
	}
	blocks := testchain.NewFulu(t, gloasEpoch)
	for i := range testchain.Validators {
		testkeys.WriteBLS(t, cfg.BLSKeysDir, cfg.BLSSecretsDir, blocks.Secret(i))
	}
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), testchain.FuluConfigYAML(t, gloasEpoch), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := da.LoadSetup(); err != nil {
		t.Fatal(err)
	}
	c := blocks.Config
	perEpoch := types.Slot(c.SlotsPerEpoch)
	start := clock.FromUnixMilli(blocks.State.GenesisTime()*1000 - 4*c.SlotDurationMs)
	cfg.Clock = fastClock{start: start, began: time.Now(), speed: time.Duration(c.SlotDurationMs / 1000)}
	ctx, cancel := context.WithCancel(t.Context())
	engine := testchain.NewEngine(c)
	engine.SetBlobs(1)
	n, st, gossip, handler := startNode(ctx, t, c, blocks.Genesis, blocks.State, engine, cfg.Clock, nil)
	stopped := make(chan struct{})
	go func() { defer close(stopped); n.Run() }()
	defer func() { cancel(); <-stopped }()
	server := httptest.NewServer(handler)
	defer server.Close()
	cfg.BeaconNodes = []string{server.URL}
	events, unsubscribe := n.Subscribe()
	defer unsubscribe()
	client, stopClient := context.WithCancel(ctx)
	defer stopClient()
	done := make(chan error, 1)
	go func() { done <- Run(client, cfg) }()

	timeout := time.After(100 * time.Second)
	imported := map[types.Slot]*versioned.Block{}
	for finalized := types.Epoch(0); finalized <= gloasEpoch; {
		select {
		case err := <-done:
			t.Fatalf("the client ended: %v", err)
		case <-timeout:
			t.Fatalf("no finality after epoch %d: chain %+v", finalized, n.Summary())
		case event := <-events:
			switch e := event.(type) {
			case chain.BlockEvent:
				block, err := st.Block(e.Root)
				if err != nil || block == nil {
					t.Fatalf("block of slot %d: %v", e.Slot, err)
				}
				imported[e.Slot] = block
				if err := gossip.Update(types.Epoch(e.Slot/perEpoch), nil); err != nil {
					t.Fatal(err)
				}
			case chain.FinalizedEvent:
				finalized = e.Epoch
			}
		}
	}
	signers, voters, slots, payloadVotes := 0, 0, 0, 0
	for slot := types.Slot(2); slot < (gloasEpoch+1)*perEpoch; slot++ {
		block := imported[slot]
		if block == nil {
			continue
		}
		slots++
		var sync *hezetypes.SyncAggregate
		if block.Fulu != nil {
			sync = &block.Fulu.Message.Body.SyncAggregate
			if payload := &block.Fulu.Message.Body.ExecutionPayload; payload.FeeRecipient != cfg.FeeRecipient {
				t.Errorf("slot %d: the payload pays %x", slot, payload.FeeRecipient)
			}
		} else {
			sync = &block.Gloas.Message.Body.SyncAggregate
			payloadVotes += len(block.Gloas.Message.Body.PayloadAttestations)
		}
		for _, b := range sync.SyncCommitteeBits {
			signers += bits.OnesCount8(b)
		}
		for _, a := range block.Attestations() {
			voters += transition.BitlistCount(a.BLS.AggregationBits)
		}
	}
	// A slow machine may miss some.
	if slots < int((gloasEpoch+1)*perEpoch-2)*3/4 || signers < slots*int(c.SyncCommitteeSize)*3/4 || voters < slots*testchain.Validators/int(perEpoch)*3/4 {
		t.Errorf("%d blocks with %d signatures of sync committees and %d votes", slots, signers, voters)
	}
	// Those for the first slot of Gloas are in the second.
	if block := imported[gloasEpoch*perEpoch+1]; payloadVotes == 0 || block != nil && len(block.Gloas.Message.Body.PayloadAttestations) == 0 {
		t.Errorf("%d payload votes, and maybe none for the first slot of Gloas", payloadVotes)
	}
	if first := imported[gloasEpoch*perEpoch]; first == nil || first.Gloas == nil {
		t.Error("the first slot of Gloas has no block")
	}
	stopClient()
	if err := <-done; err != nil {
		t.Errorf("the client ended: %v", err)
	}
}
