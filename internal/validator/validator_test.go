package validator

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
	"github.com/geanlabs/gean/testing/testchain"
	"github.com/geanlabs/gean/testing/testcollector"
	"github.com/geanlabs/gean/testing/testkeys"
)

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

// The validators of a network, all with one client and node, finalize the chain with real signatures.
func TestValidatorsFinalize(t *testing.T) {
	if testing.Short() {
		t.Skip("runs for half a minute")
	}
	collected := &testcollector.Collector{}
	t.Setenv("OTEL_EXPORTER_OTLP_LOGS_ENDPOINT", collected.GRPC(t))
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "eth.node.id=node-1")
	dir := t.TempDir()
	cfg := Config{
		NetworkDir: dir, DataDir: filepath.Join(dir, "data"), KeysDir: filepath.Join(dir, "keys"), SecretsDir: filepath.Join(dir, "secrets"),
		Leaves: keys.Range{Last: 255}, Slots: keys.Range{Last: 255}, NewKeys: true, FeeRecipient: types.ExecutionAddress{5}, GasLimit: 50_000_000,
		Graffiti: [32]byte{'g'}, MetricsAddress: "127.0.0.1:38064",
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

	st := store.New(c, storage.NewInMemoryBackend())
	i, err := importer.New(c, st, &versioned.Block{Izar: genesis.Signed}, &versioned.State{Izar: genesis.State}, xmss.Verify)
	if err != nil {
		t.Fatal(err)
	}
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
	n, err := chain.New(ctx, chain.Options{
		Telemetry: recorder,
		Config:    c, Importer: i, Store: st, Engine: engine, Clock: cfg.Clock,
		GenesisRoot: genesis.State.GenesisValidatorsRoot, GenesisTimeMs: genesisMs,
	})
	if err != nil {
		t.Fatal(err)
	}
	stopped := make(chan struct{})
	go func() { defer close(stopped); n.Run() }()
	defer func() { cancel(); <-stopped }()
	network := memnet.New()
	defer network.Close() //nolint:errcheck // Nothing is left to do about it.
	key := filepath.Join(dir, "node.key")
	if err := os.WriteFile(key, []byte(strings.Repeat("01", 32)), 0o600); err != nil {
		t.Fatal(err)
	}
	h, err := host.New(ctx, host.Config{NodeKeyPath: key, Network: network, SeenTTL: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	handler := api.Handler(api.Options{
		Chain: n, Host: h, Gossip: p2p.NewGossip(c, h, genesis.State.GenesisValidatorsRoot, n, cfg.Clock, nil), Behind: func() bool { return false },
	})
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
	cfg.BeaconNode = server.URL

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
	node, err := newBeaconNode(c, server.URL+"/")
	if err != nil {
		t.Fatal(err)
	}
	seed := [32]byte{1}
	proofs, err := vrf.KeyFromSeed(seed, 0, 15)
	if err != nil {
		t.Fatal(err)
	}
	defer proofs.Close()
	key := &keys.Key{PublicKey: xmss.PublicKey{1}, VRF: proofs}
	name := hexString(key.PublicKey[:])
	cl := &client{
		Config: Config{Clock: clock.Real{}}, metrics: newMetrics(), config: c, node: node, keys: map[string]*keys.Key{name: key},
		byIndex: map[types.ValidatorIndex]*keys.Key{}, cannotPropose: map[types.ValidatorIndex]bool{},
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
	if err := cl.findValidators(t.Context(), 0); err != nil || cl.key(7) != key {
		t.Fatalf("validator 7 is not found: %v", err)
	}
	cl.known = map[types.Epoch]*epochDuties{0: {proposers: map[types.Slot]types.ValidatorIndex{3: 7}}}
	if err := cl.propose(t.Context(), 3); err == nil || !strings.Contains(err.Error(), "VRF") {
		t.Errorf("proposed with a VRF key that is not registered: %v", err)
	}
}

// A block that the node refuses is not published. One that it does not answer for in time may be.
func TestRefused(t *testing.T) {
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
		err := node.publish(ctx, "/blocks", map[string]string{}, &izar.SignedBeaconBlock{})
		cancel()
		if err == nil || refused(err) != tt.refused || errors.Is(err, context.DeadlineExceeded) != tt.ended {
			t.Errorf("status %d: %v, want refused %t, over %t", tt.status, err, tt.refused, tt.ended)
		}
	}
}
