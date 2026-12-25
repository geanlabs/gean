package bls

import (
	"errors"
	"testing"

	blst "github.com/supranational/blst/bindings/go"
)

func sign(t *testing.T, seed byte, message [32]byte) (*PublicKey, *blst.P2Affine) {
	t.Helper()
	secret := blst.KeyGen(append(make([]byte, 31), seed))
	key, err := ParsePublicKey([48]byte(new(blst.P1Affine).From(secret).Compress()))
	if err != nil {
		t.Fatal(err)
	}
	return key, new(blst.P2Affine).Sign(secret, message[:], domainSeparationTag)
}

func TestVerify(t *testing.T) {
	message := [32]byte{1}
	key1, signature1 := sign(t, 1, message)
	key2, signature2 := sign(t, 2, message)
	var sum blst.P2Aggregate
	sum.Aggregate([]*blst.P2Affine{signature1, signature2}, false)
	single, both := [96]byte(signature1.Compress()), [96]byte(sum.ToAffine().Compress())
	infinity := [96]byte{0xc0}
	for _, tt := range []struct {
		name      string
		keys      []*PublicKey
		message   [32]byte
		signature [96]byte
		want      error
	}{
		{"one key", []*PublicKey{key1}, message, single, nil},
		{"two keys", []*PublicKey{key1, key2}, message, both, nil},
		{"another message", []*PublicKey{key1}, [32]byte{2}, single, ErrInvalidSignature},
		{"another key", []*PublicKey{key2}, message, single, ErrInvalidSignature},
		{"a key is missing", []*PublicKey{key1}, message, both, ErrInvalidSignature},
		{"infinity", []*PublicKey{key1}, message, infinity, ErrInvalidSignature},
		{"not a point", []*PublicKey{key1}, message, [96]byte{}, ErrInvalidSignature},
		{"no keys", nil, message, infinity, errNoPublicKeys},
	} {
		if err := Verify(tt.keys, tt.message, tt.signature); !errors.Is(err, tt.want) {
			t.Errorf("%s: %v, want %v", tt.name, err, tt.want)
		}
	}
}

func TestParsePublicKey(t *testing.T) {
	// The point with x = 4 is on the curve but not in the subgroup.
	for _, compressed := range [][48]byte{{}, {0xc0}, {0x40}, {0x80, 47: 4}} {
		if _, err := ParsePublicKey(compressed); !errors.Is(err, ErrInvalidPublicKey) {
			t.Errorf("%x: %v, want %v", compressed, err, ErrInvalidPublicKey)
		}
	}
	if new(blst.P1Affine).Uncompress(append([]byte{0x80}, append(make([]byte, 46), 4)...)) == nil {
		t.Error("x = 4 is not on the curve")
	}
}

func TestAggregateSignatures(t *testing.T) {
	message := [32]byte{1}
	key1, signature1 := sign(t, 1, message)
	key2, signature2 := sign(t, 2, message)
	both, err := AggregateSignatures([][96]byte{[96]byte(signature1.Compress()), [96]byte(signature2.Compress())})
	if err == nil {
		err = Verify([]*PublicKey{key1, key2}, message, both)
	}
	if err != nil {
		t.Error(err)
	}
	if none, err := AggregateSignatures(nil); err != nil || none != [96]byte{0xc0} {
		t.Errorf("of none: %x, %v", none, err)
	}
	if _, err := AggregateSignatures([][96]byte{{}}); !errors.Is(err, ErrInvalidSignature) {
		t.Errorf("of what is no signature: %v", err)
	}
}
