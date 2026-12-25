//go:build spectests

package spectest

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/golang/snappy"
	"gopkg.in/yaml.v3"

	"github.com/geanlabs/gean/internal/core/crypto/xmss"
	"github.com/geanlabs/gean/internal/state"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
)

// processing returns the handler that runs step on a case's pre and checks the result against
// post, or that step fails where the case has no post. An epoch_processing case's pre_epoch and
// post_epoch belong to the whole epoch transition, which these handlers do not run.
func processing(step func(*types.Config, *izar.BeaconState) error) func(*testing.T, Case) {
	return func(t *testing.T, c Case) {
		config := caseConfig(t, c)
		s := readState(t, config, filepath.Join(c.Dir, "pre.ssz_snappy"))
		post := filepath.Join(c.Dir, "post.ssz_snappy")
		err := step(config, s)
		if _, statErr := os.Stat(post); errors.Is(statErr, fs.ErrNotExist) {
			if err == nil {
				t.Fatal("step succeeded, want an error")
			}
			return
		}
		if err != nil {
			t.Fatalf("step: %v", err)
		}
		checkState(t, config, s, readSnappy(t, post))
	}
}

// operation returns the handler that decodes a case's operation from file and runs step with it,
// as processing does.
func operation[T any](file string, step func(*types.Config, *izar.BeaconState, *T) error) func(*testing.T, Case) {
	return func(t *testing.T, c Case) {
		processing(func(config *types.Config, s *izar.BeaconState) error {
			var op T
			if err := config.SSZ().UnmarshalSSZ(&op, readSnappy(t, filepath.Join(c.Dir, file))); err != nil {
				t.Fatalf("%s: %v", file, err)
			}
			return step(config, s, &op)
		})(t, c)
	}
}

// signedOperation is operation for a step that verifies signatures.
func signedOperation[T any](file string,
	step func(*types.Config, *izar.BeaconState, *T, transition.SignatureVerifier) error) func(*testing.T, Case) {
	return func(t *testing.T, c Case) {
		verify := readMeta(t, c).verifier()
		operation(file, func(config *types.Config, s *izar.BeaconState, op *T) error {
			return step(config, s, op, verify)
		})(t, c)
	}
}

// attestation runs process_attestation with the parent block's slot from the case's meta.yaml.
func attestation(t *testing.T, c Case) {
	meta := readMeta(t, c)
	if meta.ParentSlot == nil {
		t.Fatal("meta.yaml has no parent_slot")
	}
	operation("attestation.ssz_snappy", func(config *types.Config, s *izar.BeaconState, a *izar.Attestation) error {
		return transition.ProcessAttestation(config, s, a, *meta.ParentSlot, meta.verifier())
	})(t, c)
}

// blocks applies the case's blocks in turn.
func blocks(t *testing.T, c Case) {
	meta := readMeta(t, c)
	if meta.BlocksCount == nil {
		t.Fatal("meta.yaml has no blocks_count")
	}
	processing(func(config *types.Config, s *izar.BeaconState) error {
		hasher := state.NewHasher(config)
		for i := range *meta.BlocksCount {
			var block izar.SignedBeaconBlock
			encoded := readSnappy(t, filepath.Join(c.Dir, fmt.Sprintf("blocks_%d.ssz_snappy", i)))
			// A block over one of its lists' limits is invalid because it does not decode.
			if err := config.SSZ().UnmarshalSSZ(&block, encoded); err != nil {
				return fmt.Errorf("block %d: %w", i, err)
			}
			if err := transition.StateTransition(config, hasher, s, &block, meta.verifier()); err != nil {
				return fmt.Errorf("block %d: %w", i, err)
			}
		}
		return nil
	})(t, c)
}

