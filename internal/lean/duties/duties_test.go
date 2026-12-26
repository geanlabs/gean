package duties

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	dto "github.com/prometheus/client_model/go"

	"github.com/geanlabs/gean/internal/core/clock"
	"github.com/geanlabs/gean/internal/lean/chain"
	"github.com/geanlabs/gean/internal/lean/keys"
	"github.com/geanlabs/gean/internal/lean/leantest"
	"github.com/geanlabs/gean/internal/lean/types"
)

// patient is how long to wait for a proof. One uses all of the machine, which other tests may be using too.
const patient = 2 * time.Minute

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// published is what a node sent, and when.
type published struct {
	message any
	at      uint64
}

type node struct {
	*Duties
	t     *testing.T
	clock *skewed
	sent  chan published
	ahead types.Slot
}

// skewed is a clock that can be set back while what waits for a time goes on waiting, as with a real one.
type skewed struct {
	*clock.Fake
	back atomic.Int64
}

func (s *skewed) Now() time.Time { return s.Fake.Now().Add(-time.Duration(s.back.Load())) }

func (s *skewed) TimerAt(t time.Time) clock.Timer {
	return s.Fake.TimerAt(t.Add(time.Duration(s.back.Load())))
}

func (n *node) send(m any) error {
	n.sent <- published{m, clock.UnixMilli(n.clock)}
	return nil
}
func (n *node) PublishBlock(_ context.Context, b *types.SignedBlock) error      { return n.send(b) }
func (n *node) PublishVote(_ context.Context, v *types.SignedAttestation) error { return n.send(v) }
func (n *node) PublishProof(_ context.Context, p *types.SignedAggregatedAttestation) error {
	return n.send(p)
}

// newNode returns a node with the first of a network's validators, that proves the votes of all.
func newNode(t *testing.T, n *leantest.Network, validators int) *node {
	var own []keys.Validator
	for i := range validators {
		own = append(own, keys.Validator{Index: types.ValidatorIndex(i), Attestation: n.Attesters[i], Proposal: n.Proposers[i]})
	}
	signer, err := keys.NewSigner(own, t.TempDir())
	must(t, err)
	d := &node{t: t, clock: &skewed{Fake: clock.NewFake(clock.FromUnixMilli(n.Config.GenesisTime*1000 - 500))}, sent: make(chan published, 100)}
	d.Duties = New(Options{
		Chain: n.Open(t), Signer: signer, Publisher: d, Clock: d.clock, Slots: n.Config.Clock(), Validators: len(n.Config.Validators),
		NetworkHead: func() (types.Slot, error) { return d.ahead, nil },
		MaxProofs:   3, Committees: chain.Subnets{Count: 1}, Subnets: []uint64{0},
	}, true)
	return d
}

func (n *node) run() {
	ctx, cancel := context.WithCancel(n.t.Context())
	done := make(chan struct{})
	go func() { defer close(done); n.Run(ctx) }()
	n.t.Cleanup(func() { cancel(); <-done })
}

// at has it be the start of an interval, and waits for the chain to know.
func (n *node) at(slot types.Slot, interval uint64) {
	n.t.Helper()
	intervals := uint64(slot)*types.IntervalsPerSlot + interval
	n.clock.Set(clock.FromUnixMilli(n.Slots.StartOf(intervals)))
	for end := time.Now().Add(10 * time.Second); n.Chain.Status().Intervals != intervals; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			n.t.Fatalf("interval %d has not begun", intervals)
		}
	}
}

// counts waits for a histogram or counter to have counted so many.
func (n *node) counts(what string, m prometheus.Metric, want uint64) {
	n.t.Helper()
	for end := time.Now().Add(patient); ; time.Sleep(time.Millisecond) {
		var got dto.Metric
		must(n.t, m.Write(&got))
		if got.GetHistogram().GetSampleCount() == want {
			return
		}
		if time.Now().After(end) {
			n.t.Fatalf("%s: %v, want %d", what, &got, want)
		}
	}
}

