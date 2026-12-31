package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/geanlabs/gean/internal/chain"
	"github.com/geanlabs/gean/internal/core/clock"
	"github.com/geanlabs/gean/internal/core/p2p/host"
	"github.com/geanlabs/gean/internal/core/p2p/memnet"
	"github.com/geanlabs/gean/internal/core/storage"
	"github.com/geanlabs/gean/internal/importer"
	"github.com/geanlabs/gean/internal/p2p"
	"github.com/geanlabs/gean/internal/store"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/versioned"
	"github.com/geanlabs/gean/testing/testchain"
)

// fixture is the API of a node whose head is the last of blocks.
type fixture struct {
	t       *testing.T
	config  *types.Config
	chain   *testchain.Chain
	blocks  []*testchain.Block
	node    *chain.Chain
	engine  *testchain.Engine
	clock   *clock.Fake
	gossip  *p2p.Gossip
	handler http.Handler
	// behind has the node say that it is syncing.
	behind bool
}

// newFixture has blocks at slots 1 to 40 and 42, and is at slot 43.
func newFixture(t *testing.T) *fixture {
	blocks := testchain.New(t)
	list := blocks.Extend(blocks.Genesis, 40)
	list = append(list, blocks.Build(list[39], 42, testchain.Options{}))
	genesis := blocks.Genesis
	f := newFixtureOn(t, blocks.Config, &versioned.Block{Izar: genesis.Signed}, &versioned.State{Izar: genesis.State}, 43)
	f.chain, f.blocks = blocks, list
	for _, b := range list {
		if err := errors.Join(f.node.ImportBlock(t.Context(), &versioned.Block{Izar: b.Signed}), f.node.ImportPayload(t.Context(), &versioned.Envelope{Izar: b.Envelope})); err != nil {
			t.Fatal(err)
		}
	}
	for end := time.Now().Add(10 * time.Second); f.node.Summary().HeadSlot != 42 || f.node.Summary().Optimistic; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("chain %+v", f.node.Summary())
		}
	}
	return f
}

// newFixtureOn has only a genesis, and is at a slot.
func newFixtureOn(t *testing.T, c *types.Config, genesis *versioned.Block, state *versioned.State, slot types.Slot) *fixture {
	genesisMs := state.GenesisTime() * 1000
	now := clock.NewFake(clock.FromUnixMilli(genesisMs + uint64(slot)*c.SlotDurationMs))
	st := store.New(c, storage.NewInMemoryBackend())
	i, err := importer.New(c, st, genesis, state, testchain.AnySignature)
	if err != nil {
		t.Fatal(err)
	}
	if err := i.OnTick(clock.UnixMilli(now)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	engine := testchain.NewEngine(c)
	n, err := chain.New(ctx, chain.Options{
		Config: c, Importer: i, Store: st, Engine: engine, Clock: now,
		GenesisRoot: state.GenesisValidatorsRoot(), GenesisTimeMs: genesisMs, Custody: chain.Custody{MetaData: p2p.MetaData{SeqNumber: 7}},
	})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); n.Run() }()
	t.Cleanup(func() { cancel(); <-done })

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
	t.Cleanup(h.Close)
	g := p2p.NewGossip(c, h, state.GenesisValidatorsRoot(), n, now, nil)
	f := &fixture{t: t, config: c, node: n, engine: engine, clock: now, gossip: g}
	f.handler = Handler(Options{Chain: n, Host: h, Gossip: g, Behind: func() bool { return f.behind }, Version: "gean/test"})
	return f
}

func (f *fixture) do(method, path, accept, body string) *httptest.ResponseRecorder {
	f.t.Helper()
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set("Accept", accept)
	response := httptest.NewRecorder()
	f.handler.ServeHTTP(response, request)
	return response
}

// at follows a path of object keys and list indices, such as data.0.root.
func at(t *testing.T, value any, path string) any {
	t.Helper()
	for part := range strings.SplitSeq(path, ".") {
		switch v := value.(type) {
		case map[string]any:
			value = v[part]
		case []any:
			var i int
			if _, err := fmt.Sscan(part, &i); err != nil || i >= len(v) {
				t.Fatalf("no %s in a list of %d", path, len(v))
			}
			value = v[i]
		default:
			t.Fatalf("no %s", path)
		}
	}
	return value
}

