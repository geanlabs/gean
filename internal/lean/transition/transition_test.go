package transition

import (
	"errors"
	"math"
	"math/big"
	"testing"

	"github.com/geanlabs/gean/internal/lean/types"
)

func genesis(validators int) *types.State {
	s := &types.State{Validators: make([]types.Validator, validators)}
	for i := range s.Validators {
		s.Validators[i].Index = types.ValidatorIndex(i)
	}
	body, err := (&types.BlockBody{}).HashTreeRoot()
	if err != nil {
		panic(err)
	}
	s.LatestBlockHeader.BodyRoot = body
	return s
}

// build returns the block that extends s at slot with votes, and the state after it.
func build(t *testing.T, s *types.State, slot types.Slot, votes ...types.AggregatedAttestation) (*types.Block, *types.State) {
	t.Helper()
	at := s.Copy()
	if err := ProcessSlots(at, slot); err != nil {
		t.Fatal(err)
	}
	parent, err := at.LatestBlockHeader.HashTreeRoot()
	if err != nil {
		t.Fatal(err)
	}
	b := &types.Block{
		Slot: slot, ProposerIndex: Proposer(slot, len(s.Validators)), ParentRoot: parent,
		Body: types.BlockBody{Attestations: votes},
	}
	post := s.Copy()
	if err := ApplyBlock(post, b); err != nil {
		t.Fatal(err)
	}
	if b.StateRoot, err = post.HashTreeRoot(); err != nil {
		t.Fatal(err)
	}
	return b, post
}

func TestSlotTooFar(t *testing.T) {
	s := genesis(4)
	for _, slot := range []types.Slot{types.HistoricalRootsLimit + 1, 1 << 40, math.MaxUint64} {
		at := s.Copy()
		if err := ProcessSlots(at, slot); err != nil {
			t.Fatal(err)
		}
		parent, err := at.LatestBlockHeader.HashTreeRoot()
		if err != nil {
			t.Fatal(err)
		}
		b := &types.Block{Slot: slot, ProposerIndex: Proposer(slot, 4), ParentRoot: parent}
		if err := ApplyBlock(s.Copy(), b); !errors.Is(err, ErrHistoryFull) {
			t.Errorf("slot %d: %v", slot, err)
		}
	}
	if _, post := build(t, s, types.HistoricalRootsLimit); len(post.HistoricalBlockHashes) != types.HistoricalRootsLimit {
		t.Errorf("history of %d", len(post.HistoricalBlockHashes))
	}
}

// Two votes in one block justify slot 1 and then slot 2, which finalizes slot 1.
func TestFinalize(t *testing.T) {
	s := genesis(3)
	_, s = build(t, s, 1)
	b2, s := build(t, s, 2)
	b3, s := build(t, s, 3)
	at := func(slot types.Slot) types.Checkpoint {
		if slot == 2 {
			return types.Checkpoint{Slot: 2, Root: b3.ParentRoot}
		}
		return types.Checkpoint{Slot: slot, Root: s.HistoricalBlockHashes[slot]}
	}
	if at(1).Root != b2.ParentRoot {
		t.Fatal("history has another block at slot 1")
	}
	vote := func(source, target types.Slot, voters ...types.ValidatorIndex) types.AggregatedAttestation {
		return types.AggregatedAttestation{
			AggregationBits: types.BitlistOf(voters...),
			Data:            types.AttestationData{Slot: target, Source: at(source), Target: at(target), Head: at(target)},
		}
	}
	before, err := s.HashTreeRoot()
	if err != nil {
		t.Fatal(err)
	}
	b, post := build(t, s, 4, vote(0, 1, 0, 1), vote(1, 2, 1), vote(1, 2, 2))
	if post.LatestJustified != at(2) || post.LatestFinalized != at(1) || len(post.JustificationsRoots) != 0 {
		t.Errorf("justified %d, finalized %d, %d open targets", post.LatestJustified.Slot, post.LatestFinalized.Slot, len(post.JustificationsRoots))
	}
	if got := post.JustifiedSlots; got.Len() != 2 || !got.Get(0) || got.Get(1) {
		t.Errorf("justified slots after 1: %08b", got)
	}
	if after, err := s.HashTreeRoot(); err != nil || after != before {
		t.Error("applying a block to a copy changed the state")
	}
	b.StateRoot[0]++
	if err := StateTransition(s.Copy(), b); !errors.Is(err, ErrWrongStateRoot) {
		t.Errorf("wrong state root: %v", err)
	}

	// One vote of three is not enough, and stays in the state for the next block.
	_, post = build(t, s, 4, vote(0, 1, 2))
	if post.LatestJustified.Slot != 0 || len(post.JustificationsRoots) != 1 || post.JustificationsValidators.Count() != 1 {
		t.Errorf("one vote: justified %d, %d open targets", post.LatestJustified.Slot, len(post.JustificationsRoots))
	}
}

func TestJustifiable(t *testing.T) {
	check := func(delta uint64) {
		n := new(big.Int).Sqrt(new(big.Int).SetUint64(delta))
		square := new(big.Int).Mul(n, n)
		pronic := new(big.Int).Add(square, n)
		d := new(big.Int).SetUint64(delta)
		want := delta <= 5 || square.Cmp(d) == 0 || pronic.Cmp(d) == 0
		if got := IsJustifiable(types.Slot(delta), 0); got != want {
			t.Fatalf("%d slots after: %t", delta, got)
		}
	}
	for delta := range uint64(10_000) {
		check(delta)
	}
	// Around large squares and pronic numbers, where a float is not exact.
	for _, n := range []uint64{1 << 26, 94_906_265, 94_906_267, 1<<32 - 2, 1<<32 - 1} {
		for _, d := range []uint64{n * n, n * (n + 1)} {
			for _, delta := range []uint64{d - 1, d, d + 1} {
				check(delta)
			}
		}
	}
	check(math.MaxUint64)
	if IsJustifiable(4, 5) {
		t.Error("a slot before the finalized one is justifiable")
	}
}
