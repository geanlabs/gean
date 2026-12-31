package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/geanlabs/gean/internal/p2p/validate"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
)

// get returns the JSON of an answer.
func (f *fixture) get(method, path, body string) (int, any) {
	f.t.Helper()
	response := f.do(method, path, "application/json", body)
	var got any
	if response.Body.Len() > 0 {
		if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil {
			f.t.Fatal(err)
		}
	}
	return response.Code, got
}

func hexRoot(root types.Root) string { return fmt.Sprintf("0x%x", root) }

// The head is of slot 42 in epoch 5, and it is slot 43.
func TestDuties(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	head := f.blocks[40]
	var all []string
	for i := range head.State.Validators {
		all = append(all, fmt.Sprintf("%q", fmt.Sprint(i)))
	}
	everyone := "[" + strings.Join(all, ",") + "]"

	code, got := f.get("GET", "/eth/v2/validator/duties/proposer/6", "")
	if code != 200 || at(t, got, "dependent_root") != hexRoot(f.blocks[38].Root) || at(t, got, "execution_optimistic") != false {
		t.Errorf("proposers of epoch 6: status %d, dependent root %v, want block 39", code, at(t, got, "dependent_root"))
	}
	for i := range 8 {
		slot := types.Slot(48 + i) //nolint:gosec // It is small.
		want, _ := transition.ProposerAt(f.config, head.State, slot)
		if at(t, got, fmt.Sprintf("data.%d.slot", i)) != decimal(slot) || at(t, got, fmt.Sprintf("data.%d.validator_index", i)) != decimal(want) {
			t.Errorf("proposer of slot %d: %v, want %d", slot, at(t, got, fmt.Sprintf("data.%d", i)), want)
		}
	}
	if code, got = f.get("GET", "/eth/v1/validator/duties/proposer/6", ""); code != 200 || at(t, got, "dependent_root") != hexRoot(head.Root) {
		t.Errorf("first version: status %d, dependent root %v, want the head", code, at(t, got, "dependent_root"))
	}

	// Every validator is in one committee of an epoch, at the place that its duty says.
	code, got = f.get("POST", "/eth/v1/validator/duties/attester/5", everyone)
	if code != 200 {
		t.Fatalf("attesters: status %d: %v", code, got)
	}
	duties := at(t, got, "data").([]any)
	if len(duties) != len(all) {
		t.Errorf("%d attester duties, want %d", len(duties), len(all))
	}
	for _, d := range duties {
		var slot, committee, position int
		if _, err := fmt.Sscan(at(t, d, "slot").(string)+" "+at(t, d, "committee_index").(string)+" "+at(t, d, "validator_committee_index").(string),
			&slot, &committee, &position); err != nil {
			t.Fatal(err)
		}
		committees, err := transition.GetBeaconCommittees(f.config, head.State, types.Slot(slot)) //nolint:gosec // It is small.
		if err != nil {
			t.Fatal(err)
		}
		if got := decimal(committees[committee][position]); got != at(t, d, "validator_index") {
			t.Errorf("duty %v is of validator %s", d, got)
		}
	}
	if code, got = f.get("POST", "/eth/v1/validator/duties/attester/5", `["3"]`); code != 200 || len(at(t, got, "data").([]any)) != 1 {
		t.Errorf("one attester: status %d, %v", code, got)
	}

	// Those of the head's slot are the ones whose votes on its payload count.
	code, got = f.get("POST", "/eth/v1/validator/duties/ptc/5", everyone)
	if code != 200 {
		t.Fatalf("payload timeliness committees: status %d, %v", code, got)
	}
	listed := map[string]bool{}
	for _, d := range at(t, got, "data").([]any) {
		if at(t, d, "slot") == "42" {
			listed[at(t, d, "validator_index").(string)] = true
		}
	}
	for i := range head.State.Validators {
		index := types.ValidatorIndex(i) //nolint:gosec // It is an index.
		if seated := len(transition.PTCSeats(f.config, head.State, index)) > 0; listed[decimal(index)] != seated {
			t.Errorf("validator %d has a duty: %v, want %v", i, !seated, seated)
		}
	}

	for _, tt := range []struct{ method, path, body string }{
		{"GET", "proposer/4", ""}, {"GET", "proposer/7", ""}, {"GET", "proposer/x", ""},
		{"POST", "attester/3", "[]"}, {"POST", "attester/7", "[]"}, {"POST", "attester/5", `["x"]`}, {"POST", "ptc/7", "[]"},
	} {
		if code, _ := f.get(tt.method, "/eth/v1/validator/duties/"+tt.path, tt.body); code != 400 {
			t.Errorf("%s: status %d, want 400", tt.path, code)
		}
	}
}

