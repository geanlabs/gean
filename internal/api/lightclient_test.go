package api

import (
	"bufio"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/geanlabs/gean/internal/core/storage"
	"github.com/geanlabs/gean/internal/importer"
	"github.com/geanlabs/gean/internal/lightclient"
	"github.com/geanlabs/gean/internal/store"
	"github.com/geanlabs/gean/internal/transition/rules"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/fulu"
	"github.com/geanlabs/gean/internal/types/gloas"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/versioned"
	"github.com/geanlabs/gean/testing/testchain"
)

// proves folds a branch as a light client does, and reports whether it leads from a leaf at an index to a root.
func proves(leaf types.Root, branch []types.Root, index int, root types.Root) bool {
	for _, sibling := range branch {
		if index%2 == 1 {
			leaf = sha256.Sum256(append(sibling[:], leaf[:]...))
		} else {
			leaf = sha256.Sum256(append(leaf[:], sibling[:]...))
		}
		index /= 2
	}
	return index == 1 && leaf == root
}

// lightClient follows the chain by what the API says, and holds it against the blocks.
type lightClient struct {
	*blsFixture
	blocks map[types.Root]*versioned.Block
	// roots has the blocks by slot.
	roots map[types.Slot]types.Root
}

func (c *lightClient) header(what string, h *gloas.LightClientHeader) {
	c.t.Helper()
	block := c.blocks[c.hash(&h.Beacon)]
	if block == nil {
		c.t.Fatalf("%s: the header of slot %d is of no block", what, h.Beacon.Slot)
	}
	own, want := block.ExecutionHashes()
	gindex, branch := gloas.ExecutionBlockHashGindex, h.ExecutionBranch[:]
	if block.Fulu != nil {
		// The branch is shorter, with zeros before it.
		want, gindex = own, fulu.ExecutionBlockHashGindex
		for len(branch) > 0 && branch[0] == (types.Root{}) {
			branch = branch[1:]
		}
	}
	if h.ExecutionBlockHash != want || !proves(types.Root(h.ExecutionBlockHash), branch, gindex, h.Beacon.BodyRoot) {
		c.t.Errorf("%s: execution block hash %x of slot %d is not proven", what, h.ExecutionBlockHash, h.Beacon.Slot)
	}
}

// signature checks that the block of a slot has it, and signs its parent.
func (c *lightClient) signature(what string, attested *gloas.LightClientHeader, aggregate *heze.SyncAggregate, slot types.Slot) {
	c.t.Helper()
	c.header(what, attested)
	block := c.blocks[c.roots[slot]]
	if block == nil || block.Header().ParentRoot != c.hash(&attested.Beacon) || c.hash(&c.body(block).SyncAggregate) != c.hash(aggregate) {
		c.t.Errorf("%s: the signature is not that of slot %d", what, slot)
	}
}

func (c *lightClient) finality(what string, attested, finalized *gloas.LightClientHeader, branch [9]types.Root) {
	c.t.Helper()
	root := types.Root{}
	if *finalized != (gloas.LightClientHeader{}) {
		c.header(what, finalized)
		root = c.hash(&finalized.Beacon)
	}
	if !proves(root, branch[:], gloas.FinalizedRootGindex, attested.Beacon.StateRoot) {
		c.t.Errorf("%s: finalized slot %d is not proven", what, finalized.Beacon.Slot)
	}
}

// bootstrap reads that of a slot, whose current committee has to be proven.
func (c *lightClient) bootstrap(slot types.Slot) {
	c.t.Helper()
	what, start := fmt.Sprintf("bootstrap of slot %d", slot), new(gloas.LightClientBootstrap)
	path := "/eth/v1/beacon/light_client/bootstrap/" + hexRoot(c.roots[slot])
	got := c.ask("GET", path, "")
	c.read(got, "data", start)
	c.header(what, &start.Header)
	if at(c.t, got, "version") != c.config.ForkAt(c.epoch(slot)).String() || c.hash(&start.Header.Beacon) != c.roots[slot] ||
		!proves(c.hash(&start.CurrentSyncCommittee), start.CurrentSyncCommitteeBranch[:], gloas.CurrentSyncCommitteeGindex, start.Header.Beacon.StateRoot) {
		c.t.Errorf("%s is wrong", what)
	}
	encoded, err := c.config.SSZ().MarshalSSZ(start)
	if response := c.do("GET", path, "application/octet-stream", ""); err != nil || response.Body.String() != string(encoded) {
		c.t.Errorf("%s: other data in SSZ: status %d, %v", what, response.Code, err)
	}
}

