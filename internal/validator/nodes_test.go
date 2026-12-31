package validator

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/geanlabs/gean/internal/core/clock"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/testing/testchain"
)

// usableNodes has nodes that were checked, and are ready.
func usableNodes(t *testing.T, c *types.Config, urls ...string) *beaconNodes {
	t.Helper()
	nodes, err := newBeaconNodes(c, urls, clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range nodes.list {
		n.ours = true
	}
	return nodes
}

const ourGenesis = `{"genesis_time":"5","genesis_validators_root":"0x01","genesis_fork_version":"0x09000001"}`

// statusNode is a node that says how it is. It hangs if that is empty.
type statusNode struct {
	mu              sync.Mutex
	genesis, status string
	asked           int
}

func (n *statusNode) set(genesis, status string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.genesis, n.status = genesis, status
}

func (n *statusNode) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	n.mu.Lock()
	genesis, status := n.genesis, n.status
	if !strings.HasPrefix(r.URL.Path, "/eth/") {
		n.asked++
	}
	n.mu.Unlock()
	switch {
	case status == "":
		<-r.Context().Done()
	case r.URL.Path == "/eth/v1/beacon/genesis":
		_, _ = fmt.Fprintf(w, `{"data":%s}`, genesis)
	case r.URL.Path == "/eth/v1/node/syncing":
		_, _ = fmt.Fprintf(w, `{"data":{%s}}`, status)
	case r.URL.Path == "/none":
		w.WriteHeader(http.StatusNotFound)
	}
}