// slots advances the state by the number of slots in the case's slots.yaml.
func slots(t *testing.T, c Case) {
	data, err := os.ReadFile(filepath.Join(c.Dir, "slots.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var count types.Slot
	if err := yaml.Unmarshal(data, &count); err != nil {
		t.Fatalf("slots.yaml: %v", err)
	}
	processing(func(config *types.Config, s *izar.BeaconState) error {
		return transition.ProcessSlots(config, state.NewHasher(config), s, s.Slot+count)
	})(t, c)
}

// meta is what gean reads of a case's meta.yaml.
type meta struct {
	BLSSetting  int         `yaml:"bls_setting"`
	ParentSlot  *types.Slot `yaml:"parent_slot"`
	BlocksCount *int        `yaml:"blocks_count"`
}

// readMeta reads the case's meta.yaml, which a case with nothing to say leaves out.
func readMeta(t *testing.T, c Case) meta {
	t.Helper()
	var m meta
	data, err := os.ReadFile(filepath.Join(c.Dir, "meta.yaml"))
	if errors.Is(err, fs.ErrNotExist) {
		return m
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(data, &m); err != nil {
		t.Fatalf("meta.yaml: %v", err)
	}
	return m
}

// verifier returns xmss.Verify, or for a case generated without real signatures one that accepts
// any.
func (m meta) verifier() transition.SignatureVerifier {
	const signaturesIgnored = 2
	if m.BLSSetting == signaturesIgnored {
		return func(xmss.PublicKey, xmss.Message, xmss.Signature) error { return nil }
	}
	return xmss.Verify
}

// rewards checks the deltas of each participation flag and of the inactivity penalty against the
// case's.
func rewards(t *testing.T, c Case) {
	config := caseConfig(t, c)
	s := readState(t, config, filepath.Join(c.Dir, "pre.ssz_snappy"))
	for _, flag := range []struct {
		file  string
		index int
	}{
		{"source_deltas.ssz_snappy", transition.TimelySourceFlagIndex},
		{"target_deltas.ssz_snappy", transition.TimelyTargetFlagIndex},
		{"head_deltas.ssz_snappy", transition.TimelyHeadFlagIndex},
	} {
		r, p, err := transition.GetFlagIndexDeltas(config, s, flag.index)
		if err != nil {
			t.Fatalf("%s: %v", flag.file, err)
		}
		checkDeltas(t, config, filepath.Join(c.Dir, flag.file), r, p)
	}
	r, p, err := transition.GetInactivityPenaltyDeltas(config, s)
	if err != nil {
		t.Fatal(err)
	}
	checkDeltas(t, config, filepath.Join(c.Dir, "inactivity_penalty_deltas.ssz_snappy"), r, p)
}

// deltas is the Deltas container of the spec's test helpers, which holds progressive lists.
type deltas struct {
	Rewards   []types.Gwei `ssz-type:"progressive-list"`
	Penalties []types.Gwei `ssz-type:"progressive-list"`
}

func checkDeltas(t *testing.T, config *types.Config, path string, rewards, penalties []types.Gwei) {
	t.Helper()
	var want deltas
	if err := config.SSZ().UnmarshalSSZ(&want, readSnappy(t, path)); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	if !slices.Equal(rewards, want.Rewards) || !slices.Equal(penalties, want.Penalties) {
		t.Errorf("%s: deltas differ\n got rewards %v penalties %v\nwant rewards %v penalties %v",
			filepath.Base(path), rewards, penalties, want.Rewards, want.Penalties)
	}
}

// caseConfig reads the case's config.yaml, or its preset's default config when it has none.
func caseConfig(t *testing.T, c Case) *types.Config {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(c.Dir, "config.yaml"))
	if errors.Is(err, fs.ErrNotExist) {
		data, err = os.ReadFile(filepath.Join("configs", c.Preset+".yaml"))
	}
	if err != nil {
		t.Fatal(err)
	}
	config, err := types.ParseConfig(data)
	if err != nil {
		t.Fatal(err)
	}
	return config
}

func readSnappy(t *testing.T, path string) []byte {
	t.Helper()
	compressed, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data, err := snappy.Decode(nil, compressed)
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return data
}

// readState decodes a state directly, as some cases set a fork version state.Decode refuses.
func readState(t *testing.T, config *types.Config, path string) *izar.BeaconState {
	t.Helper()
	s := &izar.BeaconState{}
	if err := config.SSZ().UnmarshalSSZ(s, readSnappy(t, path)); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return s
}

// checkState compares s's encoding with the encoded post state, and on a mismatch decodes the post
// state to name the fields that differ.
func checkState(t *testing.T, config *types.Config, s *izar.BeaconState, want []byte) {
	t.Helper()
	got, err := config.SSZ().MarshalSSZ(s)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(got, want) {
		return
	}
	var w izar.BeaconState
	if err := config.SSZ().UnmarshalSSZ(&w, want); err != nil {
		t.Fatalf("post state differs, and does not decode: %v", err)
	}
	g, wv := reflect.ValueOf(s).Elem(), reflect.ValueOf(&w).Elem()
	var fields []string
	for i := range g.NumField() {
		if !reflect.DeepEqual(g.Field(i).Interface(), wv.Field(i).Interface()) {
			fields = append(fields, g.Type().Field(i).Name)
		}
	}
	t.Errorf("post state differs: %s", strings.Join(fields, ", "))
}
