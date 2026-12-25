package api

import (
	"bufio"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/testing/testchain"
)

func TestEvents(t *testing.T) {
	f := newFixture(t)
	server := httptest.NewServer(f.handler)
	defer server.Close()
	response, err := http.Get(server.URL + "/eth/v1/events?topics=head,block,unknown&topics=chain_reorg&topics=execution_payload_available")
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

	head := f.blocks[len(f.blocks)-1]
	block := f.chain.Build(head, 43, testchain.Options{})
	if err := f.node.ImportBlock(t.Context(), block.Signed); err != nil {
		t.Fatal(err)
	}
	event := next("block")
	want(event, "slot", "43")
	want(event, "block", hexString(block.Root[:]))
	event = next("head")
	want(event, "block", hexString(block.Root[:]))
	want(event, "state", hexString(block.Signed.Message.StateRoot[:]))
	want(event, "epoch_transition", false)
	// Slot 43 is in epoch 5 of 8 slots, and the epochs before start at slots 32 and 40.
	for name, slot := range map[string]uint64{"previous_duty_dependent_root": 31, "current_duty_dependent_root": 39} {
		root, ok, err := f.node.CanonicalRoot(types.Slot(slot))
		if err != nil || !ok {
			t.Fatalf("no block of slot %d: %v", slot, err)
		}
		want(event, name, hexString(root[:]))
	}
	if err := f.node.ImportPayload(t.Context(), block.Envelope); err != nil {
		t.Fatal(err)
	}
	want(next("execution_payload_available"), "block_root", hexString(block.Root[:]))

	if code, _ := f.get("GET", "/eth/v1/events", ""); code != 400 {
		t.Errorf("without topics: status %d, want 400", code)
	}
}