func TestDutiesWhileSyncing(t *testing.T) {
	t.Parallel()
	a := &api{Options: Options{Behind: func() bool { return true }}}
	response := httptest.NewRecorder()
	respond(a.synced(a.attestationData)).ServeHTTP(response, httptest.NewRequest("GET", "/?slot=1", nil))
	if response.Code != http.StatusServiceUnavailable {
		t.Errorf("status %d, want 503", response.Code)
	}
}

func TestAttestationData(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	head := f.blocks[40]
	for _, tt := range []struct {
		slot, index string
		epoch       int
		target      types.Root
	}{
		{"42", "0", 5, f.blocks[39].Root},
		{"43", "1", 5, f.blocks[39].Root},
	} {
		code, got := f.get("GET", "/eth/v1/validator/attestation_data?committee_index=0&slot="+tt.slot, "")
		if code != 200 {
			t.Fatalf("slot %s: status %d, %v", tt.slot, code, got)
		}
		for path, want := range map[string]any{
			"slot": tt.slot, "index": tt.index, "beacon_block_root": hexRoot(head.Root), "target.root": hexRoot(tt.target),
			"target.epoch": fmt.Sprint(tt.epoch), "source.root": hexRoot(head.State.CurrentJustifiedCheckpoint.Root),
		} {
			if value := at(t, got, "data."+path); value != want {
				t.Errorf("slot %s: %s is %v, want %v", tt.slot, path, value, want)
			}
		}
	}
	for _, slot := range []string{"41", "45", "", "-1"} {
		if code, _ := f.get("GET", "/eth/v1/validator/attestation_data?slot="+slot, ""); code != 400 {
			t.Errorf("slot %q: status %d, want 400", slot, code)
		}
	}

	// In an epoch without a block yet, the head is the target, and what is justified may be newer.
	f.clock.Advance(time.Duration(5*f.config.SlotDurationMs) * time.Millisecond)
	code, got := f.get("GET", "/eth/v1/validator/attestation_data?slot=48", "")
	if code != 200 || at(t, got, "data.target.epoch") != "6" || at(t, got, "data.target.root") != hexRoot(head.Root) {
		t.Errorf("slot 48: status %d, %v", code, got)
	}
	s, err := f.node.StateAt(t.Context(), 48)
	if err != nil {
		t.Fatal(err)
	}
	if want := s.Izar.CurrentJustifiedCheckpoint; at(t, got, "data.source.epoch") != decimal(want.Epoch) {
		t.Errorf("source epoch %v, want %d", at(t, got, "data.source.epoch"), want.Epoch)
	}
}

func TestPayloadAttestationData(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	path := "/eth/v1/validator/payload_attestation_data?slot=43"
	if code, _ := f.get("GET", path, ""); code != 204 {
		t.Errorf("a slot without a block: status %d, want 204", code)
	}
	block := f.chain.Extend(f.blocks[40], 1)[0]
	if err := f.node.ImportBlock(t.Context(), &versioned.Block{Izar: block.Signed}); err != nil {
		t.Fatal(err)
	}
	if code, got := f.get("GET", path, ""); code != 200 || at(t, got, "data.payload_present") != false || at(t, got, "data.blob_data_available") != true {
		t.Errorf("without its payload: status %d, %v", code, got)
	}
	if err := f.node.ImportPayload(t.Context(), &versioned.Envelope{Izar: block.Envelope}); err != nil {
		t.Fatal(err)
	}
	if code, got := f.get("GET", path, ""); code != 200 || at(t, got, "data.payload_present") != true ||
		at(t, got, "data.beacon_block_root") != hexRoot(block.Root) || at(t, got, "data.slot") != "43" {
		t.Errorf("with its payload: status %d, %v", code, got)
	}
	if code, _ := f.get("GET", "/eth/v1/validator/payload_attestation_data?slot=42", ""); code != 400 {
		t.Errorf("another slot: status %d, want 400", code)
	}
}

