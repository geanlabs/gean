package validator

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/geanlabs/gean/internal/core/clock"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/testing/testchain"
)

// liveNode is a node that saw validators in epochs.
type liveNode struct {
	seen map[types.Epoch][]string
	// since is the first slot in which it tells of them.
	since types.Slot
	// away has the slots in which it does not answer, and silent the validators that it says nothing of.
	away   map[types.Slot]bool
	silent []string
	// restarted has the epochs in which the node was started, of which it cannot tell.
	restarted map[types.Epoch]bool
	// lonely has the slots in which it has no peers, and stale those in which its head is old.
	lonely, stale map[types.Slot]bool
	slot          types.Slot
}

func (n *liveNode) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/eth/v1/node/syncing":
		distance := 0
		if n.stale[n.slot] {
			distance = 9
		}
		_, _ = fmt.Fprintf(w, `{"data":{"sync_distance":"%d","is_syncing":false}}`, distance)
		return
	case "/eth/v1/node/peer_count":
		peers := 3
		if n.lonely[n.slot] {
			peers = 0
		}
		_, _ = fmt.Fprintf(w, `{"data":{"connected":"%d"}}`, peers)
		return
	}
	var epoch types.Epoch
	var validators []string
	if _, err := fmt.Sscanf(r.URL.Path, "/eth/v1/validator/liveness/%d", &epoch); err != nil || n.away[n.slot] || n.restarted[epoch] ||
		json.NewDecoder(r.Body).Decode(&validators) != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	data := []any{}
	for _, v := range validators {
		if !slices.Contains(n.silent, v) {
			data = append(data, map[string]any{"index": v, "is_live": n.slot >= n.since && slices.Contains(n.seen[epoch], v)})
		}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
}

func newWatcher(t *testing.T, node *liveNode) *client {
	t.Helper()
	server := httptest.NewServer(node)
	t.Cleanup(server.Close)
	c := testchain.Config(t)
	return &client{Config: Config{Clock: clock.Real{}, Doppelganger: true}, config: c, nodes: usableNodes(t, c, server.URL), metrics: newMetrics(), watched: map[types.ValidatorIndex]*watch{}}
}

// Validator 7 is found in epoch 2, so it is watched from epoch 3 on. An epoch has 8 slots.
func TestDoppelganger(t *testing.T) {
	t.Parallel()
	always := func(types.Epoch) bool { return true }
	for _, tt := range []struct {
		name string
		node liveNode
		busy func(types.Epoch) bool
		// signs is the first slot after which the validator may sign, and found that in which another client is seen.
		signs, found types.Slot
	}{
		{"alone", liveNode{}, always, 39, 0},
		{"the messages of a run before", liveNode{seen: map[types.Epoch][]string{2: {"7"}}}, always, 39, 0},
		{"seen at once", liveNode{seen: map[types.Epoch][]string{3: {"7"}}}, always, 0, 24},
		{"seen in the next epoch", liveNode{seen: map[types.Epoch][]string{4: {"7"}}}, always, 0, 32},
		{"another validator is seen", liveNode{seen: map[types.Epoch][]string{3: {"8"}}}, always, 39, 0},
		{"nothing to do at first", liveNode{}, func(e types.Epoch) bool { return e >= 5 }, 55, 0},
		{"never a duty", liveNode{}, func(types.Epoch) bool { return false }, 0, 0},
		{"no answer while it is watched", liveNode{away: map[types.Slot]bool{26: true}}, always, 47, 0},
		{"no answer when it is decided", liveNode{away: map[types.Slot]bool{39: true}}, always, 55, 0},
		{"no peers", liveNode{lonely: map[types.Slot]bool{30: true}}, always, 47, 0},
		{"an old head", liveNode{stale: map[types.Slot]bool{36: true}}, always, 55, 0},
		{"seen after no answer", liveNode{away: map[types.Slot]bool{26: true}, seen: map[types.Epoch][]string{3: {"7"}}, since: 27}, always, 0, 27},
		{"the node restarts", liveNode{restarted: map[types.Epoch]bool{3: true}}, always, 47, 0},
		{"nothing said of it", liveNode{silent: []string{"7"}}, always, 0, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := newWatcher(t, &tt.node)
			c.watchNew(7, 2)
			c.looked = 15
			var signs, found types.Slot
			for slot := types.Slot(16); slot < 80 && signs == 0 && found == 0; slot++ {
				tt.node.slot = slot
				epoch := c.epoch(slot)
				d := &epochDuties{attesters: map[types.Slot][]duty{slot: {{Validator: 8}}}}
				if tt.busy(epoch) {
					d.attesters[slot] = append(d.attesters[slot], duty{Validator: 7})
				}
				c.known = map[types.Epoch]*epochDuties{epoch: d}
				if len(c.duties(epoch).attesters[slot]) != 1 {
					t.Fatalf("slot %d: duties %v of a watched validator", slot, c.duties(epoch))
				}
				err := c.lookForOthers(t.Context(), slot)
				switch {
				case errors.Is(err, ErrDoppelganger):
					found = slot
				case (err != nil) != (tt.node.away[slot] || tt.node.lonely[slot] || tt.node.stale[slot] || tt.node.restarted[epoch] || tt.node.restarted[epoch-1] || len(tt.node.silent) > 0 && epoch > 2):
					t.Fatalf("slot %d: %v", slot, err)
				case c.watched[7] == nil:
					signs = slot
					if tt.busy(epoch) && len(c.duties(epoch).attesters[slot]) != 2 {
						t.Errorf("no duties after the watch")
					}
				}
			}
			if signs != tt.signs || found != tt.found {
				t.Errorf("may sign after slot %d and another client seen in %d, want %d and %d", signs, found, tt.signs, tt.found)
			}
		})
	}
}