// startStatusNodes returns nodes that nobody checked yet, which get 100 ms to answer.
func startStatusNodes(t *testing.T, count int) (*beaconNodes, []*statusNode) {
	t.Helper()
	var urls []string
	var servers []*statusNode
	for range count {
		n := &statusNode{genesis: ourGenesis, status: `"sync_distance":"0"`}
		server := httptest.NewServer(n)
		t.Cleanup(server.Close)
		urls, servers = append(urls, server.URL), append(servers, n)
	}
	nodes, err := newBeaconNodes(testchain.Config(t), urls, clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	nodes.patience, nodes.genesis = 100*time.Millisecond, genesis{Time: 5, ValidatorsRoot: "0x01"}
	return nodes, servers
}

func (b *beaconNodes) order(q query) (order []int) {
	for _, n := range b.usable(q) {
		order = append(order, slices.Index(b.list, n))
	}
	return order
}

func TestFittestNodeFirst(t *testing.T) {
	t.Parallel()
	nodes, servers := startStatusNodes(t, 8)
	if got := nodes.order(query{}); len(got) != 0 {
		t.Errorf("uses nodes %v before any was checked", got)
	}
	check := func() {
		var group sync.WaitGroup
		for _, n := range nodes.list {
			group.Go(func() { nodes.check(t.Context(), n) })
		}
		group.Wait()
	}
	check()
	if got := nodes.order(query{first: nodes.list[5]}); !slices.Equal(got, []int{5, 0, 1, 2, 3, 4, 6, 7}) {
		t.Errorf("equal nodes in the order %v", got)
	}
	servers[0].set(ourGenesis, "")
	servers[1].set(ourGenesis, `"sync_distance":"99","is_syncing":true`)
	servers[2].set(ourGenesis, `"sync_distance":"9"`)
	servers[3].set(ourGenesis, `"sync_distance":"0","is_optimistic":true`)
	servers[4].set(strings.Replace(ourGenesis, "0x01", "0x02", 1), `"sync_distance":"0"`)
	servers[5].set(ourGenesis, `"sync_distance":"0","el_offline":true`)
	servers[6].set(ourGenesis, `"sync_distance":"8"`)
	check()
	if got := nodes.order(query{}); !slices.Equal(got, []int{6, 7, 3, 5, 2, 1, 0}) {
		t.Errorf("to ask: %v", got)
	}
	if got := nodes.order(query{toSign: true}); !slices.Equal(got, []int{6, 7, 5, 2, 0}) {
		t.Errorf("to ask for what is signed: %v", got)
	}
	servers[4].set(ourGenesis, `"sync_distance":"0"`)
	servers[0].set(ourGenesis, `"sync_distance":"0"`)
	servers[7].set(strings.Replace(ourGenesis, "0x09000001", "0x09000002", 1), `"sync_distance":"0"`)
	check()
	if got := nodes.order(query{}); !slices.Equal(got, []int{0, 4, 6, 3, 5, 2, 1}) {
		t.Errorf("to ask after two came back: %v", got)
	}
}

// A node that hangs costs its time once, and one that says no is still asked first the next time.
func TestNextNodeAnswers(t *testing.T) {
	t.Parallel()
	nodes, servers := startStatusNodes(t, 2)
	for _, n := range nodes.list {
		nodes.check(t.Context(), n)
	}
	get := func(ctx context.Context, path string) (string, error) {
		return ask(ctx, nodes, query{}, func(ctx context.Context, n *beaconNode) (string, error) {
			return n.name, n.json(ctx, "GET", path, nil, nil)
		})
	}
	if _, err := get(t.Context(), "/none"); err == nil || !refused(err) || strings.Count(err.Error(), "status 404") != 2 {
		t.Errorf("both say no: %v", err)
	}
	if got := nodes.order(query{}); !slices.Equal(got, []int{0, 1}) {
		t.Errorf("order %v after both said no", got)
	}
	servers[0].set(ourGenesis, "")
	for range 2 {
		if name, err := get(t.Context(), "/some"); err != nil || name != nodes.list[1].name {
			t.Errorf("node %s answers, %v, want the second", name, err)
		}
	}
	servers[0].mu.Lock()
	asked := servers[0].asked
	servers[0].mu.Unlock()
	if asked != 2 {
		t.Errorf("the node that hangs was asked %d times, want 2", asked)
	}
	// The first may have taken it, so together they did not refuse.
	nodes.list[0].rank = ready
	if _, err := get(t.Context(), "/none"); err == nil || refused(err) || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("one hangs and one says no: %v", err)
	}
	results, err := nodes.everywhere(t.Context(), func(context.Context, *beaconNode) error { return nil })
	if _, asked := results[nodes.list[0]]; asked || len(results) != 1 || err != nil {
		t.Errorf("told %d nodes, %v, want only the one that answers", len(results), err)
	}
	// One that hangs does not hold up what all are told.
	nodes.list[0].rank = ready
	results, err = nodes.everywhere(t.Context(), func(ctx context.Context, n *beaconNode) error { return n.json(ctx, "POST", "/some", nil, nil) })
	if len(results) != 2 || results[nodes.list[1]] != nil || !errors.Is(err, context.DeadlineExceeded) || nodes.list[0].rank != failing {
		t.Errorf("told %d nodes: %v", len(results), err)
	}
	// Time that ran out for the client is no fault of the node.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := get(ctx, "/some"); err == nil || nodes.list[1].rank != ready {
		t.Errorf("%v, and the node %s", err, nodes.list[1].rank)
	}
}

func TestBeaconNodeAddresses(t *testing.T) {
	t.Parallel()
	for _, urls := range [][]string{{}, {""}, {"http://a", "http://a/"}, {"http://a", "b:5052"}} {
		if _, err := newBeaconNodes(testchain.Config(t), urls, clock.Real{}); err == nil {
			t.Errorf("took %q", urls)
		}
	}
}

// The block of a slot is there for a node only once that node says so.
func TestAwaitsTheNodeThatIsAsked(t *testing.T) {
	t.Parallel()
	c := newWatcher(t, &liveNode{})
	c.changed = make(chan struct{})
	a, b := c.nodes.list[0], &beaconNode{seen: map[string]types.Slot{"head": 3}}
	due := time.Now().Add(20 * time.Millisecond)
	if c.await(t.Context(), a, "head", 3, due) || !c.await(t.Context(), b, "head", 3, due) {
		t.Error("took the event of another node")
	}
}