// next waits for what the node sends next.
func (n *node) next(what string) published {
	n.t.Helper()
	select {
	case p := <-n.sent:
		return p
	case <-time.After(patient):
		n.t.Fatalf("no %s", what)
		return published{}
	}
}

func (n *node) votes(slot types.Slot, count int) {
	n.t.Helper()
	for range count {
		if v, ok := n.next("vote").message.(*types.SignedAttestation); !ok || v.Data.Slot != slot {
			n.t.Fatalf("got %T, want a vote of slot %d", v, slot)
		}
	}
}

func (n *node) quiet(why string) {
	n.t.Helper()
	select {
	case p := <-n.sent:
		n.t.Errorf("sent %T though %s", p.message, why)
	case <-time.After(300 * time.Millisecond):
	}
}

// A node with all of a network's validators finalizes blocks.
func TestSlots(t *testing.T) {
	network := leantest.New(t, 4, 15)
	n := newNode(t, network, 4)
	n.run()
	n.quiet("the network has not started")
	for slot := types.Slot(0); slot < 5; slot++ {
		n.at(slot, 0)
		if slot > 0 {
			p := n.next("block")
			b, ok := p.message.(*types.SignedBlock)
			if !ok || b.Block.Slot != slot || p.at != n.Slots.StartOf(uint64(slot)*types.IntervalsPerSlot) {
				t.Fatalf("got %T at %d, want the block of slot %d", p.message, p.at, slot)
			}
			if slot > 1 && len(b.Block.Body.Attestations) == 0 {
				t.Errorf("no votes in the block of slot %d", slot)
			}
		}
		n.at(slot, voteInterval)
		n.votes(slot, 4)
		n.at(slot, proveInterval)
		proof, ok := n.next("proof").message.(*types.SignedAggregatedAttestation)
		if !ok || proof.Data.Slot != slot || len(proof.Proof.Participants.Indices()) != 4 {
			t.Fatalf("got %+v, want a proof of slot %d", proof, slot)
		}
		n.at(slot, 3)
		n.at(slot, buildInterval)
		if slot == 2 {
			n.counts("blocks made", n.metrics.buildTime, 3)
			n.quiet("the block's slot has not started")
		}
	}
	n.at(5, 0)
	n.next("block")
	if status := n.Chain.Status(); status.Finalized.Slot < 2 || status.Head.Slot != 5 {
		t.Errorf("status %+v", status)
	}
}

// With most votes there a proof is started early, but it is not sent before others expect it.
func TestEarlyProof(t *testing.T) {
	network := leantest.New(t, 4, 15)
	n := newNode(t, network, 3)
	n.run()
	n.at(0, voteInterval)
	n.votes(0, 3)
	due := n.Slots.StartOf(proveInterval)
	n.clock.Set(clock.FromUnixMilli(due - 500))
	n.counts("proofs made", n.metrics.proveTime, 1)
	n.quiet("it is not due")
	// The proof has been started without this one.
	must(t, n.Chain.AddVote(network.Vote(t, n.Chain, 0, 3), true))
	n.at(0, proveInterval)
	p := n.next("proof")
	if voters := p.message.(*types.SignedAggregatedAttestation).Proof.Participants.Count(); p.at != due || voters != 3 {
		t.Errorf("sent a proof of %d votes at %d, not of 3 at %d", voters, p.at, due)
	}
}

// Without most votes it waits for more.
func TestNoEarlyProof(t *testing.T) {
	network := leantest.New(t, 4, 15)
	n := newNode(t, network, 2)
	n.run()
	n.at(0, voteInterval)
	n.votes(0, 2)
	n.clock.Set(clock.FromUnixMilli(n.Slots.StartOf(proveInterval) - 500))
	n.quiet("it is not due")
	must(t, n.Chain.AddVote(network.Vote(t, n.Chain, 0, 3), true))
	n.at(0, proveInterval)
	if voters := n.next("proof").message.(*types.SignedAggregatedAttestation).Proof.Participants.Count(); voters != 3 {
		t.Errorf("a proof of %d votes, not 3", voters)
	}
}

