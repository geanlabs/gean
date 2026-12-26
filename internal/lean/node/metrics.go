package node

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"

	"github.com/geanlabs/gean/internal/core/version"
	"github.com/geanlabs/gean/internal/lean/types"
)

// newRegistry returns the metrics of the node, by the names that lean clients share.
//
// https://github.com/leanEthereum/leanMetrics/blob/main/metrics.md
func (n *node) newRegistry() *prometheus.Registry {
	registry := prometheus.NewRegistry()
	registry.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	info := prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "lean_node_info", Help: "What runs the node.", ConstLabels: prometheus.Labels{"name": "gean", "version": version.String()},
	})
	info.Set(1)
	started := prometheus.NewGauge(prometheus.GaugeOpts{Name: "lean_node_start_time_seconds", Help: "When the node was started, in Unix time."})
	started.Set(float64(time.Now().Unix()))
	registry.MustRegister(info, started)
	for _, gauge := range []struct {
		name, help string
		value      func() float64
	}{
		{"lean_current_slot", "The slot it is.", func() float64 { return float64(n.chain.Status().Intervals / types.IntervalsPerSlot) }},
		{"lean_head_slot", "The slot of the head block.", func() float64 { return float64(n.chain.Status().Head.Slot) }},
		{"lean_safe_target_slot", "The slot of the safe block.", func() float64 { return float64(n.chain.Status().Safe.Slot) }},
		{"lean_latest_justified_slot", "The slot of the justified block.", func() float64 { return float64(n.chain.Status().Justified.Slot) }},
		{"lean_latest_finalized_slot", "The slot of the finalized block.", func() float64 { return float64(n.chain.Status().Finalized.Slot) }},
		{"lean_validators_count", "How many validators the node has.", func() float64 { return float64(len(n.network.validators)) }},
		{"lean_connected_peers", "How many peers are connected.", func() float64 { return float64(n.host.ConnectedPeers()) }},
		{"lean_is_aggregator", "Whether the node makes proofs of votes.", func() float64 { return one(n.duties.Aggregator()) }},
		{"gean_syncing", "Whether validators do nothing for now as the node is behind.", func() float64 { return one(n.duties.Syncing()) }},
	} {
		registry.MustRegister(prometheus.NewGaugeFunc(prometheus.GaugeOpts{Name: gauge.name, Help: gauge.help}, gauge.value))
	}
	return registry
}

func one(is bool) float64 {
	if is {
		return 1
	}
	return 0
}
