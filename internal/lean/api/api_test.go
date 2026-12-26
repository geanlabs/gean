package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/geanlabs/gean/internal/lean/leantest"
	"github.com/geanlabs/gean/internal/lean/types"
)

type duties struct{ aggregator bool }

func (d *duties) Aggregator() bool { return d.aggregator }
func (d *duties) SetAggregator(on bool) (before bool) {
	before, d.aggregator = d.aggregator, on
	return before
}
func (d *duties) Syncing() bool { return true }

// What the official tests do not cover.
func TestAPI(t *testing.T) {
	n := leantest.New(t, 1, 7)
	c := n.Open(t)
	n.Extend(t, c, 1)
	leantest.Tick(t, 4, c)
	handler := Handler(Options{Chain: c, Network: n.Config, Duties: &duties{}, PeerID: "me", Version: "gean/1"})
	for _, test := range []struct {
		method, path, body string
		status             int
		want               string
	}{
		{"GET", "node/syncing", "", 200, `{"is_syncing":true,"head_slot":1,"sync_distance":3,"finalized_slot":0}`},
		{"GET", "node/identity", "", 200, `{"peer_id":"me","version":"gean/1"}`},
		{"GET", "genesis", "", 200, `{"genesis_time":1000,"validator_count":1}`},
		{"GET", "blocks/finalized", "", 404, "the finalized block is not here"},
		{"POST", "admin/aggregator", "", 400, "the body has to be"},
		{"POST", "admin/aggregator", `{}`, 400, "the body has to be"},
		{"POST", "admin/aggregator", `{"enabled": "yes"}`, 400, "the body has to be"},
		{"GET", "blocks/5", "", 404, "not found"},
	} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(test.method, "/lean/v0/"+test.path, strings.NewReader(test.body)))
		if w.Code != test.status || !strings.Contains(w.Body.String(), test.want) {
			t.Errorf("%s %s %s: %d %s", test.method, test.path, test.body, w.Code, w.Body)
		}
	}
}

// A block that is finalized is served as other nodes sent it, and fork choice from there on.
func TestFinalizedBlock(t *testing.T) {
	n := leantest.New(t, 2, 15)
	c := n.Open(t)
	blocks := n.Finalize(t, c)
	handler := Handler(Options{Chain: c, Network: n.Config, Duties: &duties{}})
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/lean/v0/blocks/finalized", nil))
	got := new(types.SignedBlock)
	if err := got.UnmarshalSSZ(w.Body.Bytes()); err != nil {
		t.Fatal(err)
	}
	slot := c.Status().Finalized.Slot
	if slot == 0 || got.Block.Slot != slot || string(got.Proof.Proof) != string(blocks[slot-1].Proof.Proof) {
		t.Errorf("block of slot %d, finalized is %d", got.Block.Slot, slot)
	}

	w = httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/lean/v0/fork_choice", nil))
	var tree struct{ Nodes []struct{ Slot types.Slot } }
	if err := json.Unmarshal(w.Body.Bytes(), &tree); err != nil || len(tree.Nodes) == 0 || tree.Nodes[0].Slot != slot {
		t.Errorf("the tree starts with %+v, finalized is %d: %v", tree.Nodes, slot, err)
	}
}
