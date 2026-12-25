package sim

import (
	"bytes"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/geanlabs/gean/internal/core/clock"
	"github.com/geanlabs/gean/internal/telemetry"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/specjson"
	"github.com/geanlabs/gean/testing/testchain"
	"github.com/geanlabs/gean/testing/testcollector"
)

// Two nodes tell a collector of the same blocks and payloads: one that is given them, and one that hears of them.
func TestTelemetry(t *testing.T) {
	c := &testcollector.Collector{}
	t.Setenv("OTEL_EXPORTER_OTLP_LOGS_ENDPOINT", c.GRPC(t))
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "eth.node.id=sim")
	chain := testchain.New(t)
	blocks := chain.Extend(chain.Genesis, 3)
	now := clock.NewFake(clock.FromUnixMilli(chain.Genesis.State.GenesisTime*1000 + 4*chain.Config.SlotDurationMs))
	n := newNetwork(t, chain, now)
	a, b := n.config("a"), n.config("b")
	b.Bootnodes = []string{n.address(a)}
	a.Telemetry = telemetry.Events{Objects: true, Attestations: true, AttestationSlots: []uint64{3}}
	b.Telemetry = a.Telemetry
	stopA := start(t, a)
	waitForMetric(t, a.MetricsAddress, "beacon_head_slot 0")
	stopB := start(t, b)
	waitForMetric(t, a.MetricsAddress, "libp2p_peers 1")
	topics := []string{"beacon_block", "execution_payload"}
	for subnet := range chain.Config.AttestationSubnetCountIzar {
		topics = append(topics, fmt.Sprintf("beacon_attestation_%d", subnet))
	}
	for _, topic := range topics {
		waitForMetric(t, a.MetricsAddress, fmt.Sprintf("gean_gossip_mesh_peers{topic=%q} 1", topic))
	}

	post := func(path string, headers map[string]string, container any) {
		t.Helper()
		encoded, err := chain.Config.SSZ().MarshalSSZ(container)
		check(t, err)
		request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+a.APIAddress+path, bytes.NewReader(encoded))
		check(t, err)
		request.Header.Set("Content-Type", "application/octet-stream")
		request.Header.Set("Eth-Consensus-Version", "izar")
		for name, value := range headers {
			request.Header.Set(name, value)
		}
		response, err := http.DefaultClient.Do(request)
		check(t, err)
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			t.Fatalf("%s: status %d", path, response.StatusCode)
		}
	}
	// The next message waits for the last one, as the other node would also ask for what a message lacks.
	imported := func(kind string, slot int) {
		t.Helper()
		nodes := map[any]bool{}
		for end := time.Now().Add(30 * time.Second); len(nodes) < 2; time.Sleep(20 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("%d nodes imported the %s of slot %d", len(nodes), kind, slot)
			}
			for _, record := range c.Records("eth.cl.object_stage") {
				if record.At("data.object.kind") == kind && record.At("data.object.slot") == int64(slot) && record.At("data.stage") == "import" {
					nodes[record["process_id"]] = true
				}
			}
		}
	}
	for i, block := range blocks {
		post("/eth/v2/beacon/blocks", nil, block.Signed)
		imported("beacon_block", i+1)
		post("/eth/v1/beacon/execution_payload_envelopes", map[string]string{"Eth-Blob-Data-Included": "true"}, &izar.SignedExecutionPayloadEnvelopeContents{
			SignedExecutionPayloadEnvelope: block.Envelope,
		})
		imported("execution_payload_envelope", i+1)
	}
	waitForMetric(t, b.MetricsAddress, "beacon_head_slot 3")
	votes := chain.SingleVotes(blocks[2], 3)
	encoded, err := specjson.Marshal(votes)
	check(t, err)
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+a.APIAddress+"/eth/v2/beacon/pool/attestations", bytes.NewReader(encoded))
	check(t, err)
	request.Header.Set("Eth-Consensus-Version", "izar")
	response, err := http.DefaultClient.Do(request)
	check(t, err)
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("votes: status %d", response.StatusCode)
	}
	for end := time.Now().Add(10 * time.Second); len(c.Records("eth.cl.object_received")) < 6+len(votes) && time.Now().Before(end); {
		time.Sleep(20 * time.Millisecond)
	}
	stopB()
	stopA()

	c.Save(t)
	contexts := c.Records("eth.cl.context")
	if len(contexts) != 4 || contexts[0]["process_id"] == contexts[3]["process_id"] {
		t.Fatalf("contexts %v", contexts)
	}
	var sender any
	for _, record := range c.Records("eth.cl.object_publication") {
		if record.At("data.role") == "api_submission" {
			sender = record["process_id"]
		}
	}
	// The records of a process about the object of a kind and slot.
	of := func(event, kind string, slot int, ours bool) (found []testcollector.Record) {
		for _, record := range c.Records(event) {
			if (record["process_id"] == sender) == ours && record.At("data.object.kind") == kind && record.At("data.object.slot") == int64(slot) {
				found = append(found, record)
			}
		}
		return found
	}
	sentVotes, gotVotes := of("eth.cl.object_publication", "single_attestation", 3, true), of("eth.cl.object_received", "single_attestation", 3, false)
	if len(sentVotes) != len(votes) || len(gotVotes) != len(votes) {
		t.Errorf("%d votes were sent and %d came, want %d", len(sentVotes), len(gotVotes), len(votes))
	}
	// Each node is in the subnets of the digest of today, which is that of the next epoch too.
	if changes := c.Records("eth.cl.attestation_subscription"); len(changes) != 2*int(chain.Config.AttestationSubnetCountIzar) { //nolint:gosec // It is small.
		t.Errorf("%d records of subscriptions", len(changes))
	}
	receipts := map[any]testcollector.Record{}
	for _, record := range c.Records("eth.cl.object_received") {
		receipts[record.At("data.receipt.id")] = record
	}
	for i, block := range blocks {
		root := fmt.Sprintf("0x%x", block.Root)
		for kind, stages := range map[string]string{"beacon_block": "import", "execution_payload_envelope": "data_availability execution import"} {
			slot := i + 1
			sent, checked := of("eth.cl.object_publication", kind, slot, true), of("eth.cl.object_processed", kind, slot, false)
			if len(sent) != 1 || len(checked) != 1 {
				t.Fatalf("%s of slot %d: %d publications and %d attempts", kind, slot, len(sent), len(checked))
			}
			if sent[0].At("data.result.outcome") != "accepted" || sent[0].At("data.object.beacon_block_root") != root ||
				sent[0].At("data.role") != "api_submission" {
				t.Errorf("publication %v", sent[0])
			}
			receipt := receipts[checked[0].At("data.receipt.id")]
			id := sent[0].At("data.message.gossip_id")
			if checked[0].At("data.outcome") != "accepted" || checked[0].At("data.message.gossip_id") != id ||
				receipt.At("data.message.gossip_id") != id || receipt.At("data.message.topic") != sent[0].At("data.message.topic") {
				t.Errorf("message %v: receipt %v and attempt %v", id, receipt, checked[0])
			}
			for _, ours := range []bool{true, false} {
				var reached []string
				for _, stage := range of("eth.cl.object_stage", kind, slot, ours) {
					reached = append(reached, stage.At("data.stage").(string))
					if outcome := stage.At("data.outcome"); outcome != "success" && outcome != "valid" || stage.At("data.object.beacon_block_root") != root {
						t.Errorf("stage %v", stage)
					}
					if !ours && stage.At("data.related_attempt.id") != checked[0].At("data.attempt.id") {
						t.Errorf("stage %v is not of attempt %v", stage, checked[0])
					}
				}
				for want := range strings.SplitSeq(stages, " ") {
					if strings.Count(strings.Join(reached, " "), want) != 1 {
						t.Errorf("%s of slot %d, sender %t: stages %v, want %s", kind, slot, ours, reached, stages)
					}
				}
			}
		}
	}
}
