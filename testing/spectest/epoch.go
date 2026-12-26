//go:build spectests

package spectest

import (
	"bytes"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/golang/snappy"
	"gopkg.in/yaml.v3"

	"github.com/geanlabs/gean/internal/core/crypto/xmss"
	"github.com/geanlabs/gean/internal/transition/fulu"
	"github.com/geanlabs/gean/internal/transition/heze"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	fulutypes "github.com/geanlabs/gean/internal/types/fulu"
	gloastypes "github.com/geanlabs/gean/internal/types/gloas"
	hezetypes "github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
)

// processing returns the handler that runs step on a case's pre and checks the result against
// post, or that step fails where the case has no post. An epoch_processing case's pre_epoch and
// post_epoch belong to the whole epoch transition, which these handlers do not run.
func processing[S any](step func(*types.Config, *S) error) func(*testing.T, Case) {
	return func(t *testing.T, c Case) {
		config := caseConfig(t, c)
		s := readState[S](t, config, filepath.Join(c.Dir, "pre.ssz_snappy"))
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
func operation[S, T any](file string, step func(*types.Config, *S, *T) error) func(*testing.T, Case) {
	return func(t *testing.T, c Case) {
		processing(func(config *types.Config, s *S) error {
			var op T
			if err := config.SSZ().UnmarshalSSZ(&op, readSnappy(t, filepath.Join(c.Dir, file))); err != nil {
				t.Fatalf("%s: %v", file, err)
			}
			return step(config, s, &op)
		})(t, c)
	}
}

// paidOperation is signedOperation for a step that returns what it pays the proposer.
func paidOperation[T any](file string,
	step func(*types.Config, *izar.BeaconState, *T, transition.SignatureVerifier) (types.Gwei, error)) func(*testing.T, Case) {
	return signedOperation(file, func(config *types.Config, s *izar.BeaconState, op *T, verify transition.SignatureVerifier) error {
		_, err := step(config, s, op, verify)
		return err
	})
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

// hezeOperation is operation for a step of a Heze block.
func hezeOperation[T any](file string, step func(*heze.BlockProcessor, *T) error) func(*testing.T, Case) {
	return blockOperation(file, sharedOfHeze, step)
}

// gloasOperation is operation for a step of a Gloas block, which Heze's rules process.
func gloasOperation[T any](file string, step func(*heze.BlockProcessor, *T) error) func(*testing.T, Case) {
	return blockOperation(file, sharedOfGloas, step)
}

func sharedOfHeze(s *hezetypes.BeaconState) (*hezetypes.BeaconState, func()) { return s, func() {} }

func sharedOfFulu(s *fulutypes.BeaconState) (*hezetypes.BeaconState, func()) {
	shared := s.Heze()
	return shared, func() { s.SetHeze(shared) }
}

func sharedOfGloas(s *gloastypes.BeaconState) (*hezetypes.BeaconState, func()) {
	shared := s.Heze()
	return shared, func() { s.SetHeze(shared) }
}

// fuluOperation is operation for a step of a Fulu block, which Heze's rules process.
func fuluOperation[T any](file string, step func(*heze.BlockProcessor, *T) error) func(*testing.T, Case) {
	return blockOperation(file, sharedOfFulu, step)
}

// fuluProcessing is processing for a step that Heze's rules make of a Fulu state.
func fuluProcessing(step heze.EpochStep) func(*testing.T, Case) {
	return processing(func(config *types.Config, s *fulutypes.BeaconState) error {
		shared, done := sharedOfFulu(s)
		defer done()
		return step(config, shared)
	})
}

// executionPayload runs process_execution_payload, with what the execution engine says from the case's execution.yaml.
func executionPayload(t *testing.T, c Case) {
	data, err := os.ReadFile(filepath.Join(c.Dir, "execution.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var engine struct {
		Valid *bool `yaml:"execution_valid"`
	}
	if err := yaml.Unmarshal(data, &engine); err != nil || engine.Valid == nil {
		t.Fatalf("execution.yaml: %v", err)
	}
	operation("body.ssz_snappy", func(config *types.Config, s *fulutypes.BeaconState, body *fulutypes.BeaconBlockBody) error {
		if err := fulu.ProcessExecutionPayload(config, s, body); err != nil {
			return err
		}
		if !*engine.Valid {
			return errors.New("the execution engine refuses the payload")
		}
		return nil
	})(t, c)
}

// blockOperation takes what returns the state that step changes, and what to do after it.
func blockOperation[S, T any](file string, shared func(*S) (*hezetypes.BeaconState, func()),
	step func(*heze.BlockProcessor, *T) error) func(*testing.T, Case) {
	return func(t *testing.T, c Case) {
		verify := readMeta(t, c).hezeVerifier()
		operation(file, func(config *types.Config, s *S, op *T) error {
			state, done := shared(s)
			defer done()
			p, err := heze.NewBlockProcessor(config, new(heze.CommitteeCache), state, verify)
			if err != nil {
				return err
			}
			return step(p, op)
		})(t, c)
	}
}

// gloasProcessing is processing for a step that Heze's rules make of a Gloas state.
func gloasProcessing(step heze.EpochStep) func(*testing.T, Case) {
	return processing(func(config *types.Config, s *gloastypes.BeaconState) error {
		shared := s.Heze()
		defer s.SetHeze(shared)
		return step(config, shared)
	})
}

// voteOperation runs process_attestation of Gloas or Heze with the parent block's slot from the case's meta.yaml.
func voteOperation(operation func(string, func(*heze.BlockProcessor, *hezetypes.Attestation) error) func(*testing.T, Case)) func(*testing.T, Case) {
	return func(t *testing.T, c Case) {
		parentSlot := readMeta(t, c).ParentSlot
		if parentSlot == nil {
			t.Fatal("meta.yaml has no parent_slot")
		}
		operation("attestation.ssz_snappy", func(p *heze.BlockProcessor, a *hezetypes.Attestation) error {
			return p.ProcessAttestation(a, *parentSlot)
		})(t, c)
	}
}

// blockHeader runs process_block_header, which takes the root of the block's body.
func blockHeader[S, B any](block func(*B) (*hezetypes.BeaconBlock, any), shared func(*S) (*hezetypes.BeaconState, func())) func(*testing.T, Case) {
	return func(t *testing.T, c Case) {
		config := caseConfig(t, c)
		blockOperation("block.ssz_snappy", shared, func(p *heze.BlockProcessor, b *B) error {
			header, body := block(b)
			root, err := config.SSZ().HashTreeRoot(body)
			if err != nil {
				return err
			}
			return p.ProcessBlockHeader(header, root)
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
		_, err := transition.ProcessAttestation(config, s, a, *meta.ParentSlot, meta.verifier())
		return err
	})(t, c)
}

// meta is what gean reads of a case's meta.yaml.
type meta struct {
	BLSSetting  int          `yaml:"bls_setting"`
	ParentSlot  *types.Slot  `yaml:"parent_slot"`
	BlocksCount *int         `yaml:"blocks_count"`
	ForkEpoch   *types.Epoch `yaml:"fork_epoch"`
	ForkBlock   *int         `yaml:"fork_block"` // the last block before the fork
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

// signaturesIgnored is the bls_setting of a case generated without real signatures.
const signaturesIgnored = 2

// hezeVerifier is verifier for Heze's signatures.
func (m meta) hezeVerifier() heze.SignatureVerifier {
	if m.BLSSetting == signaturesIgnored {
		return func([]types.BLSPubkey, types.Root, types.BLSSignature) error { return nil }
	}
	return new(heze.Keys).Verify
}

// verifier returns xmss.Verify, or for a case generated without real signatures one that accepts
// any.
func (m meta) verifier() transition.SignatureVerifier {
	if m.BLSSetting == signaturesIgnored {
		return func(xmss.PublicKey, xmss.Message, xmss.Signature) error { return nil }
	}
	return xmss.Verify
}

// rewards returns the handler that checks the deltas of each participation flag and of the inactivity
// penalty against the case's.
func rewards[S any](flagDeltas func(*types.Config, *S, int) (rewards, penalties []types.Gwei, err error),
	inactivityDeltas func(*types.Config, *S) (rewards, penalties []types.Gwei, err error)) func(*testing.T, Case) {
	return func(t *testing.T, c Case) {
		config := caseConfig(t, c)
		s := readState[S](t, config, filepath.Join(c.Dir, "pre.ssz_snappy"))
		for _, flag := range []struct {
			file  string
			index int
		}{
			{"source_deltas.ssz_snappy", transition.TimelySourceFlagIndex},
			{"target_deltas.ssz_snappy", transition.TimelyTargetFlagIndex},
			{"head_deltas.ssz_snappy", transition.TimelyHeadFlagIndex},
		} {
			r, p, err := flagDeltas(config, s, flag.index)
			if err != nil {
				t.Fatalf("%s: %v", flag.file, err)
			}
			checkDeltas(t, config, filepath.Join(c.Dir, flag.file), r, p)
		}
		r, p, err := inactivityDeltas(config, s)
		if err != nil {
			t.Fatal(err)
		}
		checkDeltas(t, config, filepath.Join(c.Dir, "inactivity_penalty_deltas.ssz_snappy"), r, p)
	}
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

// caseConfig reads the case's config.yaml, or its preset's default config when it has none, on a network that starts with
// the case's fork. A case of a fork before Izar takes what its own config leaves out, as only later forks have it, from
// the default.
func caseConfig(t *testing.T, c Case) *types.Config {
	t.Helper()
	own, err := os.ReadFile(filepath.Join(c.Dir, "config.yaml"))
	if errors.Is(err, fs.ErrNotExist) {
		return forkConfig(t, c, caseFork(t, c), 0)
	}
	if err != nil {
		t.Fatal(err)
	}
	if c.Fork != "izar" {
		data, err := os.ReadFile(filepath.Join("configs", c.Preset+".yaml"))
		if err != nil {
			t.Fatal(err)
		}
		var values, defaults map[string]yaml.Node
		if err := errors.Join(yaml.Unmarshal(own, &values), yaml.Unmarshal(data, &defaults)); err != nil {
			t.Fatal(err)
		}
		maps.Copy(defaults, values)
		if own, err = yaml.Marshal(defaults); err != nil {
			t.Fatal(err)
		}
	}
	config, err := types.ParseConfig(own)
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
func readState[S any](t *testing.T, config *types.Config, path string) *S {
	t.Helper()
	s := new(S)
	if err := config.SSZ().UnmarshalSSZ(s, readSnappy(t, path)); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return s
}

// checkState compares s's encoding with the encoded post state, and on a mismatch decodes the post
// state to name the fields that differ.
func checkState[S any](t *testing.T, config *types.Config, s *S, want []byte) {
	t.Helper()
	got, err := config.SSZ().MarshalSSZ(s)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(got, want) {
		return
	}
	var w S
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