func TestEndpoints(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	root := func(b *testchain.Block) string { return fmt.Sprintf("0x%x", b.Root) }
	head, first := f.blocks[40], f.blocks[0]
	key := fmt.Sprintf("0x%x", f.blocks[0].State.Validators[3].Pubkey)
	finalized := head.State.FinalizedCheckpoint.Epoch
	if finalized == 0 {
		t.Fatal("the chain has not finalized")
	}
	zero := "0x" + strings.Repeat("00", 32)
	ptc := func(slot types.Slot) []types.ValidatorIndex {
		committee, ok := transition.PTC(f.config, head.State, slot)
		if !ok {
			t.Fatalf("no payload timeliness committee of slot %d", slot)
		}
		return committee
	}

	tests := []struct {
		path   string
		status int
		// want has values by their path in the JSON.
		want map[string]any
	}{
		{"node/version", 200, map[string]any{"data.version": "gean/test"}},
		{"node/identity", 200, map[string]any{"data.metadata.seq_number": "7"}},
		{"node/syncing", 200, map[string]any{"data.head_slot": "42", "data.sync_distance": "1", "data.is_syncing": false, "data.el_offline": false}},
		{"node/health", 200, nil},
		{"node/health?syncing_status=99", 400, nil},
		{"node/peers", 200, map[string]any{"meta.count": 0.0}},
		{"node/peers/nobody", 404, map[string]any{"code": 404.0}},
		{"node/peer_count", 200, map[string]any{"data.connected": "0"}},
		{"config/spec", 200, map[string]any{
			"data.SLOTS_PER_EPOCH": "8", "data.PRESET_BASE": "minimal", "data.IZAR_FORK_EPOCH": "0",
			"data.DEPOSIT_CONTRACT_ADDRESS": "0x1234567890123456789012345678901234567890", "data.DOMAIN_ORBIT": "0x12000000",
		}},
		{"config/fork_schedule", 200, map[string]any{"data.0.epoch": "0", "data.9.current_version": "0x09000001"}},
		{"config/deposit_contract", 200, map[string]any{"data.chain_id": "5"}},
		{"beacon/genesis", 200, map[string]any{"data.genesis_time": "1700000000", "data.genesis_fork_version": "0x09000001"}},

		{"beacon/headers", 200, map[string]any{"data.0.root": root(head), "data.0.canonical": true, "data.0.header.message.slot": "42", "finalized": false}},
		{"beacon/headers?slot=1", 200, map[string]any{"data.0.root": root(first), "finalized": true}},
		{"beacon/headers?slot=41", 200, nil},
		{"beacon/headers?parent_root=" + root(first), 200, map[string]any{"data.0.root": root(f.blocks[1])}},
		{"beacon/headers?slot=x", 400, nil},
		{"beacon/headers/head", 200, map[string]any{"data.root": root(head)}},
		{"beacon/headers/41", 404, nil},
		{"beacon/headers/" + zero, 404, nil},
		{"beacon/headers/nope", 400, nil},
		{"beacon/blocks/" + root(first) + "/root", 200, map[string]any{"data.root": root(first), "finalized": true}},
		{"beacon/blocks/genesis/root", 200, map[string]any{"finalized": true}},
		{"beacon/execution_payload_envelopes/42", 200, map[string]any{"version": "izar", "data.message.beacon_block_root": root(head)}},

		{"beacon/states/head/fork", 200, map[string]any{"data.current_version": "0x09000001"}},
		{"beacon/states/head/finality_checkpoints", 200, map[string]any{"data.finalized.epoch": decimal(finalized)}},
		{"beacon/states/head/randao", 200, map[string]any{"data.randao": fmt.Sprintf("0x%x", head.State.RandaoMixes[5]), "finalized": false}},
		{"beacon/states/head/randao?epoch=0", 200, map[string]any{"data.randao": fmt.Sprintf("0x%x", head.State.RandaoMixes[0])}},
		{"beacon/states/head/randao?epoch=6", 400, nil},
		{"beacon/states/head/randao?epoch=x", 400, nil},
		{"beacon/states/head/pending_deposits", 200, map[string]any{"version": "izar", "finalized": false}},
		{"beacon/states/head/proposer_lookahead", 200, map[string]any{"data.8": decimal(head.State.ProposerLookahead[8])}},
		{"beacon/states/head/ptc", 200, map[string]any{"data.slot": "42", "data.validators.0": decimal(ptc(42)[0])}},
		{"beacon/states/head/ptc?slot=55", 200, map[string]any{"data.slot": "55", "data.validators.1": decimal(ptc(55)[1])}},
		{"beacon/states/head/ptc?slot=56", 400, nil},
		{"beacon/states/head/ptc?slot=x", 400, nil},
		{"beacon/states/42/root", 200, map[string]any{"data.root": fmt.Sprintf("0x%x", head.Signed.Message.StateRoot)}},
		{fmt.Sprintf("beacon/states/0x%x/root", head.Signed.Message.StateRoot), 200, map[string]any{"finalized": false}},
		{"beacon/states/43/root", 200, nil},
		{"beacon/states/44/root", 404, nil},
		{"beacon/states/1/root", 404, nil},
		{"beacon/states/" + zero + "/root", 404, nil},
		{"beacon/states/justified/root", 200, nil},
		{"beacon/states/head/validators?id=2," + key, 200, map[string]any{"data.0.index": "2", "data.1.index": "3", "data.1.status": "active_ongoing", "data.1.validator.pubkey": key}},
		{"beacon/states/head/validators?status=active", 200, map[string]any{"data.63.index": "63"}},
		{"beacon/states/head/validators?id=0x12", 400, nil},
		{"beacon/states/head/validators/" + key, 200, map[string]any{"data.index": "3"}},
		{"beacon/states/head/validators/64", 404, nil},
		{"beacon/states/head/validator_balances?id=5", 200, map[string]any{"data.0.index": "5", "data.0.balance": decimal(head.State.Balances[5])}},
		{"beacon/states/head/validator_identities?id=" + key, 200, map[string]any{"data.0.index": "3", "data.0.pubkey": key, "data.0.activation_epoch": "0"}},
		{"beacon/blobs/42", 200, map[string]any{"finalized": false}},
		{"beacon/blobs/42?versioned_hashes=0x01", 400, nil},
		{"beacon/blobs/41", 404, nil},
		{"debug/beacon/data_column_sidecars/42", 200, map[string]any{"version": "izar"}},
		{"debug/beacon/data_column_sidecars/42?indices=128", 400, nil},
		{"beacon/states/head/committees?slot=42", 200, map[string]any{"data.0.slot": "42", "data.0.index": "0"}},
		{"beacon/states/head/committees?slot=1", 400, nil},
		{"beacon/states/head/committees?epoch=99", 400, nil},
		{"beacon/nothing", 404, map[string]any{"code": 404.0}},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			response := f.do("GET", "/eth/v1/"+tt.path, "application/json", "")
			if response.Code != tt.status {
				t.Fatalf("status %d, want %d: %.300s", response.Code, tt.status, response.Body)
			}
			if tt.want == nil {
				return
			}
			var got any
			if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			for path, want := range tt.want {
				if value := at(t, got, path); value != want {
					t.Errorf("%s is %v, want %v", path, value, want)
				}
			}
		})
	}
}