// Slots in which nobody looked are not ones without another client.
func TestDoppelgangerAfterSuspension(t *testing.T) {
	t.Parallel()
	node := &liveNode{}
	c := newWatcher(t, node)
	c.watchNew(7, 2)
	c.looked = 23
	for _, slot := range []types.Slot{24, 25, 39} {
		epoch := c.epoch(slot)
		c.known = map[types.Epoch]*epochDuties{epoch: {attesters: map[types.Slot][]duty{slot: {{Validator: 7}}}}}
		if err := c.lookForOthers(t.Context(), slot); err != nil {
			t.Fatal(err)
		}
	}
	if c.watched[7] == nil {
		t.Error("may sign after 13 slots in which nobody looked")
	}
}

// Without a vote to send, a client that runs may be silent.
func TestOnlyVotesTell(t *testing.T) {
	t.Parallel()
	d := &epochDuties{proposers: map[types.Slot]types.ValidatorIndex{1: 7}, payload: map[types.Slot][]types.ValidatorIndex{1: {7}}}
	if d.votes(7) {
		t.Error("a proposal or payload vote counts as one")
	}
	if d.attesters = map[types.Slot][]duty{1: {{Validator: 7}}}; !d.votes(7) {
		t.Error("a vote does not count")
	}
}

func TestWatchedDuties(t *testing.T) {
	t.Parallel()
	c := newWatcher(t, &liveNode{})
	d := &epochDuties{
		proposers: map[types.Slot]types.ValidatorIndex{1: 7, 2: 8}, attesters: map[types.Slot][]duty{1: {{Validator: 7}}, 2: {{Validator: 8}, {Validator: 7}}},
		payload: map[types.Slot][]types.ValidatorIndex{1: {7, 8, 7}, 3: {7}}, sync: []syncDuty{{Validator: 7}, {Validator: 8}}, dependentRoot: types.Root{1},
	}
	c.known = map[types.Epoch]*epochDuties{0: d}
	c.watchNew(7, 0)
	if c.duties(0) != d {
		t.Error("a validator is watched from the first epoch of the chain")
	}
	c.watchNew(7, 1)
	got := c.duties(0)
	if fmt.Sprintf("%v %+v %v %v", got.proposers, got.attesters[2][0].Validator, got.payload, got.sync) != "map[2:8] 8 map[1:[8]] [{8 []}]" || len(got.attesters) != 1 || len(got.attesters[2]) != 1 || got.dependentRoot != d.dependentRoot {
		t.Errorf("duties %+v", got)
	}
	if len(d.payload[1]) != 3 || len(d.attesters[2]) != 2 || len(d.proposers) != 2 || len(d.sync) != 2 {
		t.Errorf("changed what is known: %+v", d)
	}
	if d.payload = nil; c.duties(0).payload != nil {
		t.Error("payload duties that are not known look like none")
	}
	c.Doppelganger = false
	if c.watchNew(8, 1); c.watched[8] != nil {
		t.Error("watched without being asked to")
	}
}

// The client stops once it sees another with its validators.
func TestDoppelgangerStopsTheClient(t *testing.T) {
	t.Parallel()
	c := newWatcher(t, &liveNode{seen: map[types.Epoch][]string{2: {"7"}}})
	c.changed = make(chan struct{})
	c.genesisMs = clock.UnixMilli(c.Clock) - 16*c.config.SlotDurationMs - c.config.SlotDurationMs*95/100
	c.watchNew(7, 1)
	done := make(chan error, 1)
	go func() { done <- c.run(t.Context()) }()
	select {
	case err := <-done:
		if !errors.Is(err, ErrDoppelganger) || !strings.Contains(err.Error(), "[7]") {
			t.Errorf("ended with %v, want %v", err, ErrDoppelganger)
		}
	case <-time.After(20 * time.Second):
		t.Error("still runs")
	}
}
