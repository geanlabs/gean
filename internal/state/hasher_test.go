package state

import (
	"math/rand/v2"
	"os"
	"reflect"
	"testing"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/fulu"
	"github.com/geanlabs/gean/internal/types/gloas"
	"github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
)

func minimalConfig(tb testing.TB) *types.Config {
	tb.Helper()
	data, err := os.ReadFile("../../testing/spectest/configs/minimal.yaml")
	if err != nil {
		tb.Fatal(err)
	}
	c, err := types.ParseConfig(data)
	if err != nil {
		tb.Fatal(err)
	}
	return c
}

// emptyState returns a state with its large vectors at their length.
func emptyState(c *types.Config) *izar.BeaconState {
	return &izar.BeaconState{
		BlockRoots:  make([]types.Root, c.SlotsPerHistoricalRoot),
		StateRoots:  make([]types.Root, c.SlotsPerHistoricalRoot),
		RandaoMixes: make([][32]byte, c.EpochsPerHistoricalVector),
		Slashings:   make([]types.Gwei, c.EpochsPerSlashingsVector),
	}
}

// One hasher follows a state through random edits, each list growing and shrinking across the
// progressive tree's part boundaries, and must agree with hashing the state afresh.
func TestHasherMatchesFullHash(t *testing.T) {
	c := minimalConfig(t)
	rng := rand.New(rand.NewPCG(1, 2))
	h := NewHasher(c)
	s := emptyState(c)
	check := func(step int) {
		t.Helper()
		want, err := c.SSZ().HashTreeRoot(s)
		if err != nil {
			t.Fatal(err)
		}
		got, err := h.Root(s)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("step %d: root %x, want %x", step, got, want)
		}
	}
	check(-1)
	lengths := []int{0, 1, 2, 4, 5, 6, 20, 21, 22, 85, 86, 160, 161, 700}
	for step := range 200 {
		s.Slot++
		s.BlockRoots[rng.IntN(len(s.BlockRoots))][0]++
		s.RandaoMixes[rng.IntN(len(s.RandaoMixes))][31]++
		s.Slashings[rng.IntN(len(s.Slashings))]++
		edit(rng, &s.Validators, lengths, func(v *izar.Validator) { v.EffectiveBalance++ })
		edit(rng, &s.Balances, lengths, func(v *types.Gwei) { *v++ })
		edit(rng, &s.InactivityScores, lengths, func(v *uint64) { *v++ })
		edit(rng, &s.PreviousEpochParticipation, lengths, func(v *types.ParticipationFlags) { *v++ })
		edit(rng, &s.CurrentEpochParticipation, lengths, func(v *types.ParticipationFlags) { *v++ })
		edit(rng, &s.Builders, lengths, func(v *izar.Builder) { v.Balance++ })
		edit(rng, &s.PendingDeposits, lengths[:8], func(v *izar.PendingDeposit) { v.Amount++ })
		edit(rng, &s.PendingConsolidations, lengths, func(v *izar.PendingConsolidation) { v.SourceIndex++ })
		check(step)
	}
}

// A state with a vector of the wrong length is refused, and leaves the next root right.
func TestHasherRefusesWrongVectorLength(t *testing.T) {
	c := minimalConfig(t)
	h := NewHasher(c)
	long := emptyState(c)
	long.Slashings = append(long.Slashings, 1)
	for _, s := range []*izar.BeaconState{{}, long} {
		if _, err := h.Root(s); err == nil {
			t.Error("hashed a state with a vector of the wrong length")
		}
	}
	s := emptyState(c)
	want, err := c.SSZ().HashTreeRoot(s)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := h.Root(s); err != nil || got != want {
		t.Errorf("root %x, %v, want %x", got, err, want)
	}
}

// edit changes a few elements of a list, and sometimes its length.
func edit[T any](rng *rand.Rand, list *[]T, lengths []int, change func(*T)) {
	if rng.IntN(4) == 0 {
		n := lengths[rng.IntN(len(lengths))]
		*list = append((*list)[:min(n, len(*list)):min(n, len(*list))], make([]T, max(0, n-len(*list)))...)
	}
	for range min(len(*list), 3) {
		change(&(*list)[rng.IntN(len(*list))])
	}
}

