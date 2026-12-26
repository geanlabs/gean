package forkchoice

import (
	"errors"
	"testing"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

// oneAttester has each slot's only attester, so that each of the eight attests once an epoch.
func oneAttester(_ types.Root, slot types.Slot) ([]types.ValidatorIndex, error) {
	return []types.ValidatorIndex{types.ValidatorIndex(slot % 8)}, nil
}

// newConfirmed returns a store at slot 2 of its first epoch and the rule, which confirmed parent.
func newConfirmed(t *testing.T) (*Store, *FastConfirmation) {
	t.Helper()
	s := newStore(1)
	s.config.ConfirmationByzantineThreshold = 25
	for i := range s.voters {
		s.voters[i].Active = true
	}
	s.votersAt = func(izar.Checkpoint) ([]Voter, error) { return s.voters, nil }
	f := NewFastConfirmation(s, oneAttester)
	if err := f.Run(); err != nil {
		t.Fatal(err)
	}
	s.blocks[1].committee, s.blocks[2].committee = []types.ValidatorIndex{1}, []types.ValidatorIndex{1}
	s.vote(t, 1, parent, 1)
	if err := s.OnTick(2 * slotMs); err != nil {
		t.Fatal(err)
	}
	if err := f.Run(); err != nil || f.Confirmed != parent || f.Safe() != parent {
		t.Fatalf("confirmed %x, %v, want %x", f.Confirmed, err, parent)
	}
	return s, f
}

func TestFastConfirmationStartsOver(t *testing.T) {
	t.Run("after a slot without a run", func(t *testing.T) {
		s, f := newConfirmed(t)
		if err := s.OnTick(4 * slotMs); err != nil {
			t.Fatal(err)
		}
		if err := f.Run(); err != nil || f.PreviousHead != genesis {
			t.Errorf("previous head %x, %v, want %x", f.PreviousHead, err, genesis)
		}
	})
	t.Run("after an error", func(t *testing.T) {
		s, f := newConfirmed(t)
		if err := s.OnTick(3 * slotMs); err != nil {
			t.Fatal(err)
		}
		// Its block has no committee, so that is asked for.
		fail := errors.New("no state")
		f.committeeAt = func(types.Root, types.Slot) ([]types.ValidatorIndex, error) { return nil, fail }
		s.blocks[3].slot = 1
		if err := f.Run(); !errors.Is(err, fail) || f.Safe() != genesis || f.RanIn(3) {
			t.Errorf("safe %x, %v", f.Safe(), err)
		}
	})
	t.Run("not twice in a slot", func(t *testing.T) {
		_, f := newConfirmed(t)
		before := f.Confirmation
		if err := f.Run(); err != nil || f.Confirmation != before {
			t.Errorf("%+v, %v, want %+v", f.Confirmation, err, before)
		}
	})
}

// The execution client refuses a safe block that the head does not build on.
func TestSafeIsOnTheHeadsChain(t *testing.T) {
	s, f := newConfirmed(t)
	s.vote(t, 2, other, 0, 1, 2, 3, 4)
	if head := s.Head().Root; head != other || f.Safe() != genesis {
		t.Errorf("safe %x of head %x, want the finalized block", f.Safe(), head)
	}
}

// The execution client may yet refuse the payload that a block builds on.
func TestOptimisticBlockIsNotConfirmed(t *testing.T) {
	for state, want := range map[payloadState]bool{valid: true, optimistic: false, invalid: false} {
		s, f := newConfirmed(t)
		s.blocks[1].parentHash = types.Hash32{1}
		s.payloads[types.Hash32{1}] = state
		if r := f.begin(2); r.oneConfirmed(r.source(f.CurrentObserved), 1) != want {
			t.Errorf("payload state %d: want confirmed %t", state, want)
		}
	}
}

// A slashed validator is still in its committee and in the total, though its votes do not count. One that is not active is in
// neither. Before Izar, a whole epoch of committees weighs as much as the total.
func TestCommitteeWeight(t *testing.T) {
	for _, tc := range []struct {
		izar       string
		start, end types.Slot
		want       types.Gwei
	}{
		{"0", 1, 4, 2 * unit}, {"0", 2, 3, 1}, {"0", 3, 3, 0}, {"0", 0, 8, 6 * unit},
		{"9", 1, 4, 2 * unit}, {"9", 0, 7, 6 * unit}, {"9", 0, 8, 7 * unit}, {"9", 1, 9, 6 * unit}, {"9", 1, 16, 7 * unit},
	} {
		s := newStore(20)
		s.config = forkedConfig(t, tc.izar)
		s.config.EffectiveBalanceIncrement = 1
		for i := range s.voters {
			s.voters[i].Active = true
		}
		s.voters[1].Counts = false
		s.voters[2].Active, s.voters[2].Counts = false, false
		f := NewFastConfirmation(s, func(_ types.Root, slot types.Slot) ([]types.ValidatorIndex, error) {
			if slot%8 == 7 {
				return nil, nil // Its attester is in no committee, which only the total shows.
			}
			return oneAttester(types.Root{}, slot)
		})
		for i := range s.blocks {
			s.blocks[i].slot = 0
		}
		s.blocks[0].committee = []types.ValidatorIndex{0}
		for i := range s.blocks {
			s.blocks[i].committee = s.blocks[0].committee
		}
		// The current slot is the end of most ranges, which are added up in another way.
		for _, slot := range []types.Slot{20, tc.end} {
			r := f.begin(slot)
			if got := r.weigh(newBalances(s.config, s.voters), tc.start, tc.end).all; got != tc.want || r.err != nil {
				t.Errorf("Izar at %s, slots %d to %d, in slot %d: %d, %v, want %d", tc.izar, tc.start, tc.end, slot, got, r.err, tc.want)
			}
		}
	}
}

// Two thirds are of all stake, that of slashed validators included.
func TestTargetNeedsTwoThirdsOfAllStake(t *testing.T) {
	_, f := newConfirmed(t)
	r := f.begin(2)
	r.pulledUp = &balances{active: 9 * unit, unslashed: 6 * unit}
	for honest, want := range map[types.Gwei]bool{6 * unit: true, 6*unit - 1: false} {
		if r.honest = &honest; r.targetJustified() != want {
			t.Errorf("honest support of %d: want justified %t", honest, want)
		}
	}
}

// What was confirmed is checked again by the balances that it was confirmed by, which are not those of the justified state.
func TestBalancesOfTheObservedCheckpoints(t *testing.T) {
	s, f := newConfirmed(t)
	heavier := append([]Voter(nil), s.voters...)
	heavier[1].Balance = 100 * unit
	s.votersAt = func(at izar.Checkpoint) ([]Voter, error) {
		if at.Epoch == 0 {
			t.Errorf("asked for the voters of the justified state, which are known")
		}
		return heavier, nil
	}
	f.PreviousObserved = izar.Checkpoint{Epoch: 1, Root: genesis}
	r := f.begin(2)
	if got := r.source(f.PreviousObserved).active; got != 107*unit {
		t.Errorf("balances of %d, want those of the checkpoint", got)
	}
	if !r.chainSafe(1) {
		t.Error("the confirmed chain does not hold")
	}
	// With the balances of the current one it would hold.
	f.sources[f.PreviousObserved].scores[1][Pending] = 0
	if r.chainSafe(1) {
		t.Error("the confirmed chain holds without support in the previous balances")
	}
}

// The state that a checkpoint from before Izar would have in it may not exist. Nothing is confirmed by it, but the rule goes on.
func TestObservedStateThatCannotReachIzar(t *testing.T) {
	s, f := newConfirmed(t)
	s.config = forkedConfig(t, "0")
	reads := 0
	s.votersAt = func(izar.Checkpoint) ([]Voter, error) { reads++; return nil, errors.New("no keys") }
	r := f.begin(2)
	r.config = forkedConfig(t, "1")
	r.epoch = 1
	for range 2 {
		if b := r.source(izar.Checkpoint{Root: parent}); b != nil || r.err != nil || r.oneConfirmed(b, 1) || reads != 1 {
			t.Errorf("balances %v, %v, after %d reads", b, r.err, reads)
		}
	}
	if b := r.source(izar.Checkpoint{Epoch: 2, Root: parent}); b != nil || r.err == nil {
		t.Errorf("balances %v of a state of Izar that cannot be read, %v", b, r.err)
	}
}
