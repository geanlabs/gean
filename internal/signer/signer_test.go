package signer

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/geanlabs/gean/internal/core/crypto/xmss"
	"github.com/geanlabs/gean/internal/crypto/keys"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/internal/types/izar"
	"github.com/geanlabs/gean/testing/testchain"
)

var chainRoot = types.Root{7}

func newKey(t *testing.T, seed byte, first, last uint32) *keys.Key {
	t.Helper()
	secret, err := xmss.SecretKeyFromSeed([32]byte{seed}, first, last)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(secret.Close)
	publicKey, err := secret.PublicKey()
	if err != nil {
		t.Fatal(err)
	}
	return &keys.Key{PublicKey: publicKey, XMSS: secret}
}

func open(t *testing.T, dir string, isNew bool, k ...*keys.Key) *Signer {
	t.Helper()
	s, err := New(Options{Config: testchain.Config(t), Dir: dir, GenesisValidatorsRoot: chainRoot, Keys: k, NewKeys: isNew})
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

func attestation(source, target types.Epoch) *izar.AttestationData {
	return &izar.AttestationData{Source: izar.Checkpoint{Epoch: source}, Target: izar.Checkpoint{Epoch: target}}
}

func vote(slot types.Slot) *izar.PayloadAttestationData {
	return &izar.PayloadAttestationData{Slot: slot}
}

func leafOf(signature xmss.Signature) uint32 { return binary.BigEndian.Uint32(signature[:4]) }

// mustSign returns the leaf of a signature, which it verifies.
func mustSign(t *testing.T, s *Signer, k *keys.Key, object any) uint32 {
	t.Helper()
	result := s.Sign(Request{k.PublicKey, object})[0]
	if result.Err != nil {
		t.Fatal(result.Err)
	}
	message, err := transition.SigningRoot(s.config, chainRoot, object)
	if err != nil {
		t.Fatal(err)
	}
	if err := xmss.Verify(k.PublicKey, message, result.Signature); err != nil {
		t.Error(err)
	}
	return leafOf(result.Signature)
}

// TestSigningRoot checks that what a validator signs is what the chain verifies.
func TestSigningRoot(t *testing.T) {
	chain := testchain.New(t)
	c, root := chain.Config, chain.Genesis.State.GenesisValidatorsRoot
	block := chain.Extend(chain.Genesis, 9)[8]
	var verified xmss.Message
	capture := func(_ xmss.PublicKey, message xmss.Message, _ xmss.Signature) error {
		verified = message
		return nil
	}
	single := chain.SingleVotes(block, 9)[0]
	payloadVote := &izar.PayloadAttestationMessage{Data: *vote(9)}
	preferences := &izar.SignedProposerPreferences{Message: izar.ProposerPreferences{ProposalSlot: 17}}
	for _, tt := range []struct {
		object any
		verify func() error
	}{
		{&block.Signed.Message, func() error { return transition.VerifyProposer(c, block.State, block.Signed, capture) }},
		{&single.Data, func() error {
			return transition.VerifyAttestationSignatures(c, block.State, &izar.IndexedAttestation{
				AttestingIndices: []types.ValidatorIndex{single.AttesterIndex}, Data: single.Data, Signature: []izar.XMSSSignature{{}},
			}, capture)
		}},
		{&payloadVote.Data, func() error { return transition.VerifyPayloadAttestationMessage(c, block.State, payloadVote, capture) }},
		{&block.Envelope.Message, func() error {
			return transition.VerifyExecutionPayloadEnvelope(c, block.State, block.Envelope, capture)
		}},
		{&preferences.Message, func() error {
			return transition.VerifyProposerPreferencesSignature(c, block.State, preferences, capture)
		}},
	} {
		verified = xmss.Message{}
		if err := tt.verify(); err != nil {
			t.Errorf("%T: %v", tt.object, err)
		}
		if signed, err := transition.SigningRoot(c, root, tt.object); err != nil || signed != verified {
			t.Errorf("%T: signs %x, %v, want %x", tt.object, signed, err, verified)
		}
	}
}

func TestSignUsesEachLeafOnce(t *testing.T) {
	a, b := newKey(t, 1, 0, 255), newKey(t, 2, 16, 255)
	dir := filepath.Join(t.TempDir(), "new", "signing")
	s := open(t, dir, true, a, b)
	if leaf := mustSign(t, s, a, vote(1)); leaf != 1 {
		t.Errorf("first signature at leaf %d, want 1", leaf)
	}
	if leaf := mustSign(t, s, b, vote(1)); leaf != 17 {
		t.Errorf("first signature at leaf %d of a key from leaf 16, want 17", leaf)
	}

	var mu sync.Mutex
	used := map[string]bool{"a1": true, "b17": true}
	add := func(name string, r Result) {
		mu.Lock()
		defer mu.Unlock()
		leaf := fmt.Sprintf("%s%d", name, leafOf(r.Signature))
		if r.Err != nil || used[leaf] {
			t.Errorf("signature at %s: used before %v, %v", leaf, used[leaf], r.Err)
		}
		used[leaf] = true
	}
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			for range 4 {
				// The same message twice takes two leaves.
				results := s.Sign(Request{a.PublicKey, vote(types.Slot(i))}, Request{b.PublicKey, vote(2)}, Request{a.PublicKey, vote(types.Slot(i))})
				add("a", results[0])
				add("b", results[1])
				add("a", results[2])
			}
		})
	}
	wg.Wait()

	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := s.Sign(Request{a.PublicKey, vote(1)})[0].Err; err == nil {
		t.Error("signed after Close")
	}
	s = open(t, dir, false, a, b)
	if leaf := mustSign(t, s, a, vote(1)); leaf != 66 {
		t.Errorf("after a restart, a signature at leaf %d, want 66", leaf)
	}
	left, err := s.LeavesLeft()
	if err != nil || left[a.PublicKey] != 189 || left[b.PublicKey] != 206 {
		t.Errorf("%d and %d leaves left, %v, want 189 and 206", left[a.PublicKey], left[b.PublicKey], err)
	}
}