func (c *lightClient) updates(query string) (updates []*gloas.LightClientUpdate) {
	c.t.Helper()
	path := "/eth/v1/beacon/light_client/updates?" + query
	answers, ok := c.ask("GET", path, "").([]any)
	if !ok {
		c.t.Fatalf("%s: no list", query)
	}
	rest := c.do("GET", path, "application/octet-stream", "").Body.Bytes()
	for _, answer := range answers {
		u := new(gloas.LightClientUpdate)
		c.read(answer, "data", u)
		updates = append(updates, u)
		epoch := c.epoch(u.AttestedHeader.Beacon.Slot)
		if fork := at(c.t, answer, "version"); fork != c.config.ForkAt(epoch).String() {
			c.t.Errorf("%s: an update of %v", query, fork)
		}
		encoded, err := c.config.SSZ().MarshalSSZ(u)
		if err != nil {
			c.t.Fatal(err)
		}
		digest := c.config.ComputeForkDigest(c.node.GenesisRoot, epoch)
		want := append(binary.LittleEndian.AppendUint64(nil, uint64(4+len(encoded))), append(digest[:], encoded...)...)
		if len(rest) < len(want) || string(rest[:len(want)]) != string(want) {
			c.t.Fatalf("%s: other data in SSZ", query)
		}
		rest = rest[len(want):]
	}
	if len(rest) != 0 {
		c.t.Errorf("%s: %d bytes more in SSZ", query, len(rest))
	}
	return updates
}

// restart checks that a node that starts from what is stored has the same data.
func (c *lightClient) restart(finalized, head types.Slot) {
	c.t.Helper()
	i, err := importer.Open(c.config, c.node.Store, testchain.AnySignature)
	if err == nil {
		err = errors.Join(i.OnTick(i.ForkChoice().SlotStartMs(head)), i.Replay())
	}
	if err != nil {
		c.t.Fatal(err)
	}
	var chain []lightclient.Place
	for slot := finalized + 1; slot <= head; slot++ {
		chain = append(chain, lightclient.Place{Slot: slot, Root: c.roots[slot]})
	}
	light := i.LightClients()
	finality, err1 := light.Finality(i.Rules(), chain, i.State)
	optimistic, err2 := light.Optimistic(chain)
	best, err3 := light.Best(i.Rules(), 1, chain, i.State)
	if err := errors.Join(err1, err2, err3); err != nil {
		c.t.Fatal(err)
	}
	wantFinality, wantOptimistic := new(gloas.LightClientFinalityUpdate), new(gloas.LightClientOptimisticUpdate)
	c.read(c.ask("GET", "/eth/v1/beacon/light_client/finality_update", ""), "data", wantFinality)
	c.read(c.ask("GET", "/eth/v1/beacon/light_client/optimistic_update", ""), "data", wantOptimistic)
	if c.hash(finality) != c.hash(wantFinality) || c.hash(optimistic) != c.hash(wantOptimistic) || c.hash(best) != c.hash(c.updates("start_period=1&count=1")[0]) {
		c.t.Error("other light client data after a restart")
	}
}

