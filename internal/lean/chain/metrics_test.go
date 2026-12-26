package chain

import (
	"errors"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"
	dto "github.com/prometheus/client_model/go"

	"github.com/geanlabs/gean/internal/core/storage"
	"github.com/geanlabs/gean/internal/lean/types"
)

func TestReorg(t *testing.T) {
	for _, blocks := range []types.Slot{1, 2} {
		testReorg(t, blocks)
	}
}

// testReorg has the head leave a chain with some blocks for one that has votes.
func testReorg(t *testing.T, blocks types.Slot) {
	t.Helper()
	network := newNetwork()
	c, other := open(t, network, storage.NewInMemoryBackend()), open(t, network, storage.NewInMemoryBackend())
	for slot := types.Slot(1); slot <= blocks; slot++ {
		must(t, c.Tick(uint64(slot)*types.IntervalsPerSlot))
		must(t, c.AddOwnBlock(build(t, c, c.Status().Head.Root, slot, nil)))
	}
	if testutil.ToFloat64(c.metrics.reorgs) != 0 {
		t.Error("a longer chain is not a reorg")
	}

	// The other chain has no blocks at slots 1 and 2, and votes in its second.
	propose := func(slot types.Slot) {
		t.Helper()
		must(t, other.Tick(uint64(slot)*types.IntervalsPerSlot))
		must(t, c.Tick(uint64(slot)*types.IntervalsPerSlot))
		p, err := other.Propose(slot, 3)
		must(t, err)
		b := &types.SignedBlock{Block: p.Block}
		must(t, other.AddOwnBlock(b))
		must(t, c.AddOwnBlock(b))
	}
	propose(3)
	data, err := other.Vote(3)
	must(t, err)
	voters := types.NewBitlist(validators)
	for i := range validators {
		voters.Set(i)
	}
	must(t, other.AddOwnProof(&types.SignedAggregatedAttestation{Data: *data, Proof: types.SingleMessageAggregate{Participants: voters}}))
	propose(4)
	if c.Status().Head != other.Status().Head {
		t.Fatal("the head is not where the votes are")
	}
	var depth dto.Metric
	must(t, c.metrics.reorgDepth.Write(&depth))
	if n := testutil.ToFloat64(c.metrics.reorgs); n != 1 || depth.Histogram.GetSampleSum() != float64(blocks) {
		t.Errorf("%v reorgs of %v blocks, want 1 of %d", n, depth.Histogram.GetSampleSum(), blocks)
	}
}

func TestVoteCounts(t *testing.T) {
	c := open(t, newNetwork(), storage.NewInMemoryBackend())
	extend(t, c, 1)
	must(t, c.Tick(6))
	data, err := c.Vote(1)
	must(t, err)
	counts := func(valid, invalid float64) {
		t.Helper()
		if v, i := testutil.ToFloat64(c.metrics.validVotes), testutil.ToFloat64(c.metrics.invalidVotes); v != valid || i != invalid {
			t.Errorf("%v valid and %v invalid votes, want %v and %v", v, i, valid, invalid)
		}
	}
	proof := &types.SignedAggregatedAttestation{Data: *data, Proof: types.SingleMessageAggregate{Participants: types.NewBitlist(validators)}}
	proof.Proof.Participants.Set(0)
	must(t, c.AddOwnProof(proof))
	counts(1, 0)
	if err := c.AddProof(proof); !errors.Is(err, ErrVoteProof) {
		t.Errorf("proof of nothing: %v", err)
	}
	counts(1, 1)
	// It may be valid once the block is here.
	proof.Data.Head.Root = types.Root{9}
	if err := c.AddProof(proof); !errors.As(err, new(*Missing)) {
		t.Errorf("vote for an unknown block: %v", err)
	}
	counts(1, 1)
}
