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
	"strings"
	"testing"
	"time"

	"github.com/geanlabs/gean/internal/chain"
	"github.com/geanlabs/gean/internal/core/clock"
	"github.com/geanlabs/gean/internal/core/p2p/host"
	"github.com/geanlabs/gean/internal/core/p2p/memnet"
	"github.com/geanlabs/gean/internal/core/storage"
	"github.com/geanlabs/gean/internal/execution"
	"github.com/geanlabs/gean/internal/importer"
	"github.com/geanlabs/gean/internal/p2p"
	"github.com/geanlabs/gean/internal/store"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/testing/testchain"
)

type validEngine struct{}

func (validEngine) NewPayload(context.Context, *izar.NewPayloadRequest) (execution.PayloadStatus, error) {
	return execution.PayloadStatus{Validity: execution.Valid}, nil
}

func (validEngine) ForkchoiceUpdated(context.Context, execution.ForkchoiceState, *execution.PayloadAttributes, *[16]byte) (
	execution.PayloadStatus, *execution.PayloadID, error) {
	return execution.PayloadStatus{Validity: execution.Valid}, nil, nil
}

// fixture is the API of a node whose head is the last of blocks.
type fixture struct {
	t       *testing.T
	config  *types.Config
	blocks  []*testchain.Block
	handler http.Handler
}

// newFixture has blocks at slots 1 to 40 and 42, and is at slot 43.
func newFixture(t *testing.T) *fixture {
	blocks := testchain.New(t)
	c := blocks.Config
	list := blocks.Extend(blocks.Genesis, 40)
	list = append(list, blocks.Build(list[39], 42, testchain.Options{}))
	genesis := blocks.Genesis
	genesisMs := genesis.State.GenesisTime * 1000
	now := clock.NewFake(clock.FromUnixMilli(genesisMs + 43*c.SlotDurationMs))

	st := store.New(c, storage.NewInMemoryBackend())
	i, err := importer.New(c, st, genesis.Signed, genesis.State, testchain.AnySignature)
	if err != nil {
		t.Fatal(err)
	}
	if err := i.OnTick(clock.UnixMilli(now)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	n, err := chain.New(ctx, chain.Options{
		Config: c, Importer: i, Store: st, Engine: validEngine{}, Clock: now, Verify: testchain.AnySignature,
		GenesisRoot: genesis.State.GenesisValidatorsRoot, GenesisTimeMs: genesisMs, MetaData: p2p.MetaData{SeqNumber: 7},
	})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); n.Run() }()
	t.Cleanup(func() { cancel(); <-done })
	for _, b := range list {
		if err := errors.Join(n.ImportBlock(ctx, b.Signed), n.ImportPayload(ctx, b.Envelope)); err != nil {
			t.Fatal(err)
		}
	}
	for end := time.Now().Add(10 * time.Second); n.Summary().HeadSlot != 42 || n.Summary().Optimistic; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("chain %+v", n.Summary())
		}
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
	t.Cleanup(h.Close)
	return &fixture{t, c, list, Handler(Options{Chain: n, Host: h, Behind: func() bool { return false }, Version: "gean/test"})}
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
	f := newFixture(t)
	root := func(b *testchain.Block) string { return fmt.Sprintf("0x%x", b.Root) }
	head, first := f.blocks[40], f.blocks[0]
	key := fmt.Sprintf("0x%x", f.blocks[0].State.Validators[3].Pubkey)
	finalized := head.State.FinalizedCheckpoint.Epoch
	if finalized == 0 {
		t.Fatal("the chain has not finalized")
	}
	zero := "0x" + strings.Repeat("00", 32)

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
			"data.DEPOSIT_CONTRACT_ADDRESS": "0x1234567890123456789012345678901234567890",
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
	f := newFixture(t)
	for path, want := range map[string]any{
		"/eth/v2/beacon/blocks/42":       f.blocks[40].Signed,
		"/eth/v2/debug/beacon/states/42": f.blocks[40].State,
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