func TestSyncing(t *testing.T) {
	n := newNode(t, leantest.New(t, 4, 31), 4)
	n.ahead = 9
	n.run()
	n.at(9, 0)
	n.at(9, voteInterval)
	n.quiet("the node syncs")
	if !n.Syncing() {
		t.Error("not syncing")
	}
	n.at(9, buildInterval)
	n.at(10, 0)
	n.quiet("the node syncs")
}

// A node that syncs does not start on a block either.
func TestSyncingMakesNoBlock(t *testing.T) {
	for _, syncing := range []bool{true, false} {
		n := newNode(t, leantest.New(t, 1, 7), 1)
		n.syncing.Store(syncing)
		n.clock.Set(clock.FromUnixMilli(n.Slots.StartOf(types.IntervalsPerSlot)))
		n.do(t.Context(), buildInterval)
		n.group.Close()
		want := uint64(1)
		if syncing {
			want = 0
		}
		n.counts("blocks made", n.metrics.buildTime, want)
	}
}

func TestNotAggregator(t *testing.T) {
	n := newNode(t, leantest.New(t, 4, 15), 1)
	n.SetAggregator(false)
	n.run()
	n.at(0, voteInterval)
	n.votes(0, 1)
	n.at(0, proveInterval)
	n.at(0, 3)
	n.quiet("it makes no proofs")
	if n.Chain.Signers(0) != 0 {
		t.Error("kept a signature")
	}
	// The clock is set back while the node waits for the next interval, which does not have it vote again.
	n.clock.back.Store(int64(3 * 800 * time.Millisecond))
	n.clock.Set(clock.FromUnixMilli(n.Slots.StartOf(buildInterval)))
	n.quiet("it has voted")
}

func TestGate(t *testing.T) {
	var g gate
	for _, test := range []struct {
		now, head, network types.Slot
		want               bool
	}{
		{4, 0, 4, false},   // a little behind
		{5, 0, 5, true},    // behind
		{6, 0, 0, false},   // nobody is ahead, so nobody proposes
		{7, 0, 1, false},   // as when a block is on its way
		{8, 0, 8, true},    // behind again
		{8, 5, 8, true},    // not close enough yet
		{8, 6, 8, false},   // there
		{10, 6, 10, false}, // again a little behind
	} {
		if got := g.update(test.now, test.head, test.network); got != test.want {
			t.Errorf("%+v: %t", test, got)
		}
	}
	g = gate{}
	for i := range types.Slot(patience + 5) {
		if got := g.update(100+i, 50, 90); got != (i < patience) {
			t.Errorf("syncing %t after %d slots without a block", got, i)
		}
	}
	if !g.update(200, 51, 90) {
		t.Error("not syncing though blocks come again")
	}
}

func TestNetworkHeadFails(t *testing.T) {
	n := newNode(t, leantest.New(t, 1, 7), 1)
	n.NetworkHead = func() (types.Slot, error) { return 0, errors.New("no disk") }
	n.checkSync(100)
	if n.Syncing() {
		t.Error("stopped for an error")
	}
}