// unasked checks that the best updates are stored without a client that asks for them before their blocks are final.
func (c *lightClient) unasked(finalized types.Slot, want []*gloas.LightClientUpdate) {
	c.t.Helper()
	st, r, state := store.New(c.config, storage.NewInMemoryBackend()), rules.New(c.config), c.keys.State
	genesis := lightclient.Place{Root: c.hash(c.keys.Genesis.Message())}
	if err := st.Init(genesis.Root, c.keys.Genesis, state); err != nil {
		c.t.Fatal(err)
	}
	light, chain := lightclient.NewKeeper(c.config, st), []lightclient.Place{genesis}
	for slot := types.Slot(1); slot <= finalized; slot++ {
		root := c.roots[slot]
		block := c.blocks[root]
		err := st.PutBlock(root, block)
		if err == nil {
			err = light.Add(r, root, block, state)
		}
		if err == nil {
			state, err = r.Apply(state, block, rules.Trusting)
		}
		chain = append(chain, lightclient.Place{Slot: slot, Root: root})
		// The rest comes after a restart.
		if err == nil && (slot == 30 || slot == finalized) {
			err = light.Settle(chain)
			light, chain = lightclient.NewKeeper(c.config, st), chain[len(chain)-1:]
		}
		if err != nil {
			c.t.Fatalf("slot %d: %v", slot, err)
		}
	}
	got, err := st.LightClientUpdate(0)
	if err != nil || got == nil || c.hash(got) != c.hash(want[0]) {
		c.t.Errorf("the best update of period 0 is not stored: %t, %v", got != nil, err)
	}
}