func TestSignRefusesSpentKey(t *testing.T) {
	k := newKey(t, 1, 0, 2)
	s := open(t, t.TempDir(), true, k)
	mustSign(t, s, k, vote(1))
	results := s.Sign(Request{k.PublicKey, vote(1)}, Request{k.PublicKey, vote(1)})
	if results[0].Err != nil || !errors.Is(results[1].Err, ErrSpent) {
		t.Errorf("signing at the last leaf: %v, and after it: %v", results[0].Err, results[1].Err)
	}
	// A refused message leaves no trace.
	if err := s.Sign(Request{k.PublicKey, &izar.BeaconBlock{Slot: 9}})[0].Err; !errors.Is(err, ErrSpent) {
		t.Errorf("block: %v, want %v", err, ErrSpent)
	}
	if r, err := s.history.get(keyID(k.PublicKey[:])); err != nil || r.hasBlock {
		t.Errorf("record %+v, %v", r, err)
	}
}

func TestSignRefusesSlashable(t *testing.T) {
	block := func(slot types.Slot) *izar.BeaconBlock {
		return &izar.BeaconBlock{Slot: slot}
	}
	for _, tt := range []struct {
		name   string
		signed []any
		object any
		want   bool
	}{
		{"attestation at genesis", nil, attestation(0, 0), true},
		{"next epoch", []any{attestation(2, 3)}, attestation(2, 4), true},
		{"next epoch and source", []any{attestation(2, 3)}, attestation(3, 4), true},
		{"double vote", []any{attestation(2, 3)}, attestation(2, 3), false},
		{"double vote from another source", []any{attestation(2, 4)}, attestation(3, 4), false},
		{"surrounding vote", []any{attestation(2, 3)}, attestation(1, 4), false},
		{"surrounded vote", []any{attestation(2, 6)}, attestation(3, 5), false},
		{"surrounding an older vote", []any{attestation(5, 6), attestation(5, 7)}, attestation(4, 8), false},
		{"source after target", nil, attestation(3, 2), false},
		{"source at target", nil, attestation(3, 3), false},
		{"block of slot 0", nil, block(0), true},
		{"later block", []any{block(5)}, block(6), true},
		{"second block of a slot", []any{block(5)}, block(5), false},
		{"earlier block", []any{block(5)}, block(4), false},
		{"block and attestation", []any{attestation(2, 3)}, block(1), true},
		{"attestation and block", []any{block(100)}, attestation(2, 3), true},
		{"something else", nil, &izar.Checkpoint{}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir, k := t.TempDir(), newKey(t, 1, 0, 15)
			s := open(t, dir, true, k)
			for _, object := range tt.signed {
				mustSign(t, s, k, object)
			}
			// The rules hold in one batch, too.
			if !tt.want {
				var requests []Request
				for _, object := range append(tt.signed[:len(tt.signed):len(tt.signed)], tt.object) {
					requests = append(requests, Request{k.PublicKey, object})
				}
				other := open(t, t.TempDir(), true, k)
				if results := other.Sign(requests...); results[len(results)-1].Err == nil {
					t.Error("signed in one batch")
				}
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			s = open(t, dir, false, k)
			result := s.Sign(Request{k.PublicKey, tt.object})[0]
			if (result.Err == nil) != tt.want {
				t.Errorf("signing: %v, want signed %v", result.Err, tt.want)
			}
			if !tt.want && result.Signature != (xmss.Signature{}) {
				t.Error("refused with a signature")
			}
		})
	}
}