// Each place in which votes are counted has those of the slot, by subnet.
func TestCoverage(t *testing.T) {
	network := leantest.New(t, 4, 15)
	n := newNode(t, network, 3)
	n.Committees.Count = 2
	gauges := func(section string, want ...float64) {
		t.Helper()
		for i, m := range []prometheus.Gauge{
			n.metrics.covered.WithLabelValues(section, "combined"), n.metrics.covered.WithLabelValues(section, "subnet_0"),
			n.metrics.covered.WithLabelValues(section, "subnet_1"), n.metrics.subnets.WithLabelValues(section),
		} {
			if got := testutil.ToFloat64(m); got != want[i] {
				t.Errorf("%s: gauge %d is %v, want %v", section, i, got, want[i])
			}
		}
	}
	n.run()
	n.at(0, voteInterval)
	n.votes(0, 3)
	n.at(0, proveInterval)
	n.next("proof")
	n.at(0, 3)
	n.at(0, buildInterval)
	tooLate := network.Vote(t, n.Chain, 0, 3)
	n.at(1, 0)
	n.next("block")
	must(t, n.Chain.AddVote(tooLate, true))
	jobs, err := n.Chain.Jobs(0, 1, chain.Subnets{Count: 1})
	must(t, err)
	proof, err := jobs[0].Run()
	must(t, err)
	must(t, n.Chain.AddOwnProof(proof))
	n.at(1, voteInterval)
	n.votes(1, 3)
	n.at(1, proveInterval)
	n.next("proof")
	gauges(timely, 3, 2, 1, 2)
	gauges(block, 3, 2, 1, 2)
	gauges(proposed, 3, 2, 1, 2)
	gauges(combined, 4, 2, 2, 2)
	if got := testutil.ToFloat64(n.metrics.covered.WithLabelValues(late, "subnet_1")); got == 0 {
		t.Error("the late vote is not counted")
	}

	diff := func(blockOnly, timelyOnly float64) {
		t.Helper()
		b, p := testutil.ToFloat64(n.metrics.diff.WithLabelValues("block_only")), testutil.ToFloat64(n.metrics.diff.WithLabelValues("timely_only"))
		if b != blockOnly || p != timelyOnly {
			t.Errorf("%v votes only in the block and %v only in proofs, want %v and %v", b, p, blockOnly, timelyOnly)
		}
	}
	n.reportSlot(0, voters{0: true, 3: true})
	diff(2, 1)
	// The head is not a block for this slot's votes, so there is nothing to compare them with.
	n.reportSlot(1, voters{0: true, 3: true})
	diff(2, 1)
}

// Nothing is proved while something else is, nor what is late by then.
func TestOneProofAtATime(t *testing.T) {
	network := leantest.New(t, 1, 15)
	n := newNode(t, network, 1)
	n.run()
	n.prover <- struct{}{}
	n.at(0, voteInterval)
	n.votes(0, 1)
	n.at(0, proveInterval)
	n.at(0, 3)
	n.quiet("the prover is busy")
	<-n.prover
	n.quiet("the votes are late")
	n.counts("proofs made", n.metrics.proveTime, 0)

	n.prover <- struct{}{}
	n.at(0, buildInterval)
	n.at(1, 0)
	n.quiet("the prover is busy")
	<-n.prover
	if b, ok := n.next("block").message.(*types.SignedBlock); !ok || b.Block.Slot != 1 {
		t.Errorf("got %+v, want the block of slot 1", b)
	}

	n.prover <- struct{}{}
	n.at(1, buildInterval)
	n.at(3, 0)
	<-n.prover
	n.quiet("the slot of the block is over")
	n.counts("blocks made", n.metrics.buildTime, 1)
}

func TestFit(t *testing.T) {
	d := New(Options{Slots: types.SlotClock{SlotMs: types.DefaultSlotMs}, MaxProofs: 3}, false)
	for i, test := range []struct {
		proofs int
		took   time.Duration
		want   int
	}{
		{3, 1600 * time.Millisecond, 3}, // just in time
		{3, 1601 * time.Millisecond, 2},
		{2, 1100 * time.Millisecond, 2}, // one more would take too long
		{2, 5 * time.Second, 1},
		{0, 5 * time.Second, 1},        // a block has room for one at least
		{0, 100 * time.Millisecond, 1}, // which says nothing of one with proofs
		{1, 800 * time.Millisecond, 2},
		{2, time.Second, 3},
		{3, time.Second, 3}, // as many as may be
	} {
		if d.proofs = d.fit(test.proofs, test.took); d.proofs != test.want {
			t.Fatalf("step %d: %d proofs, want %d", i, d.proofs, test.want)
		}
	}
}
