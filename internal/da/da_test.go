package da

import (
	"os"
	"reflect"
	"slices"
	"testing"

	kzg "github.com/crate-crypto/go-eth-kzg"

	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/internal/types/versioned"
)

func testConfig(t *testing.T) *types.Config {
	t.Helper()
	data, err := os.ReadFile("../../testing/spectest/configs/minimal.yaml")
	if err != nil {
		t.Fatal(err)
	}
	c, err := types.ParseConfig(data)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// testBlobs returns two blobs with their commitments and cell proofs.
func testBlobs(t *testing.T) (blobs [][]byte, commitments []types.KZGCommitment, proofs []types.KZGProof) {
	t.Helper()
	context, err := setup()
	if err != nil {
		t.Fatal(err)
	}
	for seed := range byte(2) {
		var blob kzg.Blob
		for i := 31; i < len(blob); i += 32 {
			blob[i] = byte(i/32) + seed
		}
		commitment, err := context.BlobToKZGCommitment(&blob, 0)
		if err != nil {
			t.Fatal(err)
		}
		_, cellProofs, err := context.ComputeCellsAndKZGProofs(&blob, 0)
		if err != nil {
			t.Fatal(err)
		}
		blobs = append(blobs, blob[:])
		commitments = append(commitments, types.KZGCommitment(commitment))
		proofs = append(proofs, convert[types.KZGProof](cellProofs[:])...)
	}
	return blobs, commitments, proofs
}

func TestSidecars(t *testing.T) {
	blobs, commitments, proofs := testBlobs(t)
	sidecars, err := Sidecars(7, types.Root{1}, blobs, proofs)
	if err != nil {
		t.Fatal(err)
	}
	for _, column := range []int{0, 63, 127} {
		sidecar := sidecars[column]
		if err := CheckSidecar(sidecar, commitments); err != nil {
			t.Fatal(err)
		}
		if err := VerifySidecar(sidecar, commitments); err != nil {
			t.Errorf("column %d: %v", column, err)
		}
	}
	// The odd columns alone give back every column.
	var half []*izar.DataColumnSidecar
	for column := 1; column < NumberOfColumns; column += 2 {
		half = append(half, sidecars[column])
	}
	recovered, err := Recover(half)
	if err != nil || !reflect.DeepEqual(recovered, sidecars) {
		t.Errorf("recovered other columns, err %v", err)
	}
	if _, err := Recover(half[1:]); err == nil {
		t.Error("recovered from fewer than half the columns")
	}

	// A cell of another column, blob or commitment does not verify.
	moved := *sidecars[3]
	moved.Index = 4
	if VerifySidecar(&moved, commitments) == nil {
		t.Error("a column verified under another index")
	}
	if VerifySidecar(sidecars[3], []types.KZGCommitment{commitments[1], commitments[0]}) == nil {
		t.Error("a column verified against swapped commitments")
	}
	if _, err := Sidecars(7, types.Root{1}, blobs, proofs[1:]); err == nil {
		t.Error("took blobs that lack a proof")
	}
}

func TestCheckSidecar(t *testing.T) {
	sidecar := func(index types.ColumnIndex, cells, proofs int) *izar.DataColumnSidecar {
		return &izar.DataColumnSidecar{Index: index, Column: make([]izar.Cell, cells), KZGProofs: make([]types.KZGProof, proofs)}
	}
	for name, tt := range map[string]struct {
		sidecar     *izar.DataColumnSidecar
		commitments int
		ok          bool
	}{
		"good":                 {sidecar(127, 2, 2), 2, true},
		"index out of range":   {sidecar(128, 2, 2), 2, false},
		"no cells":             {sidecar(0, 0, 0), 0, false},
		"too few cells":        {sidecar(0, 1, 1), 2, false},
		"fewer proofs":         {sidecar(0, 2, 1), 2, false},
		"more proofs":          {sidecar(0, 2, 3), 2, false},
		"block without a blob": {sidecar(0, 1, 1), 0, false},
	} {
		if err := CheckSidecar(tt.sidecar, make([]types.KZGCommitment, tt.commitments)); (err == nil) != tt.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestTracker(t *testing.T) {
	block := types.Root{1}
	tracker := NewTracker()
	if got := tracker.Missing(block, []types.ColumnIndex{3, 9}); !slices.Equal(got, []types.ColumnIndex{3, 9}) {
		t.Fatalf("missing %v of an unknown block", got)
	}
	add := func(column types.ColumnIndex) bool {
		return tracker.Add(&izar.DataColumnSidecar{Index: column, Slot: 5, BeaconBlockRoot: block})
	}
	if !add(9) || add(9) {
		t.Error("a column is new once")
	}
	if got := tracker.Missing(block, []types.ColumnIndex{3, 9}); !slices.Equal(got, []types.ColumnIndex{3}) {
		t.Errorf("missing %v, want 3", got)
	}
	add(3)
	if got := tracker.Missing(block, []types.ColumnIndex{3, 9}); len(got) != 0 {
		t.Errorf("missing %v, want none", got)
	}
	for column := range types.ColumnIndex(NumberOfColumns) {
		held := len(tracker.Held(block))
		if want := held >= 64 && held < 128; tracker.Recoverable(block) != want {
			t.Errorf("with %d columns, recoverable is %t", held, !want)
		}
		add(column)
	}
	if tracker.Recoverable(block) {
		t.Error("a whole block has nothing to recover")
	}
	from := func(first types.Slot) func(types.Root, types.Slot) bool {
		return func(_ types.Root, slot types.Slot) bool { return slot >= first }
	}
	if tracker.Prune(from(5)); tracker.Held(block) == nil {
		t.Error("dropped a block of the slot kept from")
	}
	if tracker.Prune(from(6)); tracker.Held(block) != nil {
		t.Error("kept a block before the slot")
	}
}

func TestSampledColumns(t *testing.T) {
	c := testConfig(t)
	for _, tt := range []struct{ custody, want uint64 }{{4, 8}, {20, 20}, {128, 128}} {
		columns, err := SampledColumns(c, [32]byte{1}, tt.custody)
		if err != nil || uint64(len(columns)) != tt.want || !slices.IsSorted(columns) {
			t.Errorf("custody of %d groups samples %v, %v, want %d columns", tt.custody, columns, err, tt.want)
		}
	}
	if _, err := SampledColumns(c, [32]byte{1}, 129); err == nil {
		t.Error("took more custody groups than there are")
	}
}

func TestValidatorsCustodyRequirement(t *testing.T) {
	c := testConfig(t)
	s := &izar.BeaconState{Validators: make([]izar.Validator, 200)}
	var all []types.ValidatorIndex
	for i := range s.Validators {
		s.Validators[i].EffectiveBalance = c.BalancePerAdditionalCustodyGroup
		all = append(all, types.ValidatorIndex(i))
	}
	for _, tt := range []struct {
		indices []types.ValidatorIndex
		want    uint64
	}{{all[:1], 8}, {all[:9], 9}, {all, 128}, {[]types.ValidatorIndex{500}, 8}} {
		if got := ValidatorsCustodyRequirement(c, &versioned.State{Izar: s}, tt.indices); got != tt.want {
			t.Errorf("%d validators need %d groups, want %d", len(tt.indices), got, tt.want)
		}
	}
}
