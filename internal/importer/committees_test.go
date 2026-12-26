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
	extend(trunk, 2*perEpoch+4, 5*perEpoch, 2)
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
				i.states = map[types.Root]*versioned.State{other.Root: states[other.Root]}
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
	i.states = maps.Clone(states)
	last := blocks[len(blocks)-1]
	if s := i.withCommittees(&izar.AttestationData{BeaconBlockRoot: last.Root}); s != states[last.Root] {
		t.Error("a block's own state does not serve")
	}
}
