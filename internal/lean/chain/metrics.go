package chain

import (
	"errors"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

type metrics struct {
	blockTime, transitionTime, voteTime, reorgDepth prometheus.Histogram
	validVotes, invalidVotes, reorgs                prometheus.Counter
}

func newMetrics() metrics {
	histogram := func(name, help string, buckets ...float64) prometheus.Histogram {
		return prometheus.NewHistogram(prometheus.HistogramOpts{Name: name, Help: help, Buckets: buckets})
	}
	counter := func(name, help string) prometheus.Counter {
		return prometheus.NewCounter(prometheus.CounterOpts{Name: name, Help: help})
	}
	return metrics{
		blockTime: histogram("lean_fork_choice_block_processing_time_seconds", "Time to check a block and make it part of the chain.",
			0.005, 0.01, 0.025, 0.05, 0.1, 1, 1.25, 1.5, 2, 4),
		transitionTime: histogram("lean_state_transition_time_seconds", "Time to apply a block to its parent's state.",
			0.25, 0.5, 0.75, 1, 1.25, 1.5, 2, 2.5, 3, 4),
		voteTime: histogram("lean_attestation_validation_time_seconds", "Time to check what a vote is for, without its signature.",
			0.005, 0.01, 0.025, 0.05, 0.1, 1),
		reorgDepth: histogram("lean_fork_choice_reorg_depth", "How many blocks a reorg took off the head's chain.",
			1, 2, 3, 5, 7, 10, 20, 30, 50, 100),
		validVotes:   counter("lean_attestations_valid_total", "Votes and proofs of votes that are valid."),
		invalidVotes: counter("lean_attestations_invalid_total", "Votes and proofs of votes that are not valid."),
		reorgs:       counter("lean_fork_choice_reorgs_total", "How often the head moved to another branch."),
	}
}

// Metrics returns what the chain measures.
func (c *Chain) Metrics() []prometheus.Collector {
	m := &c.metrics
	return []prometheus.Collector{m.blockTime, m.transitionTime, m.voteTime, m.reorgDepth, m.validVotes, m.invalidVotes, m.reorgs}
}

// countVote counts a vote, or a proof of some, by what came of it. One for a block that is not here yet may
// be valid, and comes again.
func (m *metrics) countVote(err error) {
	var missing *Missing
	switch {
	case err == nil:
		m.validVotes.Inc()
	case !errors.As(err, &missing):
		m.invalidVotes.Inc()
	}
}

func since(h prometheus.Histogram, start time.Time) { h.Observe(time.Since(start).Seconds()) }
