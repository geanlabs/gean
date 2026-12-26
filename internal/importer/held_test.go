package importer

import (
	"reflect"
	"slices"
	"testing"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/fulu"
	"github.com/geanlabs/gean/internal/types/gloas"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
)

// However many blocks change a validator, few lists are held, and each state is what it was.
func TestHeldStates(t *testing.T) {
	for _, fork := range []types.Fork{types.Fulu, types.Gloas, types.Heze, types.Izar} {
		t.Run(fork.String(), func(t *testing.T) {
			// make returns a state, one of whose validators is its own. The registry grows on the way.
			make := func(slot types.Slot) *versioned.State {
				list := make([]heze.Validator, 2000+slot/4)
				ofIzar := make([]izar.Validator, len(list))
				for i := range list {
					list[i].EffectiveBalance, ofIzar[i].EffectiveBalance = types.Gwei(i), types.Gwei(i)
				}
				list[50*slot].ExitEpoch, ofIzar[50*slot].ExitEpoch = 7, 7
				switch fork {
				case types.Fulu:
					return &versioned.State{Fulu: &fulu.BeaconState{Slot: slot, Validators: list, Balances: []types.Gwei{1}}}
				case types.Gloas:
					return &versioned.State{Gloas: &gloas.BeaconState{Slot: slot, Validators: list, Balances: []types.Gwei{1}}}
				case types.Heze:
					return &versioned.State{Heze: &heze.BeaconState{Slot: slot, Validators: list, Balances: []types.Gwei{1}}}
				}
				return &versioned.State{Izar: &izar.BeaconState{Slot: slot, Validators: ofIzar, Balances: []types.Gwei{1}}}
			}
			h := newHeldStates(map[types.Root]*versioned.State{})
			root := func(slot types.Slot) types.Root { return types.Root{1, byte(slot)} }
			const count = 30
			for slot := types.Slot(0); slot < count; slot++ {
				h.put(root(slot), make(slot))
				h.limit(root(0))
			}
			lists := func() int {
				all := map[any]bool{}
				for _, s := range h.whole {
					all[s.ValidatorList()] = true
				}
				for _, p := range h.packed {
					if fork == types.Izar {
						all[&p.izar.base[0]] = true
					} else {
						all[&p.heze.base[0]] = true
					}
				}
				return len(all)
			}
			check := func() {
				t.Helper()
				if got := lists(); got > maxValidatorLists+1 {
					t.Errorf("%d lists of validators are held, want at most %d", got, maxValidatorLists+1)
				}
				if got := len(h.bySlot()); got != count {
					t.Errorf("%d states are held, want %d", got, count)
				}
			}
			check()
			for _, slot := range []types.Slot{0, count - 1, count - 2} {
				if h.whole[root(slot)] == nil {
					t.Errorf("the state of slot %d is packed", slot)
				}
			}
			for range 2 {
				for slot := types.Slot(0); slot < count; slot++ {
					if got := h.get(root(slot)); !reflect.DeepEqual(got, make(slot)) {
						t.Fatalf("the state of slot %d is another now", slot)
					}
					check()
				}
			}
			h.remove(root(3))
			if h.get(root(3)) != nil || len(h.bySlot()) != count-1 {
				t.Error("a state that is removed is still held")
			}
		})
	}
}

// States that share a list are left as they are.
func TestSharedListsStay(t *testing.T) {
	list := make([]heze.Validator, 3)
	states := map[types.Root]*versioned.State{}
	for slot := range types.Slot(40) {
		states[types.Root{byte(slot)}] = &versioned.State{Fulu: &fulu.BeaconState{Slot: slot, Validators: list}}
	}
	h := newHeldStates(states)
	h.limit(types.Root{})
	if len(h.packed) != 0 || len(h.whole) != 40 {
		t.Errorf("%d states are packed though all share a list", len(h.packed))
	}
}

// A list is told by another only if few elements differ, and then exactly.
func TestListChanges(t *testing.T) {
	base := make([]types.Gwei, 3*maxChanges)
	many := slices.Clone(base)
	for i := range maxChanges + 1 {
		many[2*i] = 1
	}
	few := slices.Clone(many)
	few[0] = 0
	for name, tc := range map[string]struct {
		list []types.Gwei
		ok   bool
	}{
		"same":     {slices.Clone(base), true},
		"few":      {few, true},
		"many":     {many, false},
		"shorter":  {base[:10], true},
		"longer":   {append(slices.Clone(base), 5, 6), true},
		"too long": {make([]types.Gwei, len(base)+maxChanges+1), false},
		"empty":    {[]types.Gwei{}, true},
	} {
		c, ok := compare(base, tc.list)
		if ok != tc.ok {
			t.Errorf("%s: told by the other %v, want %v", name, ok, tc.ok)
		}
		if ok && !slices.Equal(c.list(), tc.list) {
			t.Errorf("%s: another list comes back", name)
		}
	}
	if slices.ContainsFunc(base, func(b types.Gwei) bool { return b != 0 }) {
		t.Error("the base changed")
	}
}

// The import of blocks and the time that passes keep the lists few.
func TestPruneLimitsLists(t *testing.T) {
	i, _, head := newImporter(t)
	for slot := types.Slot(10); slot < 30; slot++ {
		i.states.put(types.Root{3, byte(slot)}, &versioned.State{Fulu: &fulu.BeaconState{Slot: slot, Validators: make([]heze.Validator, 2)}})
	}
	if err := i.prune(); err != nil {
		t.Fatal(err)
	}
	if got := len(i.states.whole); got != maxValidatorLists || i.states.whole[head] == nil || i.States() != 22 {
		t.Errorf("%d of %d states are whole, want %d of 22 and the head's", got, i.States(), maxValidatorLists)
	}
}
