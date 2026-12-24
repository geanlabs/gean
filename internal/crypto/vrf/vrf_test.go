package vrf

import (
	"errors"
	"testing"

	leanpq "leanvm.org/go"
)

func TestVerify(t *testing.T) {
	key, err := leanpq.VrfKeyFromSeedPruned([32]byte{1}, 0, 7)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(key.Close)
	root, err := key.Root()
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := key.Proof(5)
	if err != nil {
		t.Fatal(err)
	}
	var proof [33][40]byte
	for i := range proof {
		copy(proof[i][:], encoded[i*40:])
	}
	if err := Verify(root, 5, &proof); err != nil {
		t.Fatalf("Verify = %v, want nil", err)
	}
	if err := Verify(root, 4, &proof); !errors.Is(err, ErrInvalidProof) {
		t.Errorf("another slot: Verify = %v, want ErrInvalidProof", err)
	}
	proof[0][0]++
	if err := Verify(root, 5, &proof); !errors.Is(err, ErrInvalidProof) {
		t.Errorf("another secret: Verify = %v, want ErrInvalidProof", err)
	}
}
