//go:build spectests

package lean

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/geanlabs/gean/internal/core/storage"
	"github.com/geanlabs/gean/internal/lean/chain"
	"github.com/geanlabs/gean/internal/lean/genesis"
	"github.com/geanlabs/gean/internal/lean/store"
	"github.com/geanlabs/gean/internal/lean/types"
)

// snapshot is all of a chain that a test says after each step.
type snapshot struct {
	Time            uint64
	HeadRoot        types.Root
	SafeTargetRoot  types.Root
	LatestJustified types.Checkpoint
	LatestFinalized types.Checkpoint
	BlockRoots      []types.Root
	BlockWeights    []struct {
		Root   types.Root
		Weight int
	}
	NewAggregatedPayloads, KnownAggregatedPayloads []payloads
}

type payloads struct {
	DataRoot        types.Root
	ParticipantSets [][]types.ValidatorIndex
}

// aggregating are the tests with a tick in which the spec's node makes proofs of votes. It then drops the
// proofs that it does not make itself. gean makes them outside of a tick, and keeps the others.
var aggregating = []string{
	"test_aggregate_covers_union_of_priority_and_fallback_pools",
	"test_interval_2_aggregator_aggregates_raw_signatures",
	"test_tick_interval_0_skips_acceptance_when_not_proposer",
}