// A payload that comes after its deadline is imported, but is not voted for.
func TestLatePayloadIsNotPresent(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	block := f.chain.Extend(f.blocks[40], 1)[0]
	if err := f.node.ImportBlock(t.Context(), &versioned.Block{Izar: block.Signed}); err != nil {
		t.Fatal(err)
	}
	f.clock.Advance(time.Duration(f.config.SlotDurationMs*f.config.PayloadDueBPS/10_000) * time.Millisecond)
	if err := f.node.ImportPayload(t.Context(), &versioned.Envelope{Izar: block.Envelope}); err != nil {
		t.Fatal(err)
	}
	if code, got := f.get("GET", "/eth/v1/validator/payload_attestation_data?slot=43", ""); code != 200 || at(t, got, "data.payload_present") != false {
		t.Errorf("status %d, %v", code, got)
	}
}

// post makes a request that takes the time of the fake clock.
func (f *fixture) post(path string) *httptest.ResponseRecorder {
	f.t.Helper()
	return f.postBody(path, "application/json", `{"min_bid":"0","builder_boost_factor":"100","builders":[]}`)
}

func (f *fixture) postBody(path, media, body string) *httptest.ResponseRecorder {
	f.t.Helper()
	request := httptest.NewRequest("POST", path, strings.NewReader(body))
	request.Header.Set("Content-Type", media)
	return f.serve(request)
}

// serve answers a request that takes the time of the fake clock.
func (f *fixture) serve(request *http.Request) *httptest.ResponseRecorder {
	f.t.Helper()
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		f.handler.ServeHTTP(response, request)
		done <- response
	}()
	for {
		select {
		case response := <-done:
			return response
		case <-time.After(time.Millisecond):
			f.clock.Advance(10 * time.Millisecond)
		}
	}
}

func TestProduceBlock(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	if code, got := f.get("POST", "/eth/v1/validator/prepare_beacon_proposer", `[{"validator_index":"x","fee_recipient":"0x"}]`); code != 400 {
		t.Errorf("a bad preference: status %d, %v", code, got)
	}
	var preferences []string
	recipient := "0x" + strings.Repeat("ab", 20)
	for i := range f.blocks[0].State.Validators {
		preferences = append(preferences, fmt.Sprintf(`{"validator_index":"%d","fee_recipient":%q}`, i, recipient))
	}
	if code, got := f.get("POST", "/eth/v1/validator/prepare_beacon_proposer", "["+strings.Join(preferences, ",")+"]"); code != 200 {
		t.Fatalf("preferences: status %d, %v", code, got)
	}

	reveal := "0x"
	for _, part := range f.chain.Reveal(43) {
		reveal += fmt.Sprintf("%x", part)
	}
	path := "/eth/v4/validator/blocks/43?include_payload=%v&graffiti=0x" + strings.Repeat("67", 32) + "&randao_reveal=" + reveal
	response := f.post(fmt.Sprintf(path, false))
	var got any
	if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil || response.Code != 200 {
		t.Fatalf("status %d, %.300s", response.Code, response.Body)
	}
	if at(t, got, "version") != "izar" || at(t, got, "data.slot") != "43" || at(t, got, "data.parent_root") != hexRoot(f.blocks[40].Root) ||
		at(t, got, "data.body.graffiti") != "0x"+strings.Repeat("67", 32) ||
		response.Header().Get("Eth-Execution-Payload-Included") != "false" {
		t.Errorf("block %.500s", response.Body)
	}

	response = f.post(fmt.Sprintf(path, true))
	if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil || response.Code != 200 {
		t.Fatalf("with its payload: status %d, %.300s", response.Code, response.Body)
	}
	envelope := at(t, got, "data.execution_payload_envelope")
	root := at(t, envelope, "beacon_block_root")
	if at(t, envelope, "payload.fee_recipient") != recipient || len(at(t, got, "data.blobs").([]any)) != 0 {
		t.Errorf("envelope %v", envelope)
	}
	code, kept := f.get("GET", fmt.Sprintf("/eth/v1/validator/execution_payload_envelopes/43/%s", root), "")
	if code != 200 || at(t, kept, "data.beacon_block_root") != root {
		t.Errorf("the envelope kept: status %d, %v", code, kept)
	}
	if code, _ := f.get("GET", "/eth/v1/validator/execution_payload_envelopes/43/"+hexRoot(types.Root{1}), ""); code != 404 {
		t.Errorf("an unknown envelope: status %d, want 404", code)
	}
	for _, bad := range []string{"43?include_payload=false&randao_reveal=0x12", "43?randao_reveal=" + reveal, "42?include_payload=false&randao_reveal=" + reveal} {
		if response := f.post("/eth/v4/validator/blocks/" + bad); response.Code != 400 {
			t.Errorf("%.40s: status %d, want 400: %.200s", bad, response.Code, response.Body)
		}
	}
}

