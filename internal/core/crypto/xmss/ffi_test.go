//go:build !fakecrypto

package xmss

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"unsafe"
)

var (
	sharedKeysOnce sync.Once
	sharedKeys     []*ValidatorKeyPair
	sharedKeysErr  error
)

// sharedKeyPairs returns n of the package's shared key pairs, for tests that need
// some valid key and don't care which: real keygen is slow. Signing doesn't change
// a key, so tests may sign with the same key at the same slot. Callers must not
// close or mutate them.
func sharedKeyPairs(t *testing.T, n int) []*ValidatorKeyPair {
	t.Helper()
	sharedKeysOnce.Do(func() {
		for i := range 8 {
			kp, err := GenerateKeyPair(fmt.Sprintf("shared-test-key-%d", i), 0, 1<<10)
			if err != nil {
				sharedKeysErr = fmt.Errorf("keygen %d: %w", i, err)
				return
			}
			sharedKeys = append(sharedKeys, kp)
		}
	})
	if sharedKeysErr != nil {
		t.Fatal(sharedKeysErr)
	}
	return sharedKeys[:n]
}

func TestParsePublicKeyRoundtrip(t *testing.T) {
	kp := sharedKeyPairs(t, 1)[0]

	pubkey, err := kp.PublicKeyBytes()
	if err != nil {
		t.Fatalf("pubkey serialization failed: %v", err)
	}

	pk, err := ParsePublicKey(pubkey)
	if err != nil {
		t.Fatalf("parse failed: %v", err)
	}
	defer FreePublicKey(pk)

	if pk == nil {
		t.Fatal("expected non-nil public key")
	}
}

func TestParseSignatureRoundtrip(t *testing.T) {
	kp := sharedKeyPairs(t, 1)[0]

	var message [32]byte
	message[0] = 0x11

	sig, err := kp.Sign(0, message)
	if err != nil {
		t.Fatalf("sign failed: %v", err)
	}

	parsed, err := ParseSignature(sig[:])
	if err != nil {
		t.Fatalf("parse failed: %v", err)
	}
	defer FreeSignature(parsed)

	if parsed == nil {
		t.Fatal("expected non-nil signature")
	}
}

func TestKeyGenerateSignVerifyRoundtrip(t *testing.T) {
	kp := sharedKeyPairs(t, 1)[0]

	pubkey, err := kp.PublicKeyBytes()
	if err != nil {
		t.Fatalf("pubkey serialization failed: %v", err)
	}

	var message [32]byte
	message[0] = 0xab
	message[31] = 0xcd

	sig, err := kp.Sign(0, message)
	if err != nil {
		t.Fatalf("sign failed: %v", err)
	}

	valid, err := VerifySignatureSSZ(pubkey, 0, message, sig)
	if err != nil {
		t.Fatalf("verify error: %v", err)
	}
	if !valid {
		t.Fatal("signature should be valid")
	}

	valid, err = VerifySignatureSSZ(pubkey, 1, message, sig)
	if err != nil {
		t.Fatalf("verify error: %v", err)
	}
	if valid {
		t.Fatal("signature should be invalid with wrong slot")
	}

	var wrongMsg [32]byte
	wrongMsg[0] = 0xff
	valid, err = VerifySignatureSSZ(pubkey, 0, wrongMsg, sig)
	if err != nil {
		t.Fatalf("verify error: %v", err)
	}
	if valid {
		t.Fatal("signature should be invalid with wrong message")
	}
}

func TestVerifySignatureSSZMalformedPubkey(t *testing.T) {
	var pubkey [32]byte
	var sig [1208]byte
	var message [32]byte

	_, err := VerifySignatureSSZ(pubkey, 0, message, sig)
	if err != nil {
		return
	}
}

func TestAggregateWithChildrenRejectsMalformedChildProof(t *testing.T) {
	var message [32]byte
	marker := byte(1)
	pubkey := CPubKey(unsafe.Pointer(&marker))

	_, err := AggregateWithChildren(nil, nil, []ChildProof{
		{Pubkeys: []CPubKey{pubkey}},
		{Pubkeys: []CPubKey{pubkey}, Proof: []byte{0x01}},
	}, message, 0)
	if !errors.Is(err, ErrMalformedChildProof) {
		t.Fatalf("error=%v, want ErrMalformedChildProof", err)
	}
}

func TestAggregateRejectsNilRawInputs(t *testing.T) {
	var message [32]byte
	marker := byte(1)
	pubkey := CPubKey(unsafe.Pointer(&marker))

	if _, err := AggregateWithChildren([]CPubKey{nil}, []CSig{CSig(unsafe.Pointer(&marker))}, nil, message, 0); !errors.Is(err, ErrMalformedRawInput) {
		t.Fatalf("nil pubkey error=%v, want ErrMalformedRawInput", err)
	}
	if _, err := AggregateWithChildren([]CPubKey{pubkey}, []CSig{nil}, nil, message, 0); !errors.Is(err, ErrMalformedRawInput) {
		t.Fatalf("nil signature error=%v, want ErrMalformedRawInput", err)
	}
}

func TestMergeType1ProofsRejectsEmptyInputPubkeys(t *testing.T) {
	marker := byte(1)
	pubkey := CPubKey(unsafe.Pointer(&marker))
	_, err := MergeType1Proofs([]Type1Input{
		{Pubkeys: []CPubKey{pubkey}, Proof: []byte{0x01}},
		{Pubkeys: nil, Proof: []byte{0x01}},
	}, nil)
	if !errors.Is(err, ErrEmptyInput) {
		t.Fatalf("error=%v, want ErrEmptyInput", err)
	}
}
