package node

import (
	"strings"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
)

// newRegistry returns the metrics of the node, by the names that clients share.
//
// https://github.com/ethereum/beacon-metrics/blob/master/metrics.md
func (n *node) newRegistry() *prometheus.Registry {
	registry := prometheus.NewRegistry()
	registry.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	for _, gauge := range []struct {
		name, help string
		value      func() float64
	}{
		{"beacon_slot", "The slot it is.", func() float64 { return float64(n.chain.CurrentSlot()) }},
		{"beacon_head_slot", "The slot of the head block.", func() float64 { return float64(n.chain.Status().HeadSlot) }},
		{"beacon_finalized_epoch", "The epoch of the finalized checkpoint.", func() float64 { return float64(n.chain.Status().FinalizedEpoch) }},
		{"beacon_current_justified_epoch", "The epoch of the justified checkpoint.", func() float64 { return float64(n.chain.Summary().Justified.Epoch) }},
		{"libp2p_peers", "How many peers are connected.", func() float64 { return float64(n.host.ConnectedPeers()) }},
		{"gean_syncing", "Whether the node is catching up with its peers.", func() float64 {
			if n.syncer.Behind() {
				return 1
			}
			return 0
		}},
	} {
		registry.MustRegister(prometheus.NewGaugeFunc(prometheus.GaugeOpts{Name: gauge.name, Help: gauge.help}, gauge.value))
	}
	registry.MustRegister(meshCollector{n.host.MeshPeers})
	return registry
}

var meshPeers = prometheus.NewDesc("gean_gossip_mesh_peers", "How many peers are in the gossipsub mesh of a topic.", []string{"topic"}, nil)

// meshCollector has the peers in the mesh of each topic. During a fork, a topic has those of both digests.
type meshCollector struct{ sizes func() map[string]int }

func (m meshCollector) Describe(out chan<- *prometheus.Desc) { out <- meshPeers }

func (m meshCollector) Collect(out chan<- prometheus.Metric) {
	peers := map[string]int{}
	for topic, size := range m.sizes() {
		// It is /eth2/<digest>/<name>/ssz_snappy.
		if parts := strings.Split(topic, "/"); len(parts) == 5 {
			peers[parts[3]] += size
		}
	}
	for name, size := range peers {
		out <- prometheus.MustNewConstMetric(meshPeers, prometheus.GaugeValue, float64(size), name)
	}
}