func TestProduceBlockWithBid(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	reveal := "0x"
	for _, part := range f.chain.Reveal(43) {
		reveal += fmt.Sprintf("%x", part)
	}
	path := "/eth/v4/validator/blocks/43?include_payload=true&randao_reveal=" + reveal
	parent := f.blocks[len(f.blocks)-1]
	epoch := uint64(parent.State.Slot) / f.config.SlotsPerEpoch
	bid := izar.SignedExecutionPayloadBid{Message: izar.ExecutionPayloadBid{
		ParentBlockHash: parent.Envelope.Message.Payload.BlockHash, ParentBlockRoot: parent.Root, BlockHash: types.Hash32{0xb1},
		PrevRandao: parent.State.RandaoMixes[epoch], Slot: 43, Value: 7,
	}}
	if err := f.node.Do(t.Context(), func(*validate.Checker) { f.node.Receive("", &bid) }); err != nil {
		t.Fatal(err)
	}
	// A builder may send its bid again, but another one has to pass the checks.
	other := bid
	other.Message.Value++
	for body, want := range map[string]int{toJSON(t, &bid): 200, toJSON(t, &other): 400, "{}": 400} {
		if code, got := f.get("POST", "/eth/v1/beacon/execution_payload_bids", body); code != want {
			t.Errorf("bid %.80s: status %d, want %d: %v", body, code, want, got)
		}
	}
	const text, ssz = "application/json", "application/octet-stream"
	binary := func(least, boost byte) string {
		return string([]byte{least, 7: 0, 8: boost, 15: 0, 16: 20, 19: 0})
	}
	// An entry with a URL of one byte, then one with none.
	entry := "\x24\x00\x00\x00\x25\x00\x00\x00\x25\x00\x00\x00" + strings.Repeat("\x00", 24) + "u"
	noURL := "\x24\x00\x00\x00\x24\x00\x00\x00\x24\x00\x00\x00" + strings.Repeat("\x00", 24)
	for _, tt := range []struct {
		name, media, body string
		status            int
		value             string
	}{
		{"the best", text, `{"min_bid":"7","builder_boost_factor":"100","builders":[]}`, 200, "7000000000"},
		{"over the bid", text, `{"min_bid":"8","builder_boost_factor":"100","builders":[]}`, 200, "0"},
		{"no builder", text, `{"min_bid":"0","builder_boost_factor":"0","builders":[]}`, 200, "0"},
		{"SSZ", ssz, binary(7, 100), 200, "7000000000"},
		{"SSZ over the bid", ssz, binary(8, 100), 200, "0"},
		{"SSZ with a builder", ssz, binary(7, 100) + "\x04\x00\x00\x00" + entry, 200, "7000000000"},
		{"SSZ with two builders", ssz, binary(7, 100) + "\x08\x00\x00\x00\x2d\x00\x00\x00" + entry + entry, 200, "7000000000"},
		{"SSZ builder without a URL", ssz, binary(7, 100) + "\x04\x00\x00\x00" + noURL, 400, ""},
		{"SSZ offsets that go back", ssz, binary(7, 100) + "\x08\x00\x00\x00\x07\x00\x00\x00" + entry, 400, ""},
		{"SSZ with a short entry", ssz, binary(7, 100) + "\x04\x00\x00\x00" + entry[:20], 400, ""},
		{"SSZ with junk", ssz, binary(7, 100) + "junk", 400, ""},
		{"short SSZ", ssz, binary(7, 100)[:19], 400, ""},
		{"no body", text, "", 400, ""},
		{"no minimum", text, `{"builder_boost_factor":"0","builders":[]}`, 400, ""},
		{"no builders", text, `{"min_bid":"0","builder_boost_factor":"0"}`, 400, ""},
		{"a number", text, `{"min_bid":0,"builder_boost_factor":"0","builders":[]}`, 400, ""},
	} {
		response := f.postBody(path, tt.media, tt.body)
		if response.Code != tt.status {
			t.Errorf("%s: status %d, want %d: %.200s", tt.name, response.Code, tt.status, response.Body)
		}
		if tt.status != 200 {
			continue
		}
		own := strconv.FormatBool(tt.value == "0")
		if h := response.Header(); h.Get("Eth-Execution-Payload-Included") != own || h.Get("Eth-Execution-Payload-Value") != tt.value {
			t.Errorf("%s: headers %v, want value %s", tt.name, h, tt.value)
		}
	}
}