func TestNewChecksHistory(t *testing.T) {
	a, b := newKey(t, 1, 0, 15), newKey(t, 2, 0, 15)
	dir := t.TempDir()
	options := Options{Config: testchain.Config(t), Dir: dir, GenesisValidatorsRoot: chainRoot, Keys: []*keys.Key{a}}
	if _, err := New(options); !errors.Is(err, ErrNoHistory) {
		t.Errorf("a key without history: %v, want %v", err, ErrNoHistory)
	}
	s := open(t, dir, true, a)
	mustSign(t, s, a, vote(1))
	if _, err := New(options); err == nil {
		t.Error("two signers have one history open")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	other := options
	other.GenesisValidatorsRoot = types.Root{8}
	if _, err := New(other); err == nil {
		t.Error("opened the history of another chain")
	}
	// Saying that keys are new changes nothing for one with a history.
	s = open(t, dir, true, a, b)
	if leaf := mustSign(t, s, a, vote(1)); leaf != 2 {
		t.Errorf("signature at leaf %d, want 2", leaf)
	}
	if err := s.Sign(Request{xmss.PublicKey{1}, vote(1)})[0].Err; err == nil {
		t.Error("signed with an unknown key")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	options.NewKeys = true
	path := filepath.Join(dir, historyFile)
	good, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	refuses := func(what string, damaged []byte) {
		t.Helper()
		if err := os.WriteFile(path, damaged, 0o600); err != nil {
			t.Fatal(err)
		}
		if s, err := New(options); err == nil {
			t.Errorf("opened a history %s", what)
			_ = s.Close()
		}
	}
	for i := range good {
		damaged := bytes.Clone(good)
		damaged[i] ^= 1
		refuses(fmt.Sprintf("with byte %d changed", i), damaged)
		refuses(fmt.Sprintf("cut to %d bytes", i), good[:i])
	}
	refuses("with more at the end", append(bytes.Clone(good), 0))
	// A history that is lost is not one that never was.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := New(options); err == nil {
		t.Error("started anew where a history was lost")
	}
	if err := os.WriteFile(path, good, 0o600); err != nil {
		t.Fatal(err)
	}
	// What was put back may lack what was signed since.
	if _, err := New(options); !errors.Is(err, ErrCopied) {
		t.Errorf("a history that was put back: %v, want %v", err, ErrCopied)
	}
}

// A history that was put back from a copy is refused, until it is said what it may lack.
func TestCopiedHistory(t *testing.T) {
	c := testchain.Config(t)
	a, b, old, later := newKey(t, 1, 0, 15), newKey(t, 2, 0, 15), newBLSKey(t, 1), newBLSKey(t, 2)
	dir := t.TempDir()
	// The copy has a and old only.
	options := Options{Config: c, Dir: dir, GenesisValidatorsRoot: chainRoot, Keys: []*keys.Key{a}, BLSKeys: []*keys.BLSKey{old}, NewKeys: true}
	s, err := New(options)
	if err != nil {
		t.Fatal(err)
	}
	mustSign(t, s, a, attestation(1, 2))
	path := filepath.Join(dir, historyFile)
	backup, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	mustSign(t, s, a, vote(1))
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	export := &bytes.Buffer{}
	if _, err := Export(dir, export, false); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, backup, 0o600); err != nil {
		t.Fatal(err)
	}
	refused := func(what string, err error) {
		t.Helper()
		if !errors.Is(err, ErrCopied) {
			t.Errorf("%s: %v, want %v", what, err, ErrCopied)
		}
	}
	_, err = New(options)
	refused("signer", err)
	// It stays in the command of those who once needed it.
	options.FirstUnusedLeaf = 7
	_, err = New(options)
	refused("signer with a first leaf", err)
	_, err = Export(dir, io.Discard, false)
	refused("export", err)
	_, err = Import(dir, export.Bytes())
	refused("import", err)
	for _, less := range []struct {
		leaf  uint64
		epoch types.Epoch
	}{{1, 5}, {7, 1}} {
		if _, err := AcceptCopy(c, dir, less.leaf, less.epoch); err == nil {
			t.Errorf("accepted leaf %d and epoch %d, which the copy is past", less.leaf, less.epoch)
		}
	}

	if n, err := AcceptCopy(c, dir, 7, 5); err != nil || n != 2 {
		t.Fatalf("accepted %d keys: %v", n, err)
	}
	options.FirstUnusedLeaf = 0
	options.Keys, options.BLSKeys = append(options.Keys, b), append(options.BLSKeys, later)
	if s, err = New(options); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	// The epoch after the last may have a vote from the one before that.
	for _, k := range []*keys.Key{a, b} {
		if err := s.Sign(Request{k.PublicKey, attestation(4, 5)})[0].Err; !errors.Is(err, ErrSlashable) {
			t.Errorf("a vote in the last epoch: %v, want %v", err, ErrSlashable)
		}
		if err := s.Sign(Request{k.PublicKey, &izar.BeaconBlock{Slot: types.Slot(6*c.SlotsPerEpoch - 1)}})[0].Err; !errors.Is(err, ErrSlashable) {
			t.Errorf("a block in the last epoch: %v, want %v", err, ErrSlashable)
		}
		if leaf := mustSign(t, s, k, attestation(4, 6)); leaf != 7 {
			t.Errorf("signature at leaf %d, want 7", leaf)
		}
	}
	want := record{hasBlock: true, blockSlot: types.Slot(6*c.SlotsPerEpoch - 1), hasAttestation: true, source: 4, target: 5}
	for _, k := range options.BLSKeys {
		if r, err := s.history.get(keyID(k.PublicKey[:])); err != nil || r != want {
			t.Errorf("a BLS key has %+v (%v), want %+v", r, err, want)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	// The keys move on with what they were held to, and a key that comes by import is held to it too.
	export.Reset()
	if e, err := Export(dir, export, true); err != nil || !e.Accepted {
		t.Fatalf("exported %+v: %v", e, err)
	}
	if n, err := Import(t.TempDir(), export.Bytes()); err != nil || n != 2 {
		t.Errorf("imported %d keys: %v", n, err)
	}
	third := newBLSKey(t, 3)
	from := t.TempDir()
	if err := openBLS(t, from, true, third).Close(); err != nil {
		t.Fatal(err)
	}
	export.Reset()
	if e, err := Export(from, export, true); err != nil || e.Accepted {
		t.Fatalf("exported %+v: %v", e, err)
	}
	if _, err := Import(dir, export.Bytes()); err != nil {
		t.Fatal(err)
	}
	h, err := openHistory(dir, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if r, err := h.get(keyID(third.PublicKey[:])); err != nil || r != want {
		t.Errorf("the imported key has %+v (%v), want %+v", r, err, want)
	}
	if err := h.close(); err != nil {
		t.Fatal(err)
	}
}

// Keys that signed elsewhere sign past every leaf they may have used there, whatever their history says.
func TestFirstUnusedLeaf(t *testing.T) {
	a, b := newKey(t, 1, 4, 19), newKey(t, 2, 4, 19)
	dir := t.TempDir()
	vote := func(target types.Epoch) *izar.AttestationData {
		return &izar.AttestationData{Slot: types.Slot(target * 8), Target: izar.Checkpoint{Epoch: target}}
	}
	open := func(newKeys bool, firstUnused uint64, k ...*keys.Key) (*Signer, error) {
		return New(Options{Config: testchain.Config(t), Dir: dir, GenesisValidatorsRoot: chainRoot, Keys: k, NewKeys: newKeys, FirstUnusedLeaf: firstUnused})
	}
	sign := func(k *keys.Key, target types.Epoch, want uint32, newKeys bool, firstUnused uint64, all ...*keys.Key) {
		t.Helper()
		s, err := open(newKeys, firstUnused, all...)
		if err != nil {
			t.Fatal(err)
		}
		if leaf := mustSign(t, s, k, vote(target)); leaf != want {
			t.Errorf("first unused leaf %d: signature at leaf %d, want %d", firstUnused, leaf, want)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
	sign(a, 1, 5, true, 0, a)
	for _, leaf := range []uint64{1, 4, 20, 1 << 32} {
		if s, err := open(true, leaf, a, b); err == nil {
			t.Errorf("started at leaf %d", leaf)
			_ = s.Close()
		}
	}
	if s, err := open(false, 9, b); !errors.Is(err, ErrNoHistory) {
		t.Errorf("a key without a history: %v, want %v", err, ErrNoHistory)
		_ = s.Close()
	}
	sign(a, 2, 6, false, 0, a)
	sign(b, 1, 9, true, 9, a, b)
	// The history of a was behind, and is not once it has passed the leaf. Its votes are still known.
	sign(a, 3, 9, false, 9, a)
	sign(a, 4, 10, false, 9, a)
	s, err := open(false, 19, a)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if s.Sign(Request{a.PublicKey, vote(4)})[0].Err == nil {
		t.Error("voted twice for an epoch")
	}
	if leaf := mustSign(t, s, a, vote(5)); leaf != 19 {
		t.Errorf("signature at leaf %d, want the last, 19", leaf)
	}
}

// A second opener is refused by whatever path it comes, and its attempt does not let in a third.
func TestHistoryHasOneUser(t *testing.T) {
	k := newKey(t, 1, 0, 15)
	dir := filepath.Join(t.TempDir(), "signing")
	open(t, dir+"/", true, k)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	refused := func(path string) {
		t.Helper()
		if s, err := New(Options{Config: testchain.Config(t), Dir: path, GenesisValidatorsRoot: chainRoot, Keys: []*keys.Key{k}}); err == nil {
			t.Errorf("opened twice by %s", path)
			_ = s.Close()
		}
	}
	for _, path := range []string{dir, link, dir, link} {
		refused(path)
	}
	// Nor does it help to delete what looks like a stale lock.
	for _, entry := range entries {
		if err := os.Remove(filepath.Join(dir, entry.Name())); err != nil {
			t.Fatal(err)
		}
		refused(dir)
	}
}

// A signer whose directory was replaced stops, as another may be using the new one.
func TestDirectoryMoved(t *testing.T) {
	k := newKey(t, 1, 0, 15)
	dir := filepath.Join(t.TempDir(), "signing")
	s := open(t, dir, true, k)
	if err := os.Rename(dir, dir+".old"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if result := s.Sign(Request{k.PublicKey, vote(1)})[0]; result.Err == nil {
			t.Error("signed without its directory")
		}
		if err := os.CopyFS(dir, os.DirFS(dir+".old")); err != nil && !errors.Is(err, os.ErrExist) {
			t.Fatal(err)
		}
	}
}

// Without the new file in the old one's place there is no signature.
func TestSignNeedsTheRename(t *testing.T) {
	k := newKey(t, 1, 0, 15)
	dir := t.TempDir()
	s := open(t, dir, true, k)
	path := filepath.Join(dir, historyFile)
	if err := errors.Join(os.Remove(path), os.MkdirAll(filepath.Join(path, "full"), 0o700)); err != nil {
		t.Fatal(err)
	}
	if result := s.Sign(Request{k.PublicKey, vote(1)})[0]; result.Err == nil || result.Signature != (xmss.Signature{}) {
		t.Errorf("without a rename: %v, want an error and no signature", result.Err)
	}
}

func TestSignNeedsTheWrite(t *testing.T) {
	k := newKey(t, 1, 0, 15)
	dir := t.TempDir()
	s := open(t, dir, true, k)
	// The new file cannot be made where a directory is.
	obstacle := filepath.Join(dir, historyFile+".new")
	if err := os.Mkdir(obstacle, 0o700); err != nil {
		t.Fatal(err)
	}
	if result := s.Sign(Request{k.PublicKey, vote(1)})[0]; result.Err == nil || result.Signature != (xmss.Signature{}) {
		t.Errorf("without a write: %v, want an error and no signature", result.Err)
	}
	if err := os.Remove(obstacle); err != nil {
		t.Fatal(err)
	}
	// What is on disk is unknown now, so nothing is signed until a restart.
	if err := s.Sign(Request{k.PublicKey, vote(1)})[0].Err; err == nil {
		t.Error("signed after a failed write")
	}
}

// TestKilled kills a process while it signs, and checks that no leaf it released is used again.
func TestKilled(t *testing.T) {
	const dirVariable = "GEAN_TEST_SIGNING_DIR"
	k := newKey(t, 1, 0, 1023)
	if dir := os.Getenv(dirVariable); dir != "" {
		s := open(t, dir, true, k)
		for slot := types.Slot(0); ; slot++ {
			results := s.Sign(Request{k.PublicKey, vote(slot)}, Request{k.PublicKey, vote(slot)})
			for _, r := range results {
				if r.Err != nil {
					t.Fatal(r.Err)
				}
				fmt.Printf("leaf %d\n", leafOf(r.Signature))
			}
		}
	}
	dir := t.TempDir()
	highest := uint64(0)
	for round := range 5 {
		child := exec.Command(os.Args[0], "-test.run=^TestKilled$") //nolint:gosec // This test's own binary.
		child.Env = append(os.Environ(), dirVariable+"="+dir)
		output, err := child.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
		lines := bufio.NewScanner(output)
		for signed := 0; lines.Scan(); {
			text, ok := strings.CutPrefix(lines.Text(), "leaf ")
			if !ok {
				continue
			}
			leaf, err := strconv.ParseUint(text, 10, 32)
			if err != nil {
				break // The last line may be cut off.
			}
			if leaf <= highest {
				t.Fatalf("round %d: leaf %d after %d", round, leaf, highest)
			}
			highest = leaf
			if signed++; signed == 20+7*round {
				if err := child.Process.Kill(); err != nil {
					t.Fatal(err)
				}
			}
		}
		_ = child.Wait() // It was killed.
		if highest == 0 {
			t.Fatal("the process signed nothing")
		}
	}
}

func TestInterchange(t *testing.T) {
	a, b := newKey(t, 1, 0, 255), newKey(t, 2, 0, 255)
	from, to := filepath.Join(t.TempDir(), "from"), filepath.Join(t.TempDir(), "to")
	s := open(t, from, true, a, b)
	mustSign(t, s, a, attestation(2, 3))
	mustSign(t, s, a, &izar.BeaconBlock{Slot: 70})
	mustSign(t, s, a, vote(9))
	var exported bytes.Buffer
	if _, err := Export(from, &exported, false); err == nil {
		t.Error("exported while a signer has it open")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := Export(from, &exported, false); err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{`"interchange_format_version":"6"`, `"used_leaf_ranges":[{"first":"0","last":"3"}]`, `"signed_blocks":[{"slot":"70"}]`,
		`"signed_attestations":[{"source_epoch":"2","target_epoch":"3"}]`, `"used_leaf_ranges":[{"first":"0","last":"0"}],"signed_blocks":[],"signed_attestations":[]`} {
		if !strings.Contains(exported.String(), part) {
			t.Errorf("no %s in %s", part, exported.String())
		}
	}

	// Importing twice, and over an older history, only adds.
	for range 2 {
		if n, err := Import(to, exported.Bytes()); err != nil || n != 2 {
			t.Fatalf("imported %d keys, %v", n, err)
		}
	}
	s = open(t, to, false, a, b)
	if _, err := Import(to, exported.Bytes()); err == nil {
		t.Error("imported while a signer has it open")
	}
	if leaf := mustSign(t, s, a, vote(9)); leaf != 4 {
		t.Errorf("signature at leaf %d after an import, want 4", leaf)
	}
	for _, object := range []any{attestation(2, 3), attestation(1, 4), &izar.BeaconBlock{Slot: 70}} {
		if err := s.Sign(Request{a.PublicKey, object})[0].Err; !errors.Is(err, ErrSlashable) {
			t.Errorf("%T after an import: %v, want %v", object, err, ErrSlashable)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := Import(to, exported.Bytes()); err != nil {
		t.Fatal(err)
	}
	if leaf := mustSign(t, open(t, to, false, a), a, vote(9)); leaf != 5 {
		t.Errorf("signature at leaf %d after importing an older history, want 5", leaf)
	}
	if _, err := Export(filepath.Join(t.TempDir(), "none"), &exported, false); err == nil {
		t.Error("exported from a directory that is not there")
	}
}

func TestImportRefuses(t *testing.T) {
	key := fmt.Sprintf(`"pubkey":"0x%080x"`, 1)
	file := func(data string) string {
		return fmt.Sprintf(`{"metadata":{"interchange_format_version":"6","genesis_validators_root":"0x%x"},"data":%s}`, chainRoot, data)
	}
	good := file(`[{` + key + `,"used_leaf_ranges":[{"first":"9","last":"12"},{"first":"0","last":"0"}],"signed_blocks":[],"signed_attestations":[]},
		{` + key + `,"used_leaf_ranges":[],"signed_blocks":[],"signed_attestations":[]}]`)
	dir := filepath.Join(t.TempDir(), "signing")
	if n, err := Import(dir, []byte(good)); err != nil || n != 1 {
		t.Fatalf("imported %d keys, %v", n, err)
	}
	for name, text := range map[string]string{
		"empty":              "",
		"deep":               strings.Repeat("[", 1<<20),
		"leaves twice":       strings.Replace(good, `"signed_blocks"`, `"used_leaf_ranges":[],"signed_blocks"`, 1),
		"in another case":    strings.Replace(good, `"signed_blocks"`, `"Used_Leaf_Ranges":[],"signed_blocks"`, 1),
		"last twice":         strings.Replace(good, `"last":"12"`, `"last":"12","last":"9"`, 1),
		"data twice":         good[:len(good)-1] + `,"data":[]}`,
		"cut off":            good[:len(good)-1],
		"version 5":          strings.Replace(good, `"6"`, `"5"`, 1),
		"another chain":      strings.Replace(good, "0x07", "0x08", 1),
		"no data":            strings.Replace(good, `"data"`, `"date"`, 1),
		"no leaves":          file(`[{` + key + `,"signed_blocks":[],"signed_attestations":[]}]`),
		"no blocks":          file(`[{` + key + `,"used_leaf_ranges":[],"signed_attestations":[]}]`),
		"signed at no leaf":  file(`[{` + key + `,"used_leaf_ranges":[],"signed_blocks":[{"slot":"1"}],"signed_attestations":[]}]`),
		"key of 32 bytes":    strings.ReplaceAll(good, fmt.Sprintf("%080x", 1), fmt.Sprintf("%064x", 1)),
		"backwards leaves":   strings.Replace(good, `"first":"9"`, `"first":"13"`, 1),
		"leaf over 32 bits":  strings.Replace(good, `"last":"12"`, `"last":"4294967296"`, 1),
		"leaf as a number":   strings.Replace(good, `"last":"12"`, `"last":12`, 1),
		"slot not a number":  file(`[{` + key + `,"used_leaf_ranges":[{"first":"0","last":"1"}],"signed_blocks":[{"slot":""}],"signed_attestations":[]}]`),
		"source over target": file(`[{` + key + `,"used_leaf_ranges":[{"first":"0","last":"1"}],"signed_blocks":[],"signed_attestations":[{"source_epoch":"9","target_epoch":"3"}]}]`),
	} {
		if _, err := Import(dir, []byte(text)); err == nil {
			t.Errorf("%s: imported", name)
		}
	}
	h, err := openHistory(dir, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	defer h.close() //nolint:errcheck // Nothing was written.
	if r, err := h.get(keyID(append(make([]byte, 39), 1))); err != nil || r != (record{nextLeaf: 13}) {
		t.Errorf("record %+v, %v, want the next leaf 13", r, err)
	}
}
