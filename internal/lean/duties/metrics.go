package duties

import (
	"strconv"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/geanlabs/gean/internal/core/logger"
	"github.com/geanlabs/gean/internal/lean/chain"
	"github.com/geanlabs/gean/internal/lean/types"
)

type metrics struct {
	buildTime, proveTime prometheus.Histogram
	built, failed        prometheus.Counter
	// How many validators the proofs of votes cover, how many subnets have one of them, and how many are
	// only in the block or only in the proofs that came in time.
	covered, subnets, diff *prometheus.GaugeVec
}

// The places in which votes are counted.
const (
	timely   = "timely"            // proofs of a slot's votes that came before they count for the head
	late     = "late"              // those that came after
	block    = "block"             // votes of a slot in the next one's block
	combined = "combined"          // all of these
	proving  = "agg_start_new"     // proofs that are there when the node starts on its own
	proposed = "proposal_combined" // votes in a block that the node makes
)

func newMetrics() metrics {
	seconds := []float64{0.1, 0.25, 0.5, 0.75, 1, 1.25, 1.5, 2, 4, 8}
	m := metrics{
		buildTime: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name: "lean_block_building_time_seconds", Help: "Time to make a block.", Buckets: seconds,
		}),
		proveTime: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name: "lean_pq_sig_aggregated_signatures_building_time_seconds", Help: "Time to make a proof of votes.", Buckets: seconds,
		}),
		built:  prometheus.NewCounter(prometheus.CounterOpts{Name: "lean_block_building_success_total", Help: "Blocks made."}),
		failed: prometheus.NewCounter(prometheus.CounterOpts{Name: "lean_block_building_failures_total", Help: "Blocks that could not be made."}),
		covered: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "lean_attestation_aggregate_coverage_validators", Help: "Validators whose votes are in proofs, by where these are.",
		}, []string{"section", "subnet"}),
		subnets: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "lean_attestation_aggregate_coverage_subnets", Help: "Subnets with a validator whose vote is in a proof, by where these are.",
		}, []string{"section"}),
		diff: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "lean_attestation_aggregate_coverage_diff_validators", Help: "Validators whose votes are only in the block, or only in proofs that came in time.",
		}, []string{"direction"}),
	}
	for _, section := range []string{timely, late, block, combined, proving, proposed} {
		m.covered.WithLabelValues(section, "combined")
		m.subnets.WithLabelValues(section)
	}
	m.diff.WithLabelValues("block_only")
	m.diff.WithLabelValues("timely_only")
	return m
}

// Metrics returns what the duties measure.
func (d *Duties) Metrics() []prometheus.Collector {
	m := &d.metrics
	return []prometheus.Collector{m.buildTime, m.proveTime, m.built, m.failed, m.covered, m.subnets, m.diff}
}

// voters is a set of validators.
type voters map[types.ValidatorIndex]bool

func (v voters) add(bits types.Bitlist) {
	for _, i := range bits.Indices() {
		v[i] = true
	}
}

// without returns how many of v are not in other.
func (v voters) without(other voters) (count int) {
	for i := range v {
		if !other[i] {
			count++
		}
	}
	return count
}

// votersOf returns whose votes the proofs are of. ofSlot, unless it is nil, says for which slots they count.
func votersOf(votes []chain.Votes, ofSlot func(types.Slot) bool) voters {
	all := voters{}
	for i := range votes {
		if ofSlot != nil && !ofSlot(votes[i].Data.Slot) {
			continue
		}
		for _, proof := range votes[i].Proofs {
			all.add(proof.Participants)
		}
	}
	return all
}

func (d *Duties) report(section string, v voters) {
	perSubnet := make([]int, d.Committees.Count)
	for i := range v {
		perSubnet[uint64(i)%d.Committees.Count]++
	}
	reached := 0
	for subnet, count := range perSubnet {
		d.metrics.covered.WithLabelValues(section, "subnet_"+strconv.Itoa(subnet)).Set(float64(count))
		if count > 0 {
			reached++
		}
	}
	d.metrics.covered.WithLabelValues(section, "combined").Set(float64(len(v)))
	d.metrics.subnets.WithLabelValues(section).Set(float64(reached))
}

// reportSlot reports on the votes of a slot, once the block of the next has had time to come. inTime are the
// voters of the proofs that came before they counted for the head.
func (d *Duties) reportSlot(slot types.Slot, inTime voters) {
	is := func(s types.Slot) bool { return s == slot }
	after, inBlock, all := votersOf(d.Chain.Fresh(), is), voters{}, voters{}
	head, err := d.Chain.SignedBlock(d.Chain.Status().Head.Root)
	if err != nil {
		logger.Error(logger.Chain, "read the head block: %v", err)
	}
	if head != nil {
		for _, a := range head.Block.Body.Attestations {
			if is(a.Data.Slot) {
				inBlock.add(a.AggregationBits)
			}
		}
	}
	for _, some := range []voters{inTime, after, inBlock} {
		for i := range some {
			all[i] = true
		}
	}
	d.report(timely, inTime)
	d.report(late, after)
	d.report(block, inBlock)
	d.report(combined, all)
	// Without a block for them there is nothing to compare.
	if len(inBlock) > 0 {
		d.metrics.diff.WithLabelValues("block_only").Set(float64(inBlock.without(inTime)))
		d.metrics.diff.WithLabelValues("timely_only").Set(float64(inTime.without(inBlock)))
	}
}