// Block contents have an SSZ form too.
func TestBlockContentsSSZ(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	block := f.blocks[0]
	contents := &izar.BlockContents{
		Block: &block.Signed.Message, ExecutionPayloadEnvelope: &block.Envelope.Message,
		KZGProofs: make([]types.KZGProof, 128), Blobs: [][]byte{make([]byte, 131072)},
	}
	encoded, err := f.config.SSZ().MarshalSSZ(contents)
	if err != nil {
		t.Fatal(err)
	}
	var decoded izar.BlockContents
	if err := f.config.SSZ().UnmarshalSSZ(&decoded, encoded); err != nil || len(decoded.Blobs) != 1 || len(decoded.KZGProofs) != 128 || decoded.Block.Slot != 1 {
		t.Errorf("%d blobs, %d proofs, %v", len(decoded.Blobs), len(decoded.KZGProofs), err)
	}
}

// A validator that votes in an epoch is live in it.
func TestLiveness(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	vote := f.chain.SingleVotes(f.blocks[40], 42)[0]
	if code, got := f.get("POST", "/eth/v2/beacon/pool/attestations", "["+toJSON(t, vote)+"]"); code != 200 {
		t.Fatalf("vote: status %d, %v", code, got)
	}
	// The node started in epoch 5, so it may have missed messages of those that it did not see.
	other := types.ValidatorIndex(0)
	for ; other < 64; other++ {
		if code, _ := f.get("POST", "/eth/v1/validator/liveness/5", fmt.Sprintf(`["%d"]`, other)); code == 503 {
			break
		} else if code != 200 {
			t.Fatalf("validator %d: status %d", other, code)
		}
	}
	if other == 64 {
		t.Fatal("all validators are live")
	}
	both := fmt.Sprintf(`["%d","%d"]`, other, vote.AttesterIndex)
	if code, got := f.get("POST", "/eth/v1/validator/liveness/5", both); code != 503 {
		t.Errorf("one that was seen and one that was not: status %d, %v", code, got)
	}
	// The node is up for all of epoch 6.
	f.clock.Advance(5 * time.Duration(f.config.SlotDurationMs) * time.Millisecond)
	vote.Data.Slot, vote.Data.Target.Epoch = 48, 6
	if err := f.node.Do(t.Context(), func(*validate.Checker) { f.node.Receive("", vote) }); err != nil {
		t.Fatal(err)
	}
	code, got := f.get("POST", "/eth/v1/validator/liveness/6", both)
	if code != 200 {
		t.Fatalf("status %d, %v", code, got)
	}
	entries := at(t, got, "data").([]any)
	if len(entries) != 2 {
		t.Fatalf("%v, want two validators", entries)
	}
	for _, entry := range entries {
		if live := at(t, entry, "index") == decimal(vote.AttesterIndex); at(t, entry, "is_live") != live {
			t.Errorf("%v, want live %t", entry, live)
		}
	}
	for _, epoch := range []string{"4", "7", "x"} {
		if code, _ := f.get("POST", "/eth/v1/validator/liveness/"+epoch, `["1"]`); code != 400 {
			t.Errorf("epoch %s: status %d, want 400", epoch, code)
		}
	}
	// A validator client may start a validator that it is told is not live.
	f.behind = true
	if code, _ := f.get("POST", "/eth/v1/validator/liveness/6", `["1"]`); code != 503 {
		t.Errorf("while syncing: status %d, want 503", code)
	}
}