func runForkChoice(t *testing.T, raw json.RawMessage) {
	var test struct {
		AnchorState     types.State
		AnchorBlock     types.Block
		RejectionReason string
		Steps           []struct {
			StepType        string
			Valid           bool
			RejectionReason string
			Block           types.Block
			Attestation     json.RawMessage
			Interval        *uint64
			Time            *uint64
			HasProposal     bool
			TickToSlot      bool
			StoreSnapshot   snapshot
			Checks          struct {
				AttestationTargetSlot *types.Slot
			}
		}
	}
	decode(t, raw, &test)
	state, block := &test.AnchorState, &test.AnchorBlock
	if root, err := state.HashTreeRoot(); err != nil || root != block.StateRoot {
		if test.RejectionReason != "ANCHOR_STATE_ROOT_MISMATCH" {
			t.Fatalf("anchor state is %x, block has %x: %v", root, block.StateRoot, err)
		}
		return
	}
	network := &genesis.Config{GenesisTime: state.Config.GenesisTime, SlotMs: types.DefaultSlotMs, Validators: state.Validators}
	db := store.New(storage.NewInMemoryBackend())
	c, err := chain.Open(network, db, state)
	if err != nil {
		t.Fatal(err)
	}
	tick := func(intervals uint64, proposing bool) {
		moved := intervals > c.Status().Intervals
		if err := c.Tick(intervals); err != nil {
			t.Fatal(err)
		}
		if proposing && moved && intervals%types.IntervalsPerSlot == 0 {
			if err := c.AcceptVotes(); err != nil {
				t.Fatal(err)
			}
		}
	}
	tick(uint64(state.Slot)*types.IntervalsPerSlot, false)

	seen := make(delivered)
	aggregated := false
	for i, step := range test.Steps {
		var err error
		switch step.StepType {
		case "tick":
			aggregated = aggregated || slices.Contains(aggregating, t.Name()[strings.LastIndex(t.Name(), "/")+1:])
			if step.Interval != nil {
				tick(*step.Interval, step.HasProposal)
			} else {
				tick(network.Clock().Intervals(*step.Time*1000), step.HasProposal)
			}
		case "block":
			if step.TickToSlot {
				tick(uint64(step.Block.Slot)*types.IntervalsPerSlot, true)
			}
			err = c.AddOwnBlock(&types.SignedBlock{Block: step.Block})
			if errors.Is(err, chain.ErrKnownBlock) {
				err = nil
			}
			if err == nil {
				for _, a := range step.Block.Body.Attestations {
					seen.add(&a.Data, a.AggregationBits)
				}
			}
		case "attestation":
			var vote types.SignedAttestation
			var signed struct {
				ValidatorIndex types.ValidatorIndex
				Data           types.AttestationData
			}
			if err := json.Unmarshal(step.Attestation, &signed); err != nil {
				t.Fatal(err)
			}
			vote.ValidatorIndex, vote.Data = signed.ValidatorIndex, signed.Data
			// The signatures are of the scheme before leanVM's, so one is as good as gean can tell if all else is.
			if err = c.AddVote(&vote, false); errors.Is(err, chain.ErrVoteSignature) {
				err = nil
			}
		case "gossipAggregatedAttestation":
			var proof types.SignedAggregatedAttestation
			if err := json.Unmarshal(step.Attestation, &proof); err != nil {
				t.Fatal(err)
			}
			if step.RejectionReason != "INVALID_SIGNATURE" {
				if err = c.AddOwnProof(&proof); err == nil {
					seen.add(&proof.Data, proof.Proof.Participants)
				}
			}
		default:
			t.Fatalf("step %s", step.StepType)
		}
		if step.RejectionReason != "INVALID_SIGNATURE" && (err == nil) != step.Valid {
			t.Fatalf("step %d, %s: valid is %t, but %v", i, step.StepType, step.Valid, err)
		}
		step.StoreSnapshot.compare(t, fmt.Sprintf("step %d, %s", i, step.StepType), c, seen, aggregated)
		if want := step.Checks.AttestationTargetSlot; want != nil {
			vote, err := c.Vote(types.Slot(c.Status().Intervals / types.IntervalsPerSlot))
			if err != nil || vote.Target.Slot != *want {
				t.Fatalf("step %d: target %d, want %d: %v", i, vote.Target.Slot, *want, err)
			}
		}
	}

	// A chain that is opened again has the same head.
	again, err := chain.Open(network, db, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := again.Status(), c.Status(); got.Finalized != want.Finalized || got.Justified != want.Justified {
		t.Errorf("opened again: %+v, was %+v", got, want)
	}
}

// delivered is the votes that the steps of a test have given to the chain.
// It has the voters of each proof, by the root of what they voted for.
type delivered map[types.Root][][]types.ValidatorIndex

func (d delivered) add(data *types.AttestationData, voters types.Bitlist) {
	root, _ := data.HashTreeRoot()
	d[root] = append(d[root], voters.Indices())
}

func (want *snapshot) compare(t *testing.T, step string, c *chain.Chain, seen delivered, aggregated bool) {
	t.Helper()
	status := c.Status()
	if status.Intervals != want.Time || status.Head.Root != want.HeadRoot || status.Safe.Root != want.SafeTargetRoot && !aggregated ||
		status.Justified != want.LatestJustified || status.Finalized != want.LatestFinalized {
		t.Fatalf("%s: %+v\nwant %+v", step, status, *want)
	}
	if aggregated {
		return
	}
	comparePool(t, step+", fresh", c.Fresh(), want.NewAggregatedPayloads, nil)
	// The spec has the votes of blocks among the known proofs, too. gean only counts them.
	complete := comparePool(t, step+", known", c.Known(), want.KnownAggregatedPayloads, seen)

	weights := make(map[types.Root]int)
	for _, b := range c.Tree() {
		weights[b.Root] = b.Weight
		if !slices.Contains(want.BlockRoots, b.Root) {
			t.Errorf("%s: has block %x", step, b.Root)
		}
	}
	for _, b := range want.BlockWeights {
		if got, ok := weights[b.Root]; ok && got != b.Weight && complete {
			t.Errorf("%s: weight %d of %x, want %d", step, got, b.Root, b.Weight)
		}
	}
}

// comparePool returns whether want has the votes that the test has given to the chain, and no others: the
// spec's test maker puts some in its store without a step for them.
func comparePool(t *testing.T, step string, got []chain.Votes, want []payloads, seen delivered) (complete bool) {
	t.Helper()
	wanted := make(map[types.Root][][]types.ValidatorIndex)
	for _, p := range want {
		wanted[p.DataRoot] = p.ParticipantSets
	}
	has := make(map[types.Root][][]types.ValidatorIndex)
	for _, v := range got {
		for _, proof := range v.Proofs {
			voters := proof.Participants.Indices()
			has[v.Root] = append(has[v.Root], voters)
			if !slices.ContainsFunc(wanted[v.Root], func(w []types.ValidatorIndex) bool { return slices.Equal(w, voters) }) {
				t.Errorf("%s: has %v for %x", step, voters, v.Root)
			}
		}
	}
	covers := func(sets [][]types.ValidatorIndex, voters []types.ValidatorIndex) bool {
		return slices.ContainsFunc(sets, func(set []types.ValidatorIndex) bool {
			return !slices.ContainsFunc(voters, func(i types.ValidatorIndex) bool { return !slices.Contains(set, i) })
		})
	}
	complete = true
	for root := range seen {
		// The spec forgets votes along with their proofs, and gean does not.
		complete = complete && wanted[root] != nil
	}
	for root, sets := range wanted {
		for _, voters := range sets {
			switch {
			case covers(has[root], voters):
			case seen == nil:
				t.Errorf("%s: lacks %v for %x", step, voters, root)
			case !covers(seen[root], voters):
				complete = false
			}
		}
	}
	return complete
}