// Another node that takes over the watch may not have run for long, so it starts anew.
func TestDoppelgangerWithTwoNodes(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name          string
		first, second liveNode
		signs, found  types.Slot
	}{
		{"both answer", liveNode{}, liveNode{}, 39, 0},
		{"the second is away", liveNode{}, liveNode{away: map[types.Slot]bool{26: true, 39: true}}, 39, 0},
		{"the first is away", liveNode{away: map[types.Slot]bool{26: true}}, liveNode{}, 47, 0},
		{"only the second sees another", liveNode{}, liveNode{seen: map[types.Epoch][]string{4: {"7"}}}, 0, 32},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := newWatcher(t, &tt.first)
			second := newWatcher(t, &tt.second)
			c.nodes.list = append(c.nodes.list, second.nodes.list...)
			c.watchNew(7, 2)
			c.looked = 15
			var signs, found types.Slot
			for slot := types.Slot(16); slot < 80 && signs == 0 && found == 0; slot++ {
				tt.first.slot, tt.second.slot = slot, slot
				c.known = map[types.Epoch]*epochDuties{c.epoch(slot): {attesters: map[types.Slot][]duty{slot: {{Validator: 7}}}}}
				err := c.lookForOthers(t.Context(), slot)
				switch {
				case errors.Is(err, ErrDoppelganger):
					found = slot
				case err != nil:
					t.Fatalf("slot %d: %v", slot, err)
				case c.watched[7] == nil:
					signs = slot
				}
			}
			if signs != tt.signs || found != tt.found {
				t.Errorf("may sign after slot %d and another client seen in %d, want %d and %d", signs, found, tt.signs, tt.found)
			}
		})
	}
}

// A node that lacks the block of a slot has no payload vote to give, but another may.
func TestPayloadVoteOfAnotherNode(t *testing.T) {
	t.Parallel()
	const votes = "/eth/v1/beacon/pool/payload_attestations"
	data := `{"data":{"beacon_block_root":"0x` + strings.Repeat("22", 32) + `","slot":"63","payload_present":true,"blob_data_available":true}}`
	for _, has := range []bool{true, false} {
		second := &recordingNode{answers: map[string]string{votes: "{}"}}
		c := newBLSClient(t, 63, second)
		var asked atomic.Int32
		lacking := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost {
				w.WriteHeader(http.StatusNotFound) // The vote goes to the other node.
				return
			}
			asked.Add(1)
			w.WriteHeader(http.StatusNoContent)
		})
		first := httptest.NewServer(lacking)
		t.Cleanup(first.Close)
		urls := []string{first.URL, c.nodes.list[0].url}
		if has {
			second.answers["/eth/v1/validator/payload_attestation_data"] = data
		} else {
			other := httptest.NewServer(lacking)
			t.Cleanup(other.Close)
			urls[1] = other.URL
		}
		c.nodes = usableNodes(t, c.config, urls...)
		c.genesisMs -= c.config.SlotDurationMs / 2 // The vote is due.
		c.known = map[types.Epoch]*epochDuties{7: {payload: map[types.Slot][]types.ValidatorIndex{63: {7}}}}
		if err := c.votePayload(t.Context(), 63); err != nil {
			t.Errorf("the second has it %t: %v", has, err)
		}
		if got := second.bodies[votes]; (got != "") != has || asked.Load() == 0 {
			t.Errorf("the second has it %t: sent %q", has, got)
		}
		if n := c.nodes.list[0]; n.rank != ready {
			t.Errorf("a node without the block %s", n.rank)
		}
		if has {
			// That one has none does not hide that the other fails.
			delete(second.answers, "/eth/v1/validator/payload_attestation_data")
			if err := c.votePayload(t.Context(), 63); err == nil {
				t.Error("no error of a node that fails")
			}
		}
	}
}

// Duties are what validators sign by, so a node that syncs is not asked for them.
func TestNoDutiesFromSyncingNodes(t *testing.T) {
	t.Parallel()
	var asked atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	t.Cleanup(server.Close)
	config := testchain.Config(t)
	c := &client{config: config, nodes: usableNodes(t, config, server.URL)}
	for _, unfit := range []bool{true, false} {
		asked.Store(0)
		c.nodes.list[0].unfit = unfit
		_, err := c.fetch(t.Context(), 3, []string{"7"})
		_, syncErr := c.syncDuties(t.Context(), 3, []string{"7"})
		if errors.Is(err, errNoNode) != unfit || errors.Is(syncErr, errNoNode) != unfit || (asked.Load() == 0) != unfit {
			t.Errorf("unfit %t: asked %d times, %v, %v", unfit, asked.Load(), err, syncErr)
		}
	}
}
