package signer

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/geanlabs/gean/internal/core/crypto/bls"
	"github.com/geanlabs/gean/internal/crypto/keys"
	"github.com/geanlabs/gean/internal/transition/heze"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/fulu"
	"github.com/geanlabs/gean/internal/types/gloas"
	hezetypes "github.com/geanlabs/gean/internal/types/heze"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/testing/testchain"
)

// blsConfig is of a chain that gets to Heze in epoch 1, and to Izar in epoch 1000.
func blsConfig(t *testing.T) *types.Config {
	t.Helper()
	config, err := types.ParseConfig(testchain.BLSConfigYAML(t, 1, 1000))
	if err != nil {
		t.Fatal(err)
	}
	return config
}

func newBLSKey(t *testing.T, number byte) *keys.BLSKey {
	t.Helper()
	secret, err := bls.ParseSecretKey([32]byte{31: number})
	if err != nil {
		t.Fatal(err)
	}
	return &keys.BLSKey{PublicKey: secret.PublicKey(), Secret: secret}
}

func openBLS(t *testing.T, dir string, isNew bool, k ...*keys.BLSKey) *Signer {
	t.Helper()
	s, err := New(Options{Config: blsConfig(t), Dir: dir, GenesisValidatorsRoot: chainRoot, BLSKeys: k, NewKeys: isNew})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return s
}

func blockOf(c *types.Config, slot types.Slot) *hezetypes.BeaconBlock {
	return &hezetypes.BeaconBlock{Slot: slot, Body: hezetypes.BeaconBlockBody{SyncAggregate: heze.NoSyncAggregate(c)}}
}

func mustSignBLS(t *testing.T, s *Signer, k *keys.BLSKey, object any) {
	t.Helper()
	result := s.SignBLS(BLSRequest{k.PublicKey, object})[0]
	if result.Err != nil {
		t.Fatalf("%T: %v", object, result.Err)
	}
	message, err := heze.SigningRoot(s.config, chainRoot, object)
	if err != nil {
		t.Fatal(err)
	}
	if err := new(heze.Keys).Verify([]types.BLSPubkey{k.PublicKey}, message, result.Signature); err != nil {
		t.Errorf("%T: %v", object, err)
	}
}

// What a validator signs is what the chain verifies.
func TestBLSSigningRoot(t *testing.T) {
	chain := testchain.NewBLS(t, 1, 1000)
	c, s := chain.Config, chain.State.AsHeze()
	var verified []types.Root
	capture := func(_ []types.BLSPubkey, message types.Root, _ types.BLSSignature) error {
		verified = append(verified, message)
		return nil
	}
	data := izar.AttestationData{Slot: 3}
	aggregate := &hezetypes.SignedAggregateAndProof{Message: hezetypes.AggregateAndProof{
		Aggregate: hezetypes.Attestation{Data: data, AggregationBits: []byte{1}, CommitteeBits: make([]byte, 1)},
	}}
	message := &hezetypes.SyncCommitteeMessage{Slot: 3, BeaconBlockRoot: types.Root{4}, ValidatorIndex: 5}
	contribution := &hezetypes.SignedContributionAndProof{Message: hezetypes.ContributionAndProof{Contribution: hezetypes.SyncCommitteeContribution{
		Slot: 3, BeaconBlockRoot: message.BeaconBlockRoot, SubcommitteeIndex: 2, AggregationBits: []byte{1},
	}}}
	preferences := &hezetypes.SignedProposerPreferences{Message: izar.ProposerPreferences{ProposalSlot: 9}}
	payloadVote := &hezetypes.PayloadAttestationMessage{Data: *vote(3)}
	for _, tt := range []struct {
		name    string
		objects []any
		verify  func() error
	}{
		{"attestation", []any{&data}, func() error {
			return heze.VerifyIndexedAttestation(c, s, &hezetypes.IndexedAttestation{AttestingIndices: []types.ValidatorIndex{1}, Data: data}, capture)
		}},
		{"aggregate", []any{data.Slot, &aggregate.Message}, func() error { return heze.VerifyAggregator(c, s, aggregate, &aggregate.Message, capture) }},
		{"payload vote", []any{&payloadVote.Data}, func() error { return heze.VerifyPayloadAttestationMessage(c, s, payloadVote, capture) }},
		{"sync message", []any{message}, func() error { return heze.VerifySyncCommitteeMessage(c, s, message, capture) }},
		{"contribution", []any{&heze.SyncAggregatorSelection{Slot: 3, SubcommitteeIndex: 2}, &contribution.Message, message}, func() error {
			return heze.VerifyContributionAndProof(c, s, contribution, capture)
		}},
		{"preferences", []any{&preferences.Message}, func() error { return heze.VerifyProposerPreferencesSignature(c, s, preferences, capture) }},
	} {
		verified = nil
		if err := tt.verify(); err != nil {
			t.Errorf("%s: %v", tt.name, err)
		}
		var signed []types.Root
		for _, object := range tt.objects {
			root, err := heze.SigningRoot(c, s.GenesisValidatorsRoot, object)
			if err != nil {
				t.Errorf("%s: %v", tt.name, err)
			}
			signed = append(signed, root)
		}
		if !slices.Equal(signed, verified) {
			t.Errorf("%s: signs %x, want %x", tt.name, signed, verified)
		}
	}
}

