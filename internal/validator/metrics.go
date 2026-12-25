package validator

import (
	"math"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"

	"github.com/geanlabs/gean/internal/signer"
)

type metrics struct {
	registry *prometheus.Registry
	// signed counts the messages that the node took, and failed the duties that went wrong.
	signed, failed *prometheus.CounterVec
}

func newMetrics() *metrics {
	m := &metrics{
		registry: prometheus.NewRegistry(),
		signed: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "gean_validator_signed_total", Help: "Signed messages that the beacon node took.",
		}, []string{"message"}),
		failed: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "gean_validator_failed_total", Help: "Duties that failed, of one or more validators.",
		}, []string{"duty"}),
	}
	m.registry.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}), m.signed, m.failed)
	return m
}

func (m *metrics) serveKeys(s *signer.Signer, keys int) {
	m.registry.MustRegister(
		prometheus.NewGaugeFunc(prometheus.GaugeOpts{Name: "gean_validator_keys", Help: "Keys that can sign."},
			func() float64 { return float64(keys) }),
		prometheus.NewGaugeFunc(prometheus.GaugeOpts{Name: "gean_validator_leaves_left", Help: "Signatures that the most used key can still make."},
			func() float64 {
				left, err := s.LeavesLeft()
				if err != nil {
					return 0
				}
				least := uint64(math.MaxUint32)
				for _, n := range left {
					least = min(least, n)
				}
				return float64(least)
			}),
	)
}