// Blocks and states come in SSZ for those who prefer it.
func TestSSZ(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	committee, _ := transition.PTC(f.config, f.blocks[40].State, 42)
	for path, want := range map[string]any{
		"/eth/v1/beacon/states/42/ptc":                         &ptcCommittee{42, committee},
		"/eth/v2/beacon/blocks/42":                             f.blocks[40].Signed,
		"/eth/v2/debug/beacon/states/42":                       f.blocks[40].State,
		"/eth/v1/beacon/states/42/pending_deposits":            f.blocks[40].State.PendingDeposits,
		"/eth/v1/beacon/states/42/pending_partial_withdrawals": f.blocks[40].State.PendingPartialWithdrawals,
		"/eth/v1/beacon/states/42/pending_consolidations":      f.blocks[40].State.PendingConsolidations,
		"/eth/v1/beacon/states/42/proposer_lookahead":          f.blocks[40].State.ProposerLookahead,
		"/eth/v1/beacon/states/42/builder_pending_withdrawals": f.blocks[40].State.BuilderPendingWithdrawals,
		"/eth/v1/beacon/states/42/builder_pending_payments":    f.blocks[40].State.BuilderPendingPayments,
	} {
		encoded, err := f.config.SSZ().MarshalSSZ(want)
		if err != nil {
			t.Fatal(err)
		}
		response := f.do("GET", path, "application/octet-stream;q=1.0,application/json;q=0.9", "")
		if response.Code != 200 || response.Body.String() != string(encoded) || response.Header().Get("Eth-Consensus-Version") != "izar" {
			t.Errorf("%s: status %d, %d bytes, headers %v, want %d bytes", path, response.Code, response.Body.Len(), response.Header(), len(encoded))
		}
		response = f.do("GET", path, "application/octet-stream;q=0.5,application/json", "")
		var got struct{ Version string }
		if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil || got.Version != "izar" {
			t.Errorf("%s in JSON: %+v, %v", path, got, err)
		}
	}
}

