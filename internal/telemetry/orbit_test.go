package telemetry

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/geanlabs/gean/internal/importer"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
	"github.com/geanlabs/gean/testing/testchain"
	"github.com/geanlabs/gean/testing/testcollector"
)

var errTest = errors.New("bad")

func TestProposals(t *testing.T) {
	c := &testcollector.Collector{}
	r := newTestRecorder(t, c, Events{Orbit: true})
	at := time.Now()
	packed := transition.Packed{
		Eligible: transition.SignatureCounts{Core: 5, Orbit: 3}, Selected: transition.SignatureCounts{Core: 4, Orbit: 2}, Slashings: 2, Limit: 6,
	}
	r.Proposed(&Proposal{Slot: 1, Selected: at, Started: at, Finished: at, Packed: packed}, types.Root{1}, nil)
	packed.Cut = true
	r.Proposed(&Proposal{Slot: 2, Selected: at, Started: at, Finished: at, Packed: packed}, types.Root{}, errTest)
	r.Proposed(&Proposal{Slot: 3, Selected: at, Started: at, Finished: at, PackErr: errTest}, types.Root{}, errTest)
	r.Proposed(&Proposal{Slot: 4, Selected: at}, types.Root{}, context.Canceled)
	r.Close()
	c.Save(t)
	records := c.Records(eventProposal)
	for i, want := range []struct {
		outcome, packing string
		core             any
	}{
		{"built", "completed", int64(4)}, {"failed", "completed", int64(4)}, {"failed", "failed", nil}, {"cancelled", "not_reached", nil},
	} {
		core := records[i].At("data.packing.selected.core")
		if _, none := core.(map[string]any); none {
			core = nil
		}
		if records[i].At("data.outcome") != want.outcome || records[i].At("data.packing.outcome") != want.packing || core != want.core {
			t.Errorf("record %v, want %+v", records[i], want)
		}
	}
	if all, cut := records[0].At("data.packing.eligible.scope"), records[1].At("data.packing.eligible.scope"); all != "snapshot" || cut != "examined" {
		t.Errorf("eligible votes are of %v and %v, want snapshot and examined", all, cut)
	}
	if len(c.Records(eventOrbitContext)) != 1 {
		t.Errorf("%d contexts, want one for the fork", len(c.Records(eventOrbitContext)))
	}
}

func TestVerifications(t *testing.T) {
	c := &testcollector.Collector{}
	r := newTestRecorder(t, c, Events{Orbit: true})
	at := time.Now()
	empty, full := &izar.SignedBeaconBlock{}, &izar.SignedBeaconBlock{}
	full.Message.Body.Attestations = []izar.Attestation{{Signature: make([]izar.XMSSSignature, 3)}, {Signature: make([]izar.XMSSSignature, 2)}}
	r.Verified(&versioned.Block{Izar: full}, types.Root{1}, importer.Verification{Started: at, Finished: at, Fresh: 3, Known: 2})
	r.Verified(&versioned.Block{Izar: full}, types.Root{1}, importer.Verification{Started: at, Finished: at, Fresh: 2, Err: errTest})
	r.Verified(&versioned.Block{Izar: full}, types.Root{}, importer.Verification{})
	r.Verified(&versioned.Block{Izar: empty}, types.Root{2}, importer.Verification{Started: at, Finished: at})
	r.Close()
	c.Save(t)
	records := c.Records(eventVerification)
	for i, want := range []struct {
		outcome string
		input   int64
		timed   bool
	}{{"valid", 5, true}, {"invalid", 5, true}, {"not_reached", 5, false}, {"valid", 0, false}} {
		if records[i].At("data.outcome") != want.outcome || records[i].At("data.input_signatures") != want.input ||
			(records[i].At("data.started.unix_ns") != nil) != want.timed {
			t.Errorf("record %v, want %+v", records[i], want)
		}
	}
}

func TestDuties(t *testing.T) {
	c := &testcollector.Collector{}
	t.Setenv("OTEL_EXPORTER_OTLP_LOGS_ENDPOINT", c.GRPC(t))
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "eth.node.id=node-1")
	options := Options{Validator: true, Events: Events{Orbit: true}, Config: testchain.Config(t), GenesisTime: 1000, Version: "gean", Registry: prometheus.NewRegistry()}
	r, err := New(options)
	if err != nil {
		t.Fatal(err)
	}
	go r.Run()
	type proposers = map[types.Slot]types.ValidatorIndex
	r.Scheduled(0, 0, proposers{0: 9, 1: 1, 2: 2, 3: 3, 4: 4, 5: 5, 6: 6, 7: 7})
	r.Scheduled(0, 0, proposers{0: 9, 1: 1, 2: 2, 3: 3, 4: 4, 5: 5, 6: 60})
	r.ProposalEnded(1, types.Root{1}, Publishing, nil)
	r.ProposalEnded(2, types.Root{}, Construction, context.DeadlineExceeded)
	r.ProposalEnded(3, types.Root{}, Signing, errTest)
	r.ProposalEnded(4, types.Root{4}, Unconfirmed, context.DeadlineExceeded)
	r.ProposalEnded(5, types.Root{5}, Publishing, errTest)
	r.ProposalEnded(7, types.Root{}, Construction, errTest) // It is not a duty any more.
	r.Scheduled(8, 1, nil)
	r.Scheduled(8, 1, proposers{9: 1})
	r.Close()
	c.Save(t)

	got := map[[2]any][2]any{}
	for _, record := range c.Records(eventDuty) {
		got[[2]any{record.At("data.slot"), record.At("data.proposer_index")}] = [2]any{record.At("data.outcome"), record.At("data.reason")}
	}
	want := map[[2]any][2]any{
		{int64(1), int64(1)}: {"published", "none"}, {int64(2), int64(2)}: {"missed_deadline", "deadline"},
		{int64(3), int64(3)}: {"failed", "signing"}, {int64(4), int64(4)}: {"unknown", "none"},
		{int64(5), int64(5)}: {"failed", "publication"}, {int64(6), int64(6)}: {"cancelled", "reorg"},
		{int64(6), int64(60)}: {"cancelled", "shutdown"}, {int64(7), int64(7)}: {"cancelled", "reorg"}, {int64(9), int64(1)}: {"cancelled", "shutdown"},
	}
	for key, value := range want {
		if got[key] != value {
			t.Errorf("slot %v of validator %v: %v, want %v", key[0], key[1], got[key], value)
		}
	}
	if len(got) != len(want) || len(c.Records(eventScheduled)) != len(want) {
		t.Errorf("%d duties ended and %d were scheduled, want %d", len(got), len(c.Records(eventScheduled)), len(want))
	}
	options.Events, options.Registry = Events{Objects: true}, prometheus.NewRegistry()
	if _, err := New(options); err == nil {
		t.Error("a validator client measures objects")
	}
}
