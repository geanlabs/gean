package chain

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/geanlabs/gean/internal/telemetry"
	"github.com/geanlabs/gean/internal/types/versioned"
	"github.com/geanlabs/gean/testing/testchain"
	"github.com/geanlabs/gean/testing/testcollector"
)

// Blocks and payloads that fail the consensus checks are measured as what they are.
func TestRefusedObjectsAreMeasured(t *testing.T) {
	c := &testcollector.Collector{}
	t.Setenv("OTEL_EXPORTER_OTLP_LOGS_ENDPOINT", c.GRPC(t))
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "eth.node.id=node-1")
	blocks := testchain.New(t)
	recorder, err := telemetry.New(telemetry.Options{
		Events: telemetry.Events{Objects: true}, Config: blocks.Config, Version: "gean", Registry: prometheus.NewRegistry(),
	})
	if err != nil {
		t.Fatal(err)
	}
	go recorder.Run()
	b := blocks.Extend(blocks.Genesis, 1)[0]
	n := newNodeWith(t, blocks, 1, testchain.NewEngine(blocks.Config), testchain.AnySignature, func(o *Options) { o.Telemetry = recorder })
	if err := n.gossip(b.Signed); err != nil {
		t.Fatal(err)
	}
	n.waitForHead(b)
	bad := *b.Envelope
	bad.Message.BuilderIndex++
	refused := make(chan error, 1)
	n.post(func() { n.importPayload(&versioned.Envelope{Izar: &bad}, func(err error) { refused <- err }) })
	if err := <-refused; err == nil {
		t.Error("imported a payload of another builder")
	}
	wrong := *b.Signed
	wrong.Message.StateRoot[0] ^= 1
	if err := n.ImportBlock(t.Context(), &versioned.Block{Izar: &wrong}); err == nil {
		t.Error("imported a block with another state root")
	}
	recorder.Close()
	var outcomes, blockOutcomes []any
	for _, stage := range c.Records("eth.cl.object_stage") {
		if stage.At("data.object.kind") == "execution_payload_envelope" {
			outcomes = append(outcomes, stage.At("data.stage"), stage.At("data.outcome"))
		}
		if stage.At("data.object.kind") == "beacon_block" && stage.At("data.stage") == "import" {
			blockOutcomes = append(blockOutcomes, stage.At("data.outcome"))
		}
	}
	if len(outcomes) != 2 || outcomes[0] != "import" || outcomes[1] != "error" {
		t.Errorf("stages %v, want a failed import", outcomes)
	}
	if len(blockOutcomes) != 2 || blockOutcomes[1] != "error" {
		t.Errorf("imports of blocks %v, want one that failed after the good one", blockOutcomes)
	}
}