// The sync committee is silent at first, and again at the start of its next period.
func TestLightClient(t *testing.T) {
	t.Parallel()
	f := newBLSFixture(t, 1000)
	perEpoch := types.Slot(f.config.SlotsPerEpoch)
	perPeriod := perEpoch * types.Slot(f.config.EpochsPerSyncCommitteePeriod)
	const first = 13
	f.unsigned = map[types.Slot]bool{perPeriod: true}
	for slot := range types.Slot(first) {
		f.unsigned[slot] = true
	}
	c := &lightClient{f, map[types.Root]*versioned.Block{}, map[types.Slot]types.Root{}}
	server := httptest.NewServer(f.handler)
	defer server.Close()
	response, err := http.Get(server.URL + "/eth/v1/events?topics=light_client_finality_update,light_client_optimistic_update")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close() //nolint:errcheck // It was only read.
	lines := bufio.NewScanner(response.Body)
	lines.Buffer(nil, 1<<20)
	event := func(topic string) any {
		t.Helper()
		var text [3]string
		for i := range text {
			if !lines.Scan() {
				t.Fatalf("the stream ended: %v", lines.Err())
			}
			text[i] = lines.Text()
		}
		var got any
		if err := json.Unmarshal([]byte(strings.TrimPrefix(text[1], "data: ")), &got); err != nil || text[0] != "event: "+topic {
			t.Fatalf("%.200q, %v, want a %s event", text, err, topic)
		}
		return got
	}

	for _, path := range []string{"finality_update", "optimistic_update", "bootstrap/" + hexRoot(types.Root{1})} {
		if code, _ := f.get("GET", "/eth/v1/beacon/light_client/"+path, ""); code != 404 {
			t.Errorf("%s of nothing: status %d, want 404", path, code)
		}
	}
	var told gloas.LightClientHeader
	last := perPeriod + 2*perEpoch
	for slot := types.Slot(1); slot <= last; slot++ {
		block := f.propose(slot)
		c.roots[slot] = f.hash(block.Message())
		c.blocks[c.roots[slot]] = block
		if slot > 1 && !f.unsigned[slot-1] {
			finality, optimistic := new(gloas.LightClientFinalityUpdate), new(gloas.LightClientOptimisticUpdate)
			f.read(f.ask("GET", "/eth/v1/beacon/light_client/finality_update", ""), "data", finality)
			f.read(f.ask("GET", "/eth/v1/beacon/light_client/optimistic_update", ""), "data", optimistic)
			for what, signed := range map[string]types.Slot{"finality update": finality.SignatureSlot, "optimistic update": optimistic.SignatureSlot} {
				if signed != slot {
					t.Errorf("slot %d: %s of slot %d", slot, what, signed)
				}
			}
			c.signature("finality update", &finality.AttestedHeader, &finality.SyncAggregate, slot)
			c.signature("optimistic update", &optimistic.AttestedHeader, &optimistic.SyncAggregate, slot)
			c.finality("finality update", &finality.AttestedHeader, &finality.FinalizedHeader, finality.FinalityBranch)
			if finality.FinalizedHeader != told || slot == first+1 {
				told = finality.FinalizedHeader
				sent := new(gloas.LightClientFinalityUpdate)
				f.read(event("light_client_finality_update"), "data", sent)
				if f.hash(sent) != f.hash(finality) {
					t.Errorf("slot %d: another finality update in the event", slot)
				}
			}
			sent := new(gloas.LightClientOptimisticUpdate)
			f.read(event("light_client_optimistic_update"), "data", sent)
			if f.hash(sent) != f.hash(optimistic) {
				t.Errorf("slot %d: another optimistic update in the event", slot)
			}
		}
		f.attest(slot)
		f.clock.Advance(f.untilSlot(slot + 1))
	}

	summary := f.node.Summary()
	if summary.FinalizedSlot < perPeriod || told.Beacon.Slot < perPeriod-perEpoch {
		t.Fatalf("finalized slot %d, and a light client knows of %d", summary.FinalizedSlot, told.Beacon.Slot)
	}
	// The states of the first ones are gone, and that of the last is not final.
	for slot := perEpoch; slot < last; slot += perEpoch {
		c.bootstrap(slot)
	}
	c.bootstrap(last)
	if code, _ := f.get("GET", "/eth/v1/beacon/light_client/bootstrap/"+hexRoot(c.roots[perEpoch+1]), ""); code != 404 {
		t.Errorf("bootstrap of a finalized block that no checkpoint has: status %d, want 404", code)
	}

	// All signed, so the best update is the first with a finalized block of the same period, and in its period.
	updates := c.updates("start_period=0&count=5")
	if len(updates) != 2 {
		t.Fatalf("%d updates, want 2", len(updates))
	}
	for period, want := range []types.Slot{first, perPeriod + 1} {
		u, what := updates[period], fmt.Sprintf("update of period %d", period)
		c.signature(what, &u.AttestedHeader, &u.SyncAggregate, u.SignatureSlot)
		c.finality(what, &u.AttestedHeader, &u.FinalizedHeader, u.FinalityBranch)
		state := u.AttestedHeader.Beacon.StateRoot
		if !proves(f.hash(&u.NextSyncCommittee), u.NextSyncCommitteeBranch[:], gloas.NextSyncCommitteeGindex, state) {
			t.Errorf("%s: the next committee is not proven", what)
		}
		if period == 0 && u.AttestedHeader.Beacon.Slot != want {
			t.Errorf("%s is of slot %d, want %d", what, u.AttestedHeader.Beacon.Slot, want)
		}
		if got := uint64(u.AttestedHeader.Beacon.Slot) / uint64(perPeriod); got != uint64(period) { //nolint:gosec // It is small.
			t.Errorf("%s is of period %d", what, got)
		}
	}
	c.restart(summary.FinalizedSlot, last)
	c.unasked(summary.FinalizedSlot, updates)
	for query, want := range map[string]int{"start_period=1&count=1": 1, "start_period=0&count=1": 1, "start_period=2&count=9": 0, "start_period=0&count=0": 0, "start_period=1&count=18446744073709551615": 1} {
		if got := len(c.updates(query)); got != want {
			t.Errorf("%s: %d updates, want %d", query, got, want)
		}
	}
	for _, path := range []string{"updates", "updates?start_period=0", "updates?count=1", "updates?start_period=x&count=1", "bootstrap/head"} {
		if code, _ := f.get("GET", "/eth/v1/beacon/light_client/"+path, ""); code != 400 {
			t.Errorf("%s: status %d, want 400", path, code)
		}
	}
}
