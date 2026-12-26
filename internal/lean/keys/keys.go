// Package keys signs with the keys of a node's validators, and never signs two messages with one key
// at one slot, which would give the key away.
package keys

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"golang.org/x/sync/errgroup"
	"gopkg.in/yaml.v3"

	"github.com/geanlabs/gean/internal/lean/types"
	"github.com/geanlabs/gean/internal/lean/xmss"
)

// Validator has a key for each of its duties, as it may vote and propose at one slot.
type Validator struct {
	Index                 types.ValidatorIndex
	Attestation, Proposal *xmss.Key
}

// Load reads the keys of the validators that the file at path gives to node. Key files are relative to
// dir. Each key has to be the one that registry, the network's validators, has for it.
func Load(path, dir, node string, registry []types.Validator) ([]Validator, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var nodes map[string][]entry
	if err := yaml.Unmarshal(data, &nodes); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	entries, ok := nodes[node]
	if !ok {
		return nil, fmt.Errorf("%s has no node %q", path, node)
	}

	var validators []Validator
	places := make(map[types.ValidatorIndex]int)
	seen := make(map[leaves]bool)
	for _, e := range entries {
		if uint64(e.Index) >= uint64(len(registry)) {
			return nil, fmt.Errorf("the network has no validator %d", e.Index)
		}
		i, ok := places[e.Index]
		if !ok {
			i = len(validators)
			places[e.Index] = i
			validators = append(validators, Validator{Index: e.Index})
		}
		key, want, err := e.duty(&validators[i], &registry[e.Index])
		if err != nil {
			return nil, err
		}
		if *key != nil {
			return nil, fmt.Errorf("validator %d has two keys like %s", e.Index, e.File)
		}
		if *key, err = load(e.File, dir); err != nil {
			return nil, err
		}
		if public := (*key).Public(); public != want {
			return nil, fmt.Errorf("%s has key %x, but the network has %x for validator %d", e.File, public, want, e.Index)
		}
		if seen[leavesOf(want)] {
			return nil, fmt.Errorf("%s has a key that another duty has too", e.File)
		}
		seen[leavesOf(want)] = true
	}
	for _, v := range validators {
		if v.Attestation == nil || v.Proposal == nil {
			return nil, fmt.Errorf("validator %d does not have both of its keys", v.Index)
		}
	}
	return validators, nil
}

// entry is one key of a validator.
type entry struct {
	Index types.ValidatorIndex `yaml:"index"`
	File  string               `yaml:"privkey_file"`
}

// duty returns where e's key goes in v, and its public key in r. Only the file's name says what a key
// is for.
func (e *entry) duty(v *Validator, r *types.Validator) (**xmss.Key, types.Pubkey, error) {
	name := filepath.Base(e.File)
	attester, proposer := strings.Contains(name, "attester"), strings.Contains(name, "proposer")
	switch {
	case attester == proposer:
		return nil, types.Pubkey{}, fmt.Errorf("the name of key file %q must have attester or proposer in it", e.File)
	case attester:
		return &v.Attestation, r.AttestationPubkey, nil
	default:
		return &v.Proposal, r.ProposalPubkey, nil
	}
}

func load(file, dir string) (*xmss.Key, error) {
	if !filepath.IsAbs(file) {
		file = filepath.Join(dir, file)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	key, err := xmss.DecodeKey(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	return key, nil
}

// Signer signs with the keys of validators. It is safe for concurrent use.
type Signer struct {
	validators []Validator
	history    *history
}

// NewSigner returns a signer that keeps what it has signed in dataDir, which no other may use.
func NewSigner(validators []Validator, dataDir string) (*Signer, error) {
	h, err := openHistory(dataDir)
	if err != nil {
		return nil, fmt.Errorf("history of signatures: %w", err)
	}
	return &Signer{validators: validators, history: h}, nil
}

func (s *Signer) Validators() []types.ValidatorIndex {
	indices := make([]types.ValidatorIndex, len(s.validators))
	for i := range s.validators {
		indices[i] = s.validators[i].Index
	}
	return indices
}

// Has reports whether the signer has the keys of a validator.
func (s *Signer) Has(index types.ValidatorIndex) bool { return s.find(index) != nil }

// Attest signs data for every validator. A validator that cannot sign is left out, and the error says why.
func (s *Signer) Attest(data *types.AttestationData) ([]types.SignedAttestation, error) {
	message, err := data.HashTreeRoot()
	if err != nil {
		return nil, err
	}
	keys := make([]*xmss.Key, len(s.validators))
	for i := range s.validators {
		keys[i] = s.validators[i].Attestation
	}
	signatures, errs := s.sign(keys, data.Slot, message)
	var signed []types.SignedAttestation
	for i, v := range s.validators {
		if errs[i] != nil {
			errs[i] = fmt.Errorf("validator %d: %w", v.Index, errs[i])
			continue
		}
		signed = append(signed, types.SignedAttestation{ValidatorIndex: v.Index, Data: *data, Signature: signatures[i]})
	}
	return signed, errors.Join(errs...)
}

// Propose signs the root of the block that proposer has at slot.
func (s *Signer) Propose(proposer types.ValidatorIndex, slot types.Slot, block types.Root) (types.Signature, error) {
	v := s.find(proposer)
	if v == nil {
		return types.Signature{}, fmt.Errorf("no keys for validator %d", proposer)
	}
	signatures, errs := s.sign([]*xmss.Key{v.Proposal}, slot, block)
	return signatures[0], errs[0]
}

// Prepare makes signing at slot fast: for all validators to vote, and for proposer, if it is one of
// them, to propose. It slows down what is still to be signed at an earlier slot.
func (s *Signer) Prepare(slot types.Slot, proposer types.ValidatorIndex) error {
	var group errgroup.Group
	group.SetLimit(runtime.GOMAXPROCS(0))
	for i := range s.validators {
		group.Go(func() error { return s.validators[i].Attestation.Prepare(slot) })
	}
	if v := s.find(proposer); v != nil {
		group.Go(func() error { return v.Proposal.Prepare(slot) })
	}
	return group.Wait()
}

func (s *Signer) find(index types.ValidatorIndex) *Validator {
	for i := range s.validators {
		if s.validators[i].Index == index {
			return &s.validators[i]
		}
	}
	return nil
}

func (s *Signer) sign(keys []*xmss.Key, slot types.Slot, message types.Root) ([]types.Signature, []error) {
	signatures := make([]types.Signature, len(keys))
	errs := s.history.add(keys, slot, message)
	var group errgroup.Group
	group.SetLimit(runtime.GOMAXPROCS(0))
	for i, key := range keys {
		if errs[i] == nil {
			group.Go(func() error {
				signatures[i], errs[i] = key.Sign(slot, message)
				return nil
			})
		}
	}
	_ = group.Wait()
	return signatures, errs
}
