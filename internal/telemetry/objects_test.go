package telemetry

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/geanlabs/gean/internal/p2p/validate"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/testing/testchain"
	"github.com/geanlabs/gean/testing/testcollector"
)

func newTestRecorder(t *testing.T, c *testcollector.Collector, events Events) *Recorder {
	t.Helper()
	t.Setenv("OTEL_EXPORTER_OTLP_LOGS_ENDPOINT", c.GRPC(t))
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "eth.node.id=node-1")
	r, err := New(Options{Events: events, Config: testchain.Config(t), Version: "gean", Registry: prometheus.NewRegistry()})
	if err != nil {
		t.Fatal(err)
	}
	r.tick = 10 * time.Millisecond
	go r.Run()
	return r
}

func TestAttempts(t *testing.T) {
	c := &testcollector.Collector{}
	r := newTestRecorder(t, c, Events{Objects: true})
	block := &izar.SignedBeaconBlock{}
	block.Message.Slot = 5
	if r.Received(new(izar.SingleAttestation), "votes", "1") != nil {
		t.Error("measures votes")
	}
	missing := &validate.Missing{}
	for _, tt := range []struct {
		name            string
		do              func(*Attempt)
		outcome, reason string
	}{
		{"accepted", func(a *Attempt) { a.Decoded(block, nil); a.Judged(false, nil) }, "accepted", "none"},
		{"rejected", func(a *Attempt) { a.Decoded(block, nil); a.Judged(true, errors.New("bad")) }, "rejected", "invalid"},
		{"seen", func(a *Attempt) { a.Decoded(block, nil); a.Judged(false, validate.ErrSeen) }, "ignored", "duplicate"},
		{"without its parent", func(a *Attempt) { a.Decoded(block, nil); a.Judged(false, missing) }, "deferred", "unknown_parent"},
		{"of the future", func(a *Attempt) { a.Decoded(block, nil); a.Judged(false, errors.New("early")) }, "ignored", "other"},
		{"not decoded", func(a *Attempt) { a.Decoded(nil, errors.New("bad")); a.Judged(true, errors.New("bad")) }, "decode_error", "decode_error"},
		{"too slow", func(a *Attempt) {
			a.Decoded(block, nil)
			r.expire(time.Now())
			r.expire(time.Now().Add(openSlots * r.slot))
			a.Judged(false, nil)
		}, "pending", "none"},
	} {
		before := len(c.Records(eventProcessed))
		// The second delivery of a message is an attempt, but no receipt.
		tt.do(r.Received(new(izar.SignedBeaconBlock), "blocks", tt.name))
		r.Received(new(izar.SignedBeaconBlock), "blocks", tt.name).Judged(false, validate.ErrSeen)
		var records []testcollector.Record
		for end := time.Now().Add(10 * time.Second); len(records) < before+2 && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
			records = c.Records(eventProcessed)
		}
		if len(records) != before+2 {
			t.Fatalf("%s: %d records, want 2", tt.name, len(records)-before)
		}
		first, second := records[before], records[before+1]
		if first.At("data.outcome") != tt.outcome || first.At("data.reason") != tt.reason || first.At("data.receipt.id") != second.At("data.receipt.id") {
			t.Errorf("%s: %v and then %v", tt.name, first, second)
		}
		if wantError := tt.outcome == "rejected" || tt.outcome == "decode_error"; (first["error.type"] != nil) != wantError {
			t.Errorf("%s: error.type %v", tt.name, first["error.type"])
		}
	}
	r.Close()
	c.Save(t)
	if got := len(c.Records(eventReceived)); got != 7 {
		t.Errorf("%d receipts, want 7", got)
	}
}

func TestPublications(t *testing.T) {
	c := &testcollector.Collector{}
	r := newTestRecorder(t, c, Events{Objects: true})
	block := &izar.SignedBeaconBlock{}
	block.Message.Slot, block.Message.ProposerIndex = 5, 6
	root, err := r.options.Config.SSZ().HashTreeRoot(&block.Message)
	if err != nil {
		t.Fatal(err)
	}
	r.Built(root, 5, 6)
	sent := r.Publishing(block)
	sent.Sending("blocks", []byte("not snappy"))
	sent.Sent(nil)
	envelope := &izar.SignedExecutionPayloadEnvelope{Message: izar.ExecutionPayloadEnvelope{BeaconBlockRoot: root}}
	r.Publishing(envelope).Refused(true, errors.New("bad"))
	other := &izar.SignedExecutionPayloadEnvelope{Message: izar.ExecutionPayloadEnvelope{BeaconBlockRoot: types.Root{1}}}
	r.Publishing(other).Refused(false, validate.ErrSeen)
	r.Publishing(&izar.SignedBeaconBlock{}) // Never ends.
	r.Close()
	c.Save(t)

	want := map[string]string{"accepted": "originator", "failed": "originator", "duplicate_suppressed": "api_submission", "pending": "api_submission"}
	records := c.Records(eventPublication)
	if len(records) != len(want) {
		t.Fatalf("%d publications, want %d", len(records), len(want))
	}
	for _, record := range records {
		outcome, _ := record.At("data.result.outcome").(string)
		if role := record.At("data.role"); role != want[outcome] {
			t.Errorf("%s with role %v, want %q", outcome, role, want[outcome])
		}
		if role := record.At("data.role"); role == "originator" && record.At("data.origin.reference") != "proposer_duty/5/6" {
			t.Errorf("origin %v", record.At("data.origin"))
		}
	}
}

func TestWindow(t *testing.T) {
	evicted, start := 0, time.Now()
	w := newWindow[int, string](2, time.Minute, func() { evicted++ })
	w.put(1, "a", start)
	w.put(1, "b", start.Add(time.Second))
	w.put(2, "c", start.Add(2*time.Second))
	if got, ok := w.get(1, start); !ok || got != "b" {
		t.Errorf("got %q, %t, want b", got, ok)
	}
	w.put(3, "d", start.Add(3*time.Second))
	if _, ok := w.get(1, start.Add(3*time.Second)); ok || evicted != 1 {
		t.Errorf("the oldest entry is there: %t, with %d evicted", ok, evicted)
	}
	if _, ok := w.get(2, start.Add(62*time.Second)); ok || evicted != 1 {
		t.Errorf("an old entry is there: %t, with %d evicted", ok, evicted)
	}
}

// What comes of an object names an attempt only if there are records of that.
func TestTooManyAttempts(t *testing.T) {
	r := newTestRecorder(t, &testcollector.Collector{}, Events{Objects: true})
	r.mu.Lock()
	for range maxOpen {
		r.open[&Attempt{start: time.Now()}] = true
	}
	r.mu.Unlock()
	block := &izar.SignedBeaconBlock{}
	if r.Again(block) != nil {
		t.Error("measures an attempt too many")
	}
	_, _, key := object(block, notExposed)
	if got := r.owner(key, time.Now()); !reflect.DeepEqual(got, unknownDelivery) {
		t.Errorf("the block is of %+v", got)
	}
	r.mu.Lock()
	clear(r.open)
	r.mu.Unlock()
	r.Close()
}
