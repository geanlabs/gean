//go:build spectests

package lean

import (
	"bytes"
	"encoding/json"
	"mime"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/geanlabs/gean/internal/core/httpapi"
	"github.com/geanlabs/gean/internal/core/storage"
	"github.com/geanlabs/gean/internal/lean/api"
	"github.com/geanlabs/gean/internal/lean/chain"
	"github.com/geanlabs/gean/internal/lean/duties"
	"github.com/geanlabs/gean/internal/lean/genesis"
	"github.com/geanlabs/gean/internal/lean/node"
	"github.com/geanlabs/gean/internal/lean/store"
	"github.com/geanlabs/gean/internal/lean/transition"
	"github.com/geanlabs/gean/internal/lean/types"
)

// blockRoot is the root of a block, other than one of zeros.
var blockRoot = regexp.MustCompile(`"0x[0-9a-f]*[1-9a-f][0-9a-f]*"`)

func runAPI(t *testing.T, raw json.RawMessage) {
	var test struct {
		Endpoint, Method string
		GenesisParams    struct {
			NumValidators int
			GenesisTime   uint64
			AnchorSlot    types.Slot
		}
		RequestBody         json.RawMessage
		InitialIsAggregator bool
		ExpectedStatusCode  int
		ExpectedContentType string
		ExpectedBody        json.RawMessage
	}
	if err := json.Unmarshal(raw, &test); err != nil {
		t.Fatal(err)
	}
	if test.Endpoint == "/lean/v0/states/finalized" {
		t.Skip(keysOfBefore)
	}
	// The keys are of that scheme in all of these tests, so blocks have other roots here.
	network := networkOf(test.GenesisParams.NumValidators, test.GenesisParams.GenesisTime)
	c, err := chain.Open(network, store.New(storage.NewInMemoryBackend()), stateAt(t, network, test.GenesisParams.AnchorSlot))
	if err != nil {
		t.Fatal(err)
	}
	d := duties.New(duties.Options{}, test.InitialIsAggregator)
	handler := api.Handler(api.Options{Chain: c, Network: network, Duties: d})
	if test.Endpoint == "/metrics" {
		handler = httpapi.MetricsHandler(node.Registry(c, d, 0, func() int { return 0 }))
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(test.Method, test.Endpoint, bytes.NewReader(test.RequestBody)))
	content, _, err := mime.ParseMediaType(w.Header().Get("Content-Type"))
	wantContent, _, _ := mime.ParseMediaType(test.ExpectedContentType)
	if err != nil || w.Code != test.ExpectedStatusCode || content != wantContent {
		t.Fatalf("status %d, %s, want %d, %s: %v", w.Code, content, test.ExpectedStatusCode, test.ExpectedContentType, err)
	}
	if test.Endpoint == "/metrics" {
		var want struct {
			Names []string `json:"required_metric_names"`
		}
		if err := json.Unmarshal(test.ExpectedBody, &want); err != nil || len(want.Names) == 0 {
			t.Fatalf("names %v: %v", want.Names, err)
		}
		for _, name := range want.Names {
			if !strings.Contains(w.Body.String(), "\n# TYPE "+name+" ") {
				t.Errorf("no %s", name)
			}
		}
		return
	}
	var got, want any
	for body, v := range map[string]*any{w.Body.String(): &got, string(test.ExpectedBody): &want} {
		if err := json.Unmarshal(blockRoot.ReplaceAll([]byte(body), []byte(`"a block's root"`)), v); err != nil {
			t.Fatal(err)
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %v\nwant %v", got, want)
	}
}

func networkOf(validators int, genesisTime uint64) *genesis.Config {
	network := &genesis.Config{GenesisTime: genesisTime, SlotMs: types.DefaultSlotMs}
	for i := range validators {
		network.Validators = append(network.Validators, types.Validator{Index: types.ValidatorIndex(i)})
	}
	return network
}

// runCheckpoint checks which states a node may start from. Those of the tests have keys of the scheme before
// leanVM's, so it takes ones like them.
func runCheckpoint(t *testing.T, raw json.RawMessage) {
	var test struct {
		Operation struct {
			Kind          string
			NumValidators int
			AnchorSlot    types.Slot
		}
		Output struct{ Valid bool }
	}
	if err := json.Unmarshal(raw, &test); err != nil {
		t.Fatal(err)
	}
	if test.Operation.Kind != "verify_checkpoint" {
		t.Fatalf("unknown kind %s", test.Operation.Kind)
	}
	network := networkOf(test.Operation.NumValidators, 0)
	state := stateAt(t, network, test.Operation.AnchorSlot)
	if test.Operation.NumValidators == 0 {
		network = networkOf(4, 0) // A network has some.
	}
	if err := network.Check(state); (err == nil) != test.Output.Valid {
		t.Errorf("valid %t: %v", test.Output.Valid, err)
	}
}

// stateAt returns the state of a chain with a block without votes at each slot up to one.
func stateAt(t *testing.T, network *genesis.Config, slot types.Slot) *types.State {
	t.Helper()
	state, err := network.State()
	if err != nil {
		t.Fatal(err)
	}
	for next := types.Slot(1); next <= slot; next++ {
		if err := transition.ProcessSlots(state, next); err != nil {
			t.Fatal(err)
		}
		parent, err := state.LatestBlockHeader.HashTreeRoot()
		if err != nil {
			t.Fatal(err)
		}
		block := &types.Block{Slot: next, ProposerIndex: transition.Proposer(next, len(state.Validators)), ParentRoot: parent}
		if err := transition.ProcessBlock(state, block); err != nil {
			t.Fatal(err)
		}
	}
	return state
}