func TestPosts(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	for _, tt := range []struct {
		path, body string
		status     int
		want       string
	}{
		{"validators", `{"ids":["4"],"statuses":["active_ongoing"]}`, 200, `"index":"4"`},
		{"validators", `{"ids":["4"],"statuses":["exited"]}`, 200, `"data":[]`},
		{"validators", ``, 200, `"index":"63"`},
		{"validators", `[`, 400, `body`},
		{"validator_balances", `["9"]`, 200, `"index":"9"`},
	} {
		response := f.do("POST", "/eth/v1/beacon/states/head/"+tt.path, "", tt.body)
		if response.Code != tt.status || !strings.Contains(response.Body.String(), tt.want) {
			t.Errorf("%s %s: status %d, %.200s, want %d, %s", tt.path, tt.body, response.Code, response.Body, tt.status, tt.want)
		}
	}
}

// Fork choice holds the blocks from the finalized one, slot 24, on: each as a pending, an empty and a
// full node.
func TestForkChoice(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	code, got := f.get("GET", "/eth/v2/debug/fork_choice", "")
	if code != 200 {
		t.Fatalf("status %d: %v", code, got)
	}
	finalized, head := f.blocks[23], f.blocks[40]
	if at(t, got, "data.finalized_checkpoint.root") != hexRoot(finalized.Root) {
		t.Errorf("finalized %v, want block 24", at(t, got, "data.finalized_checkpoint"))
	}
	nodes := at(t, got, "data.fork_choice_nodes").([]any)
	if len(nodes) != 3*18 {
		t.Fatalf("%d nodes, want 3 for each of 18 blocks", len(nodes))
	}
	for _, tt := range []struct {
		node                                   any
		root, status, parentRoot, parentStatus any
	}{
		{nodes[0], hexRoot(finalized.Root), "pending", hexRoot(f.blocks[22].Root), nil},
		{nodes[1], hexRoot(finalized.Root), "empty", hexRoot(finalized.Root), "pending"},
		{nodes[51], hexRoot(head.Root), "pending", hexRoot(f.blocks[39].Root), "full"},
		{nodes[53], hexRoot(head.Root), "full", hexRoot(head.Root), "pending"},
	} {
		got := []any{at(t, tt.node, "block_root"), at(t, tt.node, "payload_status"), at(t, tt.node, "parent_root"), at(t, tt.node, "parent_payload_status")}
		if want := []any{tt.root, tt.status, tt.parentRoot, tt.parentStatus}; !slices.Equal(got, want) {
			t.Errorf("node %v, want %v", got, want)
		}
	}
	if at(t, nodes[53], "execution_block_hash") != fmt.Sprintf("0x%x", head.Envelope.Message.Payload.BlockHash) ||
		at(t, nodes[53], "validity") != "valid" {
		t.Errorf("full node of the head %v", nodes[53])
	}
	// Votes reach block 40 and its chain, and none the head yet.
	if at(t, nodes[48], "weight") == "0" || at(t, nodes[51], "weight") != "0" {
		t.Errorf("weights %v and %v", at(t, nodes[48], "weight"), at(t, nodes[51], "weight"))
	}
}
