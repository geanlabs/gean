package keys

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/geanlabs/gean/internal/lean/types"
	"github.com/geanlabs/gean/internal/lean/xmss"
)

func newKey(t *testing.T, seed byte) *xmss.Key {
	t.Helper()
	k, err := xmss.NewKey([32]byte{seed}, 0, 15)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func newValidators(t *testing.T) []Validator {
	return []Validator{
		{Index: 3, Attestation: newKey(t, 1), Proposal: newKey(t, 2)},
		{Index: 5, Attestation: newKey(t, 3), Proposal: newKey(t, 4)},
	}
}

func newSigner(t *testing.T, dir string) *Signer {
	t.Helper()
	s, err := NewSigner(newValidators(t), dir)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestSigner(t *testing.T) {
	s := newSigner(t, t.TempDir())
	if err := s.Prepare(4, 5); err != nil {
		t.Fatal(err)
	}
	data := &types.AttestationData{Slot: 4}
	message, err := data.HashTreeRoot()
	if err != nil {
		t.Fatal(err)
	}
	votes, err := s.Attest(data)
	if err != nil || len(votes) != 2 {
		t.Fatalf("%d votes: %v", len(votes), err)
	}
	for i, v := range votes {
		signature := xmss.Signature{Slot: 4, Message: message, Signature: v.Signature, Key: s.validators[i].Attestation.Public()}
		if v.ValidatorIndex != s.Validators()[i] || v.Data != *data || !signature.Verify() {
			t.Errorf("vote %d is wrong", i)
		}
	}

	// A vote and a block at one slot are signed by different keys.
	block := types.Root{9}
	proposal, err := s.Propose(5, 4, block)
	if err != nil {
		t.Fatal(err)
	}
	if !(&xmss.Signature{Slot: 4, Message: block, Signature: proposal, Key: s.validators[1].Proposal.Public()}).Verify() {
		t.Error("the block's signature does not verify")
	}
	if _, err := s.Propose(4, 4, block); err == nil {
		t.Error("signed for a validator without keys")
	}
	if _, err := s.Attest(&types.AttestationData{Slot: 16}); err == nil {
		t.Error("signed past a key's last slot")
	}
}

func TestSignerSignsOneMessageAtEachSlot(t *testing.T) {
	dir := t.TempDir()
	s := newSigner(t, dir)
	first, err := s.Propose(3, 7, types.Root{1})
	if err != nil {
		t.Fatal(err)
	}
	for name, s := range map[string]*Signer{"same signer": s, "restarted signer": newSigner(t, dir)} {
		if again, err := s.Propose(3, 7, types.Root{1}); err != nil || again != first {
			t.Errorf("%s: the same block again: %v", name, err)
		}
		if signature, err := s.Propose(3, 7, types.Root{2}); err == nil || signature != (types.Signature{}) {
			t.Errorf("%s: signed another block at the slot", name)
		}
		if _, err := s.Propose(3, 6, types.Root{1}); err == nil {
			t.Errorf("%s: signed at an earlier slot", name)
		}
	}
	if _, err := s.Propose(3, 8, types.Root{2}); err != nil {
		t.Error(err)
	}

	// A slot that the key does not have changes nothing.
	if _, err := s.Propose(3, 1<<40, types.Root{1}); err == nil {
		t.Error("signed at a slot that the key does not have")
	}
	if _, err := s.Propose(3, 9, types.Root{2}); err != nil {
		t.Error(err)
	}

	// A key made again from its seed, for more slots, is the same one.
	longer, err := xmss.NewKey([32]byte{2}, 0, 31)
	if err != nil {
		t.Fatal(err)
	}
	s.validators[0].Proposal = longer
	if _, err := s.Propose(3, 9, types.Root{3}); err == nil {
		t.Error("signed another block at the slot with a longer key")
	}

	// What a node reads at its start may not be on disk yet, so it saves that before it signs again.
	restarted := newSigner(t, dir)
	restarted.history.dir = filepath.Join(dir, "gone")
	if _, err := restarted.Propose(3, 9, types.Root{2}); err == nil {
		t.Error("signed what an earlier run signed without saving it")
	}

	// One key that may not sign does not stop the other.
	s.history.last[leavesOf(s.validators[0].Attestation.Public())] = signed{Slot: 10, Message: types.Root{1}}
	votes, err := s.Attest(&types.AttestationData{Slot: 10})
	if len(votes) != 1 || votes[0].ValidatorIndex != 5 || err == nil || !strings.Contains(err.Error(), "validator 3") {
		t.Errorf("%d votes: %v", len(votes), err)
	}
}

func TestSignerNeedsItsHistory(t *testing.T) {
	dir := t.TempDir()
	s := newSigner(t, dir)
	for _, history := range []string{"", "{", "null", `{"0x01":{}}`, `{"0x` + strings.Repeat("01", 16) + `":{}}`} {
		if err := os.WriteFile(filepath.Join(dir, "signed.json"), []byte(history), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := NewSigner(nil, dir); err == nil {
			t.Errorf("started with history %q", history)
		}
	}
	s.history.dir = filepath.Join(dir, "gone")
	for range 2 {
		if signature, err := s.Propose(3, 1, types.Root{1}); err == nil || signature != (types.Signature{}) {
			t.Error("signed without saving that it did")
		}
	}
}

func TestLoad(t *testing.T) {
	dir := t.TempDir()
	validators := newValidators(t)
	registry := make([]types.Validator, 6)
	for _, v := range validators {
		registry[v.Index] = types.Validator{AttestationPubkey: v.Attestation.Public(), ProposalPubkey: v.Proposal.Public(), Index: v.Index}
		for duty, k := range map[string]*xmss.Key{"attester": v.Attestation, "proposer": v.Proposal} {
			data, err := k.Encode()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%d_%s.ssz", v.Index, duty)), data, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	registry[4] = registry[3]
	registry[2] = types.Validator{AttestationPubkey: registry[3].AttestationPubkey, ProposalPubkey: registry[3].AttestationPubkey}
	if err := os.Symlink("3_attester.ssz", filepath.Join(dir, "3_same_proposer.ssz")); err != nil {
		t.Fatal(err)
	}

	load := func(entries string) ([]Validator, error) {
		path := filepath.Join(dir, "validators.yaml")
		if err := os.WriteFile(path, []byte("other: []\nnode:\n"+entries), 0o600); err != nil {
			t.Fatal(err)
		}
		return Load(path, dir, "node", registry)
	}
	entry := func(index int, file string) string {
		return fmt.Sprintf("  - {index: %d, pubkey_hex: ab, privkey_file: %s}\n", index, file)
	}

	loaded, err := load(entry(5, "5_proposer.ssz") + entry(3, "3_attester.ssz") + entry(5, dir+"/5_attester.ssz") + entry(3, "3_proposer.ssz"))
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded) != 2 || loaded[0].Index != 5 || loaded[0].Proposal.Public() != validators[1].Proposal.Public() ||
		loaded[1].Attestation.Public() != validators[0].Attestation.Public() {
		t.Errorf("loaded %v", loaded)
	}

	three := entry(3, "3_attester.ssz") + entry(3, "3_proposer.ssz")
	for name, entries := range map[string]string{
		"a key missing":               three + entry(5, "5_attester.ssz"),
		"a key twice":                 three + entry(3, "3_attester.ssz"),
		"a key of another validator":  entry(5, "3_attester.ssz"),
		"a file missing":              entry(3, "4_attester.ssz"),
		"a file for no duty":          entry(3, "3.ssz"),
		"a file for two duties":       entry(3, "proposer_attester.ssz"),
		"a file that is no key":       entry(3, "../"+filepath.Base(dir)+"/validators.yaml"),
		"a validator out of range":    entry(6, "3_attester.ssz"),
		"two validators with one key": three + entry(4, "3_attester.ssz") + entry(4, "3_proposer.ssz"),
		"one key for both duties":     entry(2, "3_attester.ssz") + entry(2, "3_same_proposer.ssz"),
		"something other than a list": "  index: 3\n",
	} {
		if _, err := load(entries); err == nil {
			t.Errorf("loaded %s", name)
		}
	}
	if _, err := Load(filepath.Join(dir, "validators.yaml"), dir, "nobody", registry); err == nil {
		t.Error("loaded the keys of a node that is not there")
	}
}