// The chain of the tests signs these on its own, and the state transition verifies them.
func TestBLSProposerSigningRoot(t *testing.T) {
	chain := testchain.NewBLS(t, 1, 1000)
	root, key := chain.State.GenesisValidatorsRoot(), chain.State.Gloas.Validators[3].Pubkey
	perEpoch := types.Slot(chain.Config.SlotsPerEpoch)
	block := blockOf(chain.Config, perEpoch)
	envelope := &izar.ExecutionPayloadEnvelope{Payload: izar.ExecutionPayload{SlotNumber: uint64(perEpoch)}}
	older := gloas.NewBeaconBlock(blockOf(chain.Config, perEpoch-1), gloas.Eth1Data{})
	oldest := fulu.NewBeaconBlock(blockOf(chain.Config, perEpoch-1), gloas.Eth1Data{}, &izar.ExecutionPayload{}, &izar.ExecutionRequests{}, nil)
	aggregate := &fulu.AggregateAndProof{Aggregate: fulu.Attestation{AggregationBits: []byte{1}, CommitteeBits: make([]byte, 1)}}
	aggregate.Aggregate.Data.Slot = perEpoch
	epoch := types.Epoch(1)
	for _, tt := range []struct {
		object, signed any
		domain         byte
		epoch          types.Epoch
	}{
		{oldest, oldest, 0, 0}, {aggregate, aggregate, 6, 1},
		{older, older, 0, 0}, {block, block, 0, 1}, {epoch, &epoch, 2, 1}, {envelope, envelope, 0x0b, 1},
		{gloas.NewExecutionPayloadEnvelope(envelope), gloas.NewExecutionPayloadEnvelope(envelope), 0x0b, 1},
	} {
		message, err := heze.SigningRoot(chain.Config, root, tt.object)
		if err != nil {
			t.Fatal(err)
		}
		if err := new(heze.Keys).Verify([]types.BLSPubkey{key}, message, chain.Sign(3, tt.signed, [4]byte{tt.domain}, tt.epoch)); err != nil {
			t.Errorf("%T: %v", tt.object, err)
		}
	}
}

