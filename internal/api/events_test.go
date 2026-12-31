package api

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/geanlabs/gean/internal/chain"
	"github.com/geanlabs/gean/internal/types"
)

func TestEvents(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	server := httptest.NewServer(f.handler)
	defer server.Close()
	response, err := http.Get(server.URL + "/eth/v1/events?topics=head,block,unknown&topics=chain_reorg&topics=execution_payload_available" +
		"&topics=block_gossip,execution_payload_gossip,single_attestation,head_v2")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close() //nolint:errcheck // It was only read.
	if got := response.Header.Get("Content-Type"); response.StatusCode != 200 || got != "text/event-stream" {
		t.Fatalf("status %d of type %q", response.StatusCode, got)
	}
	lines := bufio.NewScanner(response.Body)
	next := func(topic string) map[string]any {
		t.Helper()
		var text [3]string
		for i := range text {
			if !lines.Scan() {
				t.Fatalf("the stream ended: %v", lines.Err())
			}
			text[i] = lines.Text()
		}
		data, ok := strings.CutPrefix(text[1], "data: ")
		var got map[string]any
		if err := json.Unmarshal([]byte(data), &got); text[0] != "event: "+topic || !ok || err != nil || text[2] != "" {
			t.Fatalf("%q, %v, want a %s event", text, err, topic)
		}
		return got
	}
	want := func(event map[string]any, name string, value any) {
		t.Helper()
		if event[name] != value {
			t.Errorf("%s is %v, want %v", name, event[name], value)
		}
	}

	// The node makes the block, so that its envelope may come without the blobs.
	block, envelope := f.produced()
	root := envelope.Message.BeaconBlockRoot
	if code, got := f.get("POST", "/eth/v2/beacon/blocks", toJSON(t, block)); code != 200 {
		t.Fatalf("block: status %d, %v", code, got)
	}
	want(next("block_gossip"), "block", hexString(root[:]))
	event := next("block")
	want(event, "slot", "43")
	want(event, "block", hexString(root[:]))
	event = next("head")
	want(event, "block", hexString(root[:]))
	want(event, "state", hexString(block.Message.StateRoot[:]))
	want(event, "epoch_transition", false)
	// Slot 43 is in epoch 5 of 8 slots, and the epochs before start at slots 32 and 40.
	for name, slot := range map[string]uint64{"previous_duty_dependent_root": 31, "current_duty_dependent_root": 39} {
		root, ok, err := f.node.CanonicalRoot(types.Slot(slot))
		if err != nil || !ok {
			t.Fatalf("no block of slot %d: %v", slot, err)
		}
		want(event, name, hexString(root[:]))
	}
	event = next("head_v2")
	want(event, "version", "izar")
	want(event["data"].(map[string]any), "payload_status", "empty")
	if code, got := f.get("POST", "/eth/v1/beacon/execution_payload_envelopes", toJSON(t, envelope)); code != 200 {
		t.Fatalf("envelope: status %d, %v", code, got)
	}
	event = next("execution_payload_gossip")
	want(event, "slot", "43")
	want(event, "block_hash", hexString(envelope.Message.Payload.BlockHash[:]))
	want(next("execution_payload_available"), "block_root", hexString(root[:]))
	// The head is the same block, now with its payload.
	event = next("head_v2")
	want(event["data"].(map[string]any), "payload_status", "full")
	want(event["data"].(map[string]any), "block", hexString(root[:]))
	vote := f.chain.SingleVotes(f.blocks[40], 42)[0]
	if code, got := f.get("POST", "/eth/v2/beacon/pool/attestations", "["+toJSON(t, vote)+"]"); code != 200 {
		t.Fatalf("vote: status %d, %v", code, got)
	}
	want(next("single_attestation"), "attester_index", decimal(vote.AttesterIndex))

	if code, _ := f.get("GET", "/eth/v1/events", ""); code != 400 {
		t.Errorf("without topics: status %d, want 400", code)
	}
}

func TestConfirmedEvent(t *testing.T) {
	t.Parallel()
	got, err := new(api).eventMessages(chain.ConfirmedEvent{Slot: 7, Root: types.Root{1}, CurrentSlot: 8})
	want := map[string]any{"fast_confirmation": map[string]any{
		"block": "0x01" + strings.Repeat("00", 31), "slot": "7", "current_slot": "8",
	}}
	if err != nil || fmt.Sprint(got) != fmt.Sprint(want) || !slices.Contains(eventTopics, "fast_confirmation") {
		t.Errorf("%v, %v, want %v", got, err, want)
	}
}
