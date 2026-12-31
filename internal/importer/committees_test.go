package importer

import (
	"maps"
	"reflect"
	"testing"

	"github.com/geanlabs/gean/internal/core/storage"
	"github.com/geanlabs/gean/internal/execution"
	"github.com/geanlabs/gean/internal/store"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
	"github.com/geanlabs/gean/testing/testchain"
)

// Another state stands in for that of an attested block only if it has the same committees, also when the block is on
// another branch.
func TestCommitteesOfOtherStates(t *testing.T) {
	c := testchain.New(t)
	i, err := New(c.Config, store.New(c.Config, storage.NewInMemoryBackend()), &versioned.Block{Izar: c.Genesis.Signed},
		&versioned.State{Izar: c.Genesis.State}, testchain.AnySignature)
	if err != nil {
		t.Fatal(err)
	}
	perEpoch := types.Slot(c.Config.SlotsPerEpoch)
	var blocks []*testchain.Block
	// A branch leaves out a slot, so that it has other randomness from there on.
	extend := func(parent *testchain.Block, from, to types.Slot, graffiti byte) *testchain.Block {
		for slot := from; slot < to; slot++ {
			parent = c.Build(parent, slot, testchain.Options{NoVotes: true, Graffiti: graffiti})
			blocks = append(blocks, parent)
		}
		return parent
	}
	trunk := extend(c.Genesis, 1, 2*perEpoch+3, 0)
	extend(trunk, 2*perEpoch+3, 5*perEpoch, 1)
	late := extend(trunk, 2*perEpoch+4, 3*perEpoch+3, 2)
	extend(late, 3*perEpoch+3, 5*perEpoch, 3)
	extend(late, 3*perEpoch+4, 5*perEpoch, 2)
	states := map[types.Root]*versioned.State{}
	for _, b := range blocks {
		if err := i.OnTick(i.forkChoice.SlotStartMs(max(b.Signed.Message.Slot, i.forkChoice.CurrentSlot()))); err != nil {
			t.Fatal(err)
		}
		states[b.Root] = &versioned.State{Izar: b.State}
		if err := i.OnBlock(&versioned.Block{Izar: b.Signed}); err != nil {
			t.Fatal(err)
		}
		envelope := &versioned.Envelope{Izar: b.Envelope}
		if _, err := i.CheckExecutionPayloadEnvelope(envelope); err != nil {
			t.Fatal(err)
		}
		if err := i.OnPayloadStatus(envelope, execution.PayloadStatus{Validity: execution.Valid}); err != nil {
			t.Fatal(err)
		}
	}

	same, across, none := 0, 0, 0
	for _, b := range blocks {
		slot := b.Signed.Message.Slot
		for _, target := range []types.Epoch{types.Epoch(slot / perEpoch), types.Epoch(slot/perEpoch) + 1} {
			for _, other := range blocks {
				if other == b {
					continue
				}
				i.states = newHeldStates(map[types.Root]*versioned.State{other.Root: states[other.Root]})
				s := i.withCommittees(&izar.AttestationData{BeaconBlockRoot: b.Root, Target: izar.Checkpoint{Epoch: target}})
				if s == nil {
					none++
					continue
				}
				for at := types.Slot(target) * perEpoch; at < types.Slot(target+1)*perEpoch; at++ {
					want, err := i.rules.Committees(states[b.Root], at)
					if err != nil {
						t.Fatal(err)
					}
					got, err := i.rules.Committees(s, at)
					if err != nil || !reflect.DeepEqual(got, want) {
						t.Fatalf("the state of slot %d (graffiti %x) has other committees in slot %d than that of slot %d (%x): %v",
							s.Slot(), other.Signed.Message.Body.Graffiti[0], at, slot, b.Signed.Message.Body.Graffiti[0], err)
					}
				}
				if x, y := b.Signed.Message.Body.Graffiti[0], other.Signed.Message.Body.Graffiti[0]; x != y && x != 0 && y != 0 {
					across++
				} else {
					same++
				}
			}
		}
	}
	if same == 0 || across == 0 || none == 0 {
		t.Errorf("%d states stand in on one chain, %d across branches, and %d not", same, across, none)
	}
	last, before := blocks[len(blocks)-1], blocks[len(blocks)-2]
	data := &izar.AttestationData{BeaconBlockRoot: before.Root, Target: izar.Checkpoint{Epoch: 4}}
	i.states = newHeldStates(maps.Clone(states))
	if s, err := i.CommitteeState(data); err != nil || s != states[before.Root] {
		t.Errorf("a block's own state does not serve: %v", err)
	}
	i.states = newHeldStates(map[types.Root]*versioned.State{last.Root: states[last.Root]})
	if s, err := i.CommitteeState(data); err != nil || s != states[last.Root] {
		t.Errorf("a state is rebuilt for a vote, though another serves: %v", err)
	}
	// At a fork, the same chain before it is not enough.
	if i.config, err = types.ParseConfig(testchain.BLSConfigYAML(t, 0, 4)); err != nil {
		t.Fatal(err)
	}
	if s := i.withCommittees(data); s != states[last.Root] {
		t.Error("no state serves at a fork, though one is of the same chain")
	}
	// The fork's first block comes too late to change its committees.
	first := blocks[len(blocks)-int(perEpoch)] //nolint:gosec // It is small.
	if !i.SameCommittees(first.Root, first.Signed.Message.ParentRoot, 4) {
		t.Errorf("the block of slot %d has other committees than its parent", first.Signed.Message.Slot)
	}
	other := map[types.Root]*versioned.State{}
	for _, b := range blocks {
		if b.Signed.Message.Body.Graffiti[0] == 3 {
			other[b.Root] = states[b.Root]
		}
	}
	i.states = newHeldStates(other)
	if s := i.withCommittees(data); s != nil {
		t.Error("a state of a branch that left in the epoch before serves at a fork")
	}
}