func TestSignBLSRefusesSlashable(t *testing.T) {
	config := blsConfig(t)
	block := func(slot types.Slot) *hezetypes.BeaconBlock { return blockOf(config, slot) }
	older := func(slot types.Slot) *gloas.BeaconBlock { return gloas.NewBeaconBlock(block(slot), gloas.Eth1Data{}) }
	oldest := func(slot types.Slot) *fulu.BeaconBlock {
		return fulu.NewBeaconBlock(block(slot), gloas.Eth1Data{}, &izar.ExecutionPayload{}, &izar.ExecutionRequests{}, nil)
	}
	for _, tt := range []struct {
		name   string
		signed []any
		object any
		want   bool
	}{
		{"attestation at genesis", nil, attestation(0, 0), true},
		{"next epoch", []any{attestation(2, 3)}, attestation(2, 4), true},
		{"double vote", []any{attestation(2, 3)}, attestation(2, 3), false},
		{"surrounding vote", []any{attestation(2, 3)}, attestation(1, 4), false},
		{"surrounded vote", []any{attestation(2, 6)}, attestation(3, 5), false},
		{"later block", []any{block(15)}, block(16), true},
		{"second block of a slot", []any{block(15)}, block(15), false},
		{"earlier block", []any{block(15)}, older(4), false},
		{"block of Gloas", nil, older(4), true},
		{"second block of a slot of Gloas", []any{older(4)}, older(4), false},
		{"block of Fulu", nil, oldest(4), true},
		{"second block of a slot of Fulu", []any{oldest(4)}, oldest(4), false},
		{"block of Gloas in a slot of one of Fulu", []any{oldest(4)}, older(4), false},
		{"payload votes", []any{vote(9)}, vote(9), true},
		{"block of Izar", nil, &izar.BeaconBlock{Slot: 8000}, false},
		{"vote of Izar", nil, attestation(999, 1000), false},
		{"last vote before Izar", nil, attestation(998, 999), true},
		{"randao reveal of Izar", nil, types.Epoch(1000), false},
		{"an epoch whose first slot overflows", nil, attestation(1, 1<<61+5), false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir, k := t.TempDir(), newBLSKey(t, 1)
			s := openBLS(t, dir, true, k)
			var requests []BLSRequest
			for _, object := range tt.signed {
				mustSignBLS(t, s, k, object)
				requests = append(requests, BLSRequest{k.PublicKey, object})
			}
			// The rules hold in one batch, too.
			results := openBLS(t, t.TempDir(), true, k).SignBLS(append(requests, BLSRequest{k.PublicKey, tt.object})...)
			if err := results[len(results)-1].Err; (err == nil) != tt.want {
				t.Errorf("in one batch: %v, want signed %v", err, tt.want)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			s = openBLS(t, dir, false, k)
			result := s.SignBLS(BLSRequest{k.PublicKey, tt.object})[0]
			if (result.Err == nil) != tt.want || (result.Signature != types.BLSSignature{}) != tt.want {
				t.Errorf("signature %x, %v, want signed %v", result.Signature, result.Err, tt.want)
			}
		})
	}
}

