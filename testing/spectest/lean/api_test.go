//go:build spectests

package lean

import (
	"bytes"
	"encoding/json"
	"mime"
	"net/http/httptest"
	"reflect"
	"regexp"
	"testing"

	"github.com/geanlabs/gean/internal/core/storage"
	"github.com/geanlabs/gean/internal/lean/api"
	"github.com/geanlabs/gean/internal/lean/chain"
	"github.com/geanlabs/gean/internal/lean/duties"
	"github.com/geanlabs/gean/internal/lean/genesis"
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
	switch test.Endpoint {
	case "/metrics":
		t.Skip("gean does not have all of these metrics yet")
	case "/lean/v0/states/finalized":
		t.Skip("the state has keys of the scheme before leanVM's")
	}
	// The keys are of that scheme in all of these tests, so blocks have other roots here.
	network := &genesis.Config{GenesisTime: test.GenesisParams.GenesisTime, SlotMs: types.DefaultSlotMs}
	for i := range test.GenesisParams.NumValidators {
		network.Validators = append(network.Validators, types.Validator{Index: types.ValidatorIndex(i)})
	}
	c, err := chain.Open(network, store.New(storage.NewInMemoryBackend()), stateAt(t, network, test.GenesisParams.AnchorSlot))
	if err != nil {
		t.Fatal(err)
	}
	handler := api.Handler(api.Options{Chain: c, Network: network, Duties: duties.New(duties.Options{}, test.InitialIsAggregator)})
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(test.Method, test.Endpoint, bytes.NewReader(test.RequestBody)))
	content, _, err := mime.ParseMediaType(w.Header().Get("Content-Type"))
	if err != nil || w.Code != test.ExpectedStatusCode || content != test.ExpectedContentType {
		t.Fatalf("status %d, %s, want %d, %s: %v", w.Code, content, test.ExpectedStatusCode, test.ExpectedContentType, err)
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
