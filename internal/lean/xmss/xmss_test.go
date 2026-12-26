package xmss

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"math"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"golang.org/x/sys/cpu"

	beacon "github.com/geanlabs/gean/internal/core/crypto/xmss"
	"github.com/geanlabs/gean/internal/lean/types"
)

func key(t *testing.T, n byte) *Key {
	t.Helper()
	k, err := NewKey([32]byte{n}, 0, 31)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func sign(t *testing.T, k *Key, slot types.Slot, message types.Root) Signature {
	t.Helper()
	s, err := k.Sign(slot, message)
	if err != nil {
		t.Fatal(err)
	}
	return Signature{Slot: slot, Message: message, Signature: s, Key: k.Public()}
}

func TestKey(t *testing.T) {
	k, err := NewKey([32]byte{1}, 10, 20)
	if err != nil {
		t.Fatal(err)
	}
	if first, last := k.Slots(); first != 10 || last != 20 {
		t.Errorf("slots %d to %d", first, last)
	}
	data, err := k.Encode()
	if err != nil {
		t.Fatal(err)
	}
	again, err := DecodeKey(data)
	if err != nil {
		t.Fatal(err)
	}
	message := types.Root{7}
	want := sign(t, k, 15, message)
	if err := again.Prepare(15); err != nil {
		t.Fatal(err)
	}
	if got := sign(t, again, 15, message); got != want {
		t.Error("the decoded key signs differently")
	}

	for name, change := range map[string]func(*Signature){
		"slot":           func(s *Signature) { s.Slot++ },
		"slot plus 2^32": func(s *Signature) { s.Slot += 1 << 32 },
		"message":        func(s *Signature) { s.Message[0]++ },
		"signature":      func(s *Signature) { s.Signature[100]++ },
		"key":            func(s *Signature) { s.Key = key(t, 2).Public() },
	} {
		s := want
		if !s.Verify() {
			t.Fatal("a valid signature does not verify")
		}
		if change(&s); s.Verify() {
			t.Errorf("a signature verifies with another %s", name)
		}
	}
	for _, slot := range []types.Slot{9, 21, 15 + 1<<32} {
		if _, err := k.Sign(slot, message); err == nil {
			t.Errorf("signed at slot %d", slot)
		}
		if err := k.Prepare(slot); err == nil {
			t.Errorf("prepared slot %d", slot)
		}
	}
	if _, err := NewKey([32]byte{1}, 20, 10); err == nil {
		t.Error("made a key without slots")
	}
	for _, bad := range [][]byte{nil, {1}, data[:len(data)/2], bytes.Repeat([]byte{0xff}, 1000)} {
		if _, err := DecodeKey(bad); err == nil {
			t.Errorf("decoded a key from %d bytes that are not one", len(bad))
		}
	}
}

// testdata/known.json is what gean made of this seed when it ran on lean networks. Another leanVM would
// make another key, of the same size, which no other client could verify.
func TestKnownKey(t *testing.T) {
	data, err := os.ReadFile("testdata/known.json")
	if err != nil {
		t.Fatal(err)
	}
	var want struct {
		PublicKey types.Pubkey
		Signature types.Signature
	}
	if err := json.Unmarshal(data, &want); err != nil {
		t.Fatal(err)
	}
	k, err := NewKey(sha256.Sum256([]byte("gean-scheme-vector")), 0, 63)
	if err != nil {
		t.Fatal(err)
	}
	if k.Public() != want.PublicKey {
		t.Errorf("key %x, want %x", k.Public(), want.PublicKey)
	}
	s := sign(t, k, 7, types.Root([]byte("gean"+strings.Repeat("\x00", 28))))
	if s.Signature != want.Signature {
		t.Error("the signature is another one")
	}
}

// The beacon chain's leanVM is in the same program, and each side must reach its own.
func TestBesideBeaconSignatures(t *testing.T) {
	var wait sync.WaitGroup
	for i := range byte(4) {
		wait.Go(func() {
			k, err := beacon.SecretKeyFromSeed([32]byte{i}, 0, 7)
			if err != nil {
				t.Error(err)
				return
			}
			defer k.Close()
			public, err := k.PublicKey()
			if err != nil {
				t.Error(err)
				return
			}
			signature, err := k.Sign(3, beacon.Message{i})
			if err != nil {
				t.Error(err)
				return
			}
			if err := beacon.Verify(public, beacon.Message{i}, signature); err != nil {
				t.Error(err)
			}
		})
		wait.Go(func() {
			k, err := NewKey([32]byte{i}, 0, 7)
			if err != nil {
				t.Error(err)
				return
			}
			signature, err := k.Sign(3, types.Root{i})
			if err != nil || !(&Signature{Slot: 3, Message: types.Root{i}, Signature: signature, Key: k.Public()}).Verify() {
				t.Errorf("lean's signature does not verify: %v", err)
			}
		})
	}
	wait.Wait()
}

func TestProof(t *testing.T) {
	if testing.Short() {
		t.Skip("makes proofs")
	}
	if err := Setup(false); err != nil {
		t.Fatal(err)
	}
	a, b, c := key(t, 1), key(t, 2), key(t, 3)
	vote, other, block := types.Root{1}, types.Root{2}, types.Root{3}
	prove := func(signatures []Signature, proofs []Proof, claims, only []Claim) Proof {
		t.Helper()
		data, err := Prove(signatures, proofs, only)
		if err != nil {
			t.Fatal(err)
		}
		p := Proof{Claims: claims, Data: data}
		if err := p.Verify(); err != nil {
			t.Fatal(err)
		}
		return p
	}

	votes := prove([]Signature{sign(t, a, 5, vote), sign(t, b, 5, vote)}, nil,
		[]Claim{{5, vote, []types.Pubkey{b.Public(), a.Public(), b.Public()}}}, nil)

	// A proof, and signatures of another vote at its slot and of a block at the next.
	all := []Claim{
		{6, block, []types.Pubkey{a.Public()}},
		{5, other, []types.Pubkey{c.Public()}},
		{5, vote, []types.Pubkey{a.Public(), b.Public()}},
	}
	merged := prove([]Signature{sign(t, c, 5, other), sign(t, a, 6, block)}, []Proof{votes}, all, nil)

	only := []Claim{all[2]}
	prove(nil, []Proof{merged}, only, only)

	for name, claims := range map[string][]Claim{
		"fewer keys":    {{5, vote, []types.Pubkey{a.Public()}}},
		"more keys":     {{5, vote, []types.Pubkey{a.Public(), b.Public(), c.Public()}}},
		"another slot":  {{6, vote, votes.Claims[0].Keys}},
		"2^32 later":    {{5 + 1<<32, vote, votes.Claims[0].Keys}},
		"another vote":  {{5, other, votes.Claims[0].Keys}},
		"another claim": all,
		"no claims":     nil,
	} {
		if err := (&Proof{Claims: claims, Data: votes.Data}).Verify(); err == nil {
			t.Errorf("the proof verifies with %s", name)
		}
	}
	changed := slices.Clone(votes.Data)
	changed[len(changed)/2]++
	for name, data := range map[string][]byte{"changed": changed, "cut": votes.Data[:len(changed)-1], "empty": nil} {
		if err := (&Proof{Claims: votes.Claims, Data: data}).Verify(); err == nil {
			t.Errorf("a proof that is %s verifies", name)
		}
		if _, err := Prove(nil, []Proof{{Claims: votes.Claims, Data: data}}, nil); err == nil {
			t.Errorf("made a proof from one that is %s", name)
		}
	}

	// The prover must outlive a signature that it panics on.
	bad := sign(t, a, 7, vote)
	bad.Signature[100]++
	if _, err := Prove([]Signature{bad}, nil, nil); err == nil || !strings.Contains(err.Error(), "panicked") {
		t.Errorf("a signature that is not valid: %v", err)
	}
	if _, err := Prove([]Signature{{Slot: math.MaxUint64}}, nil, nil); err == nil {
		t.Error("proved a signature at a slot that has none")
	}
	prove([]Signature{sign(t, a, 8, vote)}, nil, []Claim{{8, vote, []types.Pubkey{a.Public()}}}, nil)
}

func TestOldCPU(t *testing.T) {
	if runtime.GOARCH != "amd64" {
		t.Skip("the test takes a feature from an amd64 processor")
	}
	defer func(has bool) { cpu.X86.HasAVX2 = has }(cpu.X86.HasAVX2)
	cpu.X86.HasAVX2 = false
	if _, err := NewKey([32]byte{1}, 0, 1); err == nil {
		t.Error("made a key without the instructions for it")
	}
	if _, err := DecodeKey([]byte{1}); err == nil || !strings.Contains(err.Error(), "AVX2") {
		t.Errorf("decoding a key: %v", err)
	}
	if err := Setup(false); err == nil {
		t.Error("started without the instructions for it")
	}
}