func TestBLSKeysAndHistory(t *testing.T) {
	a, b, x := newBLSKey(t, 1), newBLSKey(t, 2), newKey(t, 1, 0, 15)
	dir := t.TempDir()
	options := Options{Config: blsConfig(t), Dir: dir, GenesisValidatorsRoot: chainRoot, BLSKeys: []*keys.BLSKey{a}}
	if _, err := New(options); !errors.Is(err, ErrNoHistory) {
		t.Errorf("a key without history: %v, want %v", err, ErrNoHistory)
	}
	options.NewKeys, options.Keys = true, []*keys.Key{x}
	s, err := New(options)
	if err != nil {
		t.Fatal(err)
	}
	mustSignBLS(t, s, a, attestation(2, 3))
	if err := s.SignBLS(BLSRequest{b.PublicKey, vote(1)})[0].Err; err == nil {
		t.Error("signed with a key that the signer does not have")
	}
	if err := s.Sign(Request{x.PublicKey, attestation(2, 3)})[0].Err; err == nil {
		t.Error("an XMSS key signed before Izar")
	}
	if leaf := leafOf(s.Sign(Request{x.PublicKey, attestation(999, 1000)})[0].Signature); leaf != 1 {
		t.Errorf("signature at leaf %d, want 1: a refused one takes none", leaf)
	}
	if left, err := s.LeavesLeft(); err != nil || len(left) != 1 || left[x.PublicKey] != 14 {
		t.Errorf("leaves left %v, %v", left, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := s.SignBLS(BLSRequest{a.PublicKey, vote(1)})[0].Err; err == nil {
		t.Error("signed after it was closed")
	}

	// One file has both kinds of keys.
	options.NewKeys = false
	if s, err = New(options); err != nil {
		t.Fatal(err)
	}
	if err := s.SignBLS(BLSRequest{a.PublicKey, attestation(2, 3)})[0].Err; !errors.Is(err, ErrSlashable) {
		t.Errorf("a second vote: %v, want %v", err, ErrSlashable)
	}
	// What cannot be slashed is not written down, which takes time.
	path := filepath.Join(dir, historyFile)
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	mustSignBLS(t, s, a, types.Epoch(3))
	if after, err := os.Stat(path); err != nil || !os.SameFile(before, after) {
		t.Errorf("a randao reveal is in the history: %v", err)
	}
	// Without the history on disk there is no signature.
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if result := s.SignBLS(BLSRequest{a.PublicKey, attestation(3, 4)})[0]; result.Err == nil || result.Signature != (types.BLSSignature{}) {
		t.Errorf("signature %x, %v without a history", result.Signature, result.Err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestBLSInterchange(t *testing.T) {
	a, x := newBLSKey(t, 1), newKey(t, 1, 0, 15)
	from, to := filepath.Join(t.TempDir(), "from"), filepath.Join(t.TempDir(), "to")
	s, err := New(Options{Config: blsConfig(t), Dir: from, GenesisValidatorsRoot: chainRoot, BLSKeys: []*keys.BLSKey{a}, Keys: []*keys.Key{x}, NewKeys: true})
	if err != nil {
		t.Fatal(err)
	}
	mustSignBLS(t, s, a, attestation(2, 3))
	mustSignBLS(t, s, a, blockOf(s.config, 70))
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	var exported, ofXMSS bytes.Buffer
	for out, ofBLS := range map[*bytes.Buffer]bool{&exported: true, &ofXMSS: false} {
		if e, err := Export(from, out, ofBLS); err != nil || e != (Exported{Written: 1, Left: 1}) {
			t.Fatalf("exported %+v: %v", e, err)
		}
	}
	want := fmt.Sprintf(`{"metadata":{"interchange_format_version":"5","genesis_validators_root":"0x%x"},"data":[{"pubkey":"0x%x",`+
		`"signed_blocks":[{"slot":"70"}],"signed_attestations":[{"source_epoch":"2","target_epoch":"3"}]}]}`, chainRoot, a.PublicKey)
	if got := strings.TrimSpace(exported.String()); got != want {
		t.Errorf("exported\n%s\nwant\n%s", got, want)
	}
	if text := ofXMSS.String(); strings.Contains(text, fmt.Sprintf("%x", a.PublicKey)) || !strings.Contains(text, fmt.Sprintf("%x", x.PublicKey)) {
		t.Errorf("the history of XMSS keys is %s", text)
	}
	// Other clients give every message that was signed, in any order.
	more := strings.Replace(want, `{"slot":"70"}`, `{"slot":"9","signing_root":"0x01"},{"slot":"80"},{"slot":"70"}`, 1)
	for _, text := range []string{more, want, ofXMSS.String()} {
		if n, err := Import(to, []byte(text)); err != nil || n != 1 {
			t.Fatalf("imported %d keys, %v", n, err)
		}
	}
	only := filepath.Join(t.TempDir(), "only")
	if _, err := Import(only, []byte(want)); err != nil {
		t.Fatal(err)
	}
	if e, err := Export(only, new(bytes.Buffer), false); err == nil || e.Left != 1 {
		t.Errorf("exported the XMSS keys of a history without any, and left %d", e.Left)
	}
	s = openBLS(t, to, false, a)
	for _, object := range []any{attestation(2, 3), attestation(1, 4), blockOf(s.config, 80)} {
		if err := s.SignBLS(BLSRequest{a.PublicKey, object})[0].Err; !errors.Is(err, ErrSlashable) {
			t.Errorf("%T after an import: %v, want %v", object, err, ErrSlashable)
		}
	}
	mustSignBLS(t, s, a, blockOf(s.config, 81))
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	for name, text := range map[string]string{
		"with leaves":     strings.Replace(want, `"signed_blocks"`, `"used_leaf_ranges":[],"signed_blocks"`, 1),
		"no blocks":       strings.Replace(want, `"signed_blocks"`, `"blocks"`, 1),
		"no attestations": strings.Replace(want, `"signed_attestations"`, `"attestations"`, 1),
		"an XMSS key":     strings.Replace(want, fmt.Sprintf("%x", a.PublicKey), fmt.Sprintf("%x", x.PublicKey), 1),
		"as of XMSS keys": strings.Replace(want, `"5"`, `"6"`, 1),
		"another version": strings.Replace(want, `"5"`, `"4"`, 1),
	} {
		if _, err := Import(to, []byte(text)); err == nil {
			t.Errorf("%s: imported", name)
		}
	}
}

func TestHistoryOfAnotherVersion(t *testing.T) {
	dir, k := t.TempDir(), newBLSKey(t, 1)
	if err := openBLS(t, dir, true, k).Close(); err != nil {
		t.Fatal(err)
	}
	h := &history{dir: dir, root: chainRoot}
	encoded := h.encode(0)
	encoded = bytes.Replace(encoded[:len(encoded)-32], []byte("history 3"), []byte("history 2"), 1)
	sum := sha256.Sum256(encoded)
	if err := os.WriteFile(filepath.Join(dir, historyFile), append(encoded, sum[:]...), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := New(Options{Config: blsConfig(t), Dir: dir, GenesisValidatorsRoot: chainRoot, BLSKeys: []*keys.BLSKey{k}, NewKeys: true})
	if err == nil || !strings.Contains(err.Error(), "another version of gean") {
		t.Errorf("%v", err)
	}
}
