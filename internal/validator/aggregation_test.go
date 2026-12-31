package validator

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/geanlabs/gean/internal/core/clock"
	"github.com/geanlabs/gean/internal/crypto/keys"
	"github.com/geanlabs/gean/internal/signer"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/testing/testchain"
	"github.com/geanlabs/gean/testing/testkeys"
)

// recordingNode answers requests by path, and keeps the bodies of those it gets.
type recordingNode struct {
	answers map[string]string
	mu      sync.Mutex
	bodies  map[string]string
}

func (n *recordingNode) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	n.mu.Lock()
	defer n.mu.Unlock()
	n.bodies[r.URL.Path] += r.Header.Get("Eth-Consensus-Version") + string(body)
	answer, ok := n.answers[r.URL.Path]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
	}
	_, _ = w.Write([]byte(answer))
}

// newBLSClient returns a client in the middle of a slot of a chain that gets to Heze in epoch 1, and to Izar in epoch 9.
// Validator 7 has a BLS key.
func newBLSClient(t *testing.T, slot types.Slot, node *recordingNode) *client {
	t.Helper()
	c, err := types.ParseConfig(testchain.BLSConfigYAML(t, 1, 9))
	if err != nil {
		t.Fatal(err)
	}
	node.bodies = map[string]string{}
	server := httptest.NewServer(node)
	t.Cleanup(server.Close)
	dir := t.TempDir()
	testkeys.WriteBLS(t, dir+"/keys", dir+"/secrets", [32]byte{31: 1})
	loaded, err := keys.LoadBLS(t.Context(), dir+"/keys", dir+"/secrets")
	if err != nil {
		t.Fatal(err)
	}
	s, err := signer.New(signer.Options{Config: c, Dir: dir + "/signing", GenesisValidatorsRoot: types.Root{1}, BLSKeys: loaded, NewKeys: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	const genesisMs = 1_000_000
	return &client{
		Config: Config{Clock: fastClock{start: clock.FromUnixMilli(genesisMs + uint64(slot)*c.SlotDurationMs + c.SlotDurationMs/2), began: time.Now(), speed: 1}},
		config: c, nodes: usableNodes(t, c, server.URL), metrics: newMetrics(), signer: s, genesisMs: genesisMs, changed: make(chan struct{}),
		byIndex: map[types.ValidatorIndex]account{7: {bls: loaded[0]}},
	}
}

// The proposers of Izar's first epoch are drawn again at its start, so nobody takes what they want of builders.
func TestNoPreferencesForTheUpgrade(t *testing.T) {
	t.Parallel()
	const path = "/eth/v1/validator/proposer_preferences"
	for epoch, want := range map[types.Epoch]bool{8: true, 9: false} {
		node := &recordingNode{answers: map[string]string{path: "{}"}}
		// Epoch 8 starts with slot 64.
		c := newBLSClient(t, 65, node)
		c.known = map[types.Epoch]*epochDuties{epoch: {proposers: map[types.Slot]types.ValidatorIndex{types.Slot(epoch)*8 + 5: 7}}}
		if epoch == 9 {
			c.byIndex[7] = account{pq: &keys.Key{}}
		}
		for range 2 {
			if err := c.sendPreferences(t.Context(), 65); err != nil {
				t.Errorf("epoch %d: %v", epoch, err)
			}
		}
		if got := node.bodies[path]; strings.HasPrefix(got, "heze[") != want || strings.Count(got, "proposal_slot") > 1 {
			t.Errorf("epoch %d: sent %q, want any: %t, and once", epoch, got, want)
		}
	}
}

// The members of the sync committee sign for the block of the next slot, whose epoch may have another committee.
func TestSyncCommitteeOfTheNextSlot(t *testing.T) {
	t.Parallel()
	const path = "/eth/v1/beacon/pool/sync_committees"
	member := &epochDuties{sync: []syncDuty{{Validator: 7}}}
	for _, tt := range []struct {
		name       string
		optimistic string
		known      map[types.Epoch]*epochDuties
		signs      bool
	}{
		{"of the next epoch", "false", map[types.Epoch]*epochDuties{7: {}, 8: member}, true},
		{"of the epoch that ends", "false", map[types.Epoch]*epochDuties{7: member, 8: {}}, false},
		{"unverified head", "true", map[types.Epoch]*epochDuties{8: member}, false},
	} {
		node := &recordingNode{answers: map[string]string{
			path: "{}", "/eth/v1/beacon/blocks/head/root": `{"execution_optimistic":` + tt.optimistic + `,"data":{"root":"0x` + strings.Repeat("22", 32) + `"}}`,
		}}
		c := newBLSClient(t, 63, node)
		c.known = tt.known
		if err := c.signHead(t.Context(), 63); (err != nil) != (tt.optimistic == "true") {
			t.Errorf("%s: %v", tt.name, err)
		}
		if got := node.bodies[path]; strings.Contains(got, `"slot":"63"`) != tt.signs {
			t.Errorf("%s: sent %q, want any: %t", tt.name, got, tt.signs)
		}
	}
}

// A validator aggregates only if its proof selects it, and the node is told of all of them.
func TestSubscribe(t *testing.T) {
	t.Parallel()
	const path = "/eth/v1/validator/beacon_committee_subscriptions"
	node := &recordingNode{answers: map[string]string{path: "{}", "/eth/v1/validator/sync_committee_subscriptions": "{}"}}
	c := newBLSClient(t, 60, node)
	small, over := duty{Validator: 7, Slot: 62, Length: 16, Committees: 1}, duty{Validator: 7, Slot: 60, Length: 16, Committees: 1}
	large := duty{Validator: 7, Slot: 66, Committee: 3, Length: 1 << 60, Committees: 4}
	c.known = map[types.Epoch]*epochDuties{
		7: {attesters: map[types.Slot][]duty{60: {over}, 62: {small}}},
		8: {attesters: map[types.Slot][]duty{66: {large}}, sync: []syncDuty{{Validator: 7, Places: []string{"3"}}}},
	}
	if err := c.subscribe(t.Context(), 60); err != nil {
		t.Fatal(err)
	}
	got := node.bodies[path]
	for _, want := range []string{
		`{"committee_index":"0","committees_at_slot":"1","is_aggregator":true,"slot":"62","validator_index":"7"}`,
		`{"committee_index":"3","committees_at_slot":"4","is_aggregator":false,"slot":"66","validator_index":"7"}`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("%s is not in %s", want, got)
		}
	}
	if strings.Contains(got, `"slot":"60"`) || len(c.proofs) != 3 {
		t.Errorf("sent %s with %d proofs", got, len(c.proofs))
	}
	if got := node.bodies["/eth/v1/validator/sync_committee_subscriptions"]; !strings.Contains(got, `"until_epoch":"9"`) {
		t.Errorf("sync committee: %s", got)
	}
}

// Before Gloas starts, nobody knows who votes on payloads in its first epoch, but the other duties are known.
func TestDutiesBeforeGloas(t *testing.T) {
	t.Parallel()
	config, err := types.ParseConfig(testchain.FuluConfigYAML(t, 8))
	if err != nil {
		t.Fatal(err)
	}
	const none = `{"dependent_root":"0x2222222222222222222222222222222222222222222222222222222222222222","data":[]}`
	for slot, want := range map[types.Slot]bool{60: false, 64: true} {
		node := &recordingNode{answers: map[string]string{
			"/eth/v2/validator/duties/proposer/8": none, "/eth/v1/validator/duties/attester/8": none, "/eth/v1/validator/duties/ptc/8": none,
		}}
		c := newBLSClient(t, slot, node)
		c.config = config
		duties, err := c.fetch(t.Context(), 8, []string{"7"})
		if err != nil {
			t.Fatalf("slot %d: %v", slot, err)
		}
		if _, asked := node.bodies["/eth/v1/validator/duties/ptc/8"]; asked != want || (duties.payload != nil) != want {
			t.Errorf("slot %d: asked for payload duties: %t, known: %t, want %t", slot, asked, duties.payload != nil, want)
		}
	}
}