// A hasher that misses a field would still agree on states that leave it zero, so this sets every
// field in turn.
func TestHasherReadsEveryField(t *testing.T) {
	c := minimalConfig(t)
	t.Run("izar", func(t *testing.T) {
		readsEveryField(t, c, NewHasher(c), func() *izar.BeaconState { return emptyState(c) })
	})
	t.Run("heze", func(t *testing.T) {
		readsEveryField(t, c, NewHezeHasher(c), func() *heze.BeaconState {
			s := emptyState(c)
			return &heze.BeaconState{BlockRoots: s.BlockRoots, StateRoots: s.StateRoots, RandaoMixes: s.RandaoMixes, Slashings: s.Slashings}
		})
	})
	t.Run("gloas", func(t *testing.T) {
		readsEveryField(t, c, NewGloasHasher(c), func() *gloas.BeaconState {
			s := emptyState(c)
			return &gloas.BeaconState{BlockRoots: s.BlockRoots, StateRoots: s.StateRoots, RandaoMixes: s.RandaoMixes, Slashings: s.Slashings}
		})
	})
	t.Run("fulu", func(t *testing.T) {
		readsEveryField(t, c, NewFuluHasher(c), func() *fulu.BeaconState {
			s := emptyState(c)
			return &fulu.BeaconState{BlockRoots: s.BlockRoots, StateRoots: s.StateRoots, RandaoMixes: s.RandaoMixes, Slashings: s.Slashings}
		})
	})
}

// A list with more changes than one goroutine hashes.
func TestHasherOfManyChanges(t *testing.T) {
	c := minimalConfig(t)
	h := NewHasher(c)
	s := emptyState(c)
	s.Validators = make([]izar.Validator, 2*chunksPerTask+100)
	for _, step := range []int{1, 3} {
		for i := 0; i < len(s.Validators); i += step {
			s.Validators[i].EffectiveBalance = types.Gwei(i + step)
		}
		want, err := c.SSZ().HashTreeRoot(s)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := h.Root(s); err != nil || got != want {
			t.Errorf("every %d changed: root %x, %v, want %x", step, got, err, want)
		}
	}
}

// The hashers of all forks share trees, and still give the root of whatever state comes next.
func TestHashersShareTrees(t *testing.T) {
	c := minimalConfig(t)
	hashers := NewHashers(c)
	for step := range 40 {
		s := emptyState(c)
		s.Slot = types.Slot(step)
		s.StateRoots[step%7][0] = byte(step)
		s.Balances = make([]types.Gwei, 3+step%5)
		s.Balances[2] = types.Gwei(step)
		var got types.Root
		var err error
		var container any
		switch validators := make([]heze.Validator, 3+step%5); step % 4 {
		case 0:
			g := &gloas.BeaconState{BlockRoots: s.BlockRoots, StateRoots: s.StateRoots, RandaoMixes: s.RandaoMixes, Slashings: s.Slashings}
			g.Balances, g.Validators = s.Balances, validators
			container = g
			got, err = hashers.Gloas.Root(g)
		case 1:
			validators[1].EffectiveBalance = types.Gwei(step)
			h := &heze.BeaconState{BlockRoots: s.BlockRoots, StateRoots: s.StateRoots, RandaoMixes: s.RandaoMixes, Slashings: s.Slashings}
			h.Balances, h.Validators = s.Balances, validators
			container = h
			got, err = hashers.Heze.Root(h)
		case 2:
			f := &fulu.BeaconState{BlockRoots: s.BlockRoots, StateRoots: s.StateRoots, RandaoMixes: s.RandaoMixes, Slashings: s.Slashings}
			f.Balances, f.Validators = s.Balances, validators
			container = f
			got, err = hashers.Fulu.Root(f)
		default:
			s.Validators = make([]izar.Validator, 3+step%5)
			container = s
			got, err = hashers.Izar.Root(s)
		}
		if err != nil {
			t.Fatal(err)
		}
		if want, err := c.SSZ().HashTreeRoot(container); err != nil || got != want {
			t.Fatalf("step %d: root %x, want %x (%v)", step, got, want, err)
		}
	}
	shared := &trees{differs: map[treeKey]any{}}
	newGloasHasher(c, shared)
	before := len(shared.differs)
	// Heze adds the tree of its registrations only.
	if newHezeHasher(c, shared); len(shared.differs) != before+1 {
		t.Errorf("Heze has %d trees that Gloas lacks, want 1", len(shared.differs)-before)
	}
}

func readsEveryField[S any](t *testing.T, c *types.Config, h *hasher[S], empty func() *S) {
	state := reflect.TypeFor[S]()
	for i := range state.NumField() {
		s := empty()
		fill(reflect.ValueOf(s).Elem().Field(i))
		want, err := c.SSZ().HashTreeRoot(s)
		if err != nil {
			t.Fatalf("%s: %v", state.Field(i).Name, err)
		}
		got, err := h.Root(s)
		if err != nil {
			t.Fatalf("%s: %v", state.Field(i).Name, err)
		}
		if got != want {
			t.Errorf("%s: root %x, want %x", state.Field(i).Name, got, want)
		}
	}
}

// fill sets the first number or byte it finds in v to 1, giving an empty slice one element.
func fill(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		v.SetUint(1)
		return true
	case reflect.Slice:
		if v.Len() == 0 {
			v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		}
		return fill(v.Index(0))
	case reflect.Array:
		return fill(v.Index(0))
	case reflect.Struct:
		for i := range v.NumField() {
			if fill(v.Field(i)) {
				return true
			}
		}
	}
	return false
}
