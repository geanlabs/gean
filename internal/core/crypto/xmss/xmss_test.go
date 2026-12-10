package xmss

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"math"
	"os"
	"path/filepath"
	"testing"
)

var update = flag.Bool("update", false, "rewrite testdata/scheme_vector.json from this build")

// TestXMSS shares one key between its subtests, as deriving one takes seconds. Each subtest signs
// at its own leaf, as a leaf signs only once.
func TestXMSS(t *testing.T) {
	seed := [32]byte{'g', 'e', 'a', 'n'}
	key, err := SecretKeyFromSeed(seed)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(key.Close)
	publicKey, err := key.PublicKey()
	if err != nil {
		t.Fatal(err)
	}

	t.Run("sign and verify", func(t *testing.T) {
		// The leaf spans two bytes, so LeafIndex decodes more than the first.
		const leaf = 1<<15 + 7
		message := [32]byte{0x42}
		signature, err := key.Sign(leaf, message)
		if err != nil {
			t.Fatal(err)
		}
		if got := LeafIndex(signature); got != leaf {
			t.Fatalf("LeafIndex = %d, want %d", got, leaf)
		}

		tests := []struct {
			name    string
			leaf    uint64
			message [32]byte
			valid   bool
		}{
			{"valid", leaf, message, true},
			{"another leaf", leaf + 1, message, false},
			{"another message", leaf, [32]byte{0x43}, false},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				err := Verify(publicKey, tt.leaf, tt.message, signature)
				if tt.valid && err != nil {
					t.Fatalf("Verify = %v, want nil", err)
				}
				if !tt.valid && !errors.Is(err, ErrInvalidSignature) {
					t.Fatalf("Verify = %v, want ErrInvalidSignature", err)
				}
			})
		}

		if _, err := key.Sign(math.MaxUint32+1, message); err == nil {
			t.Fatal("Sign past the 32 bits a signature carries succeeded")
		}
	})

	// Derivation and signing are deterministic, so this fails only when a leanVM upgrade changes
	// the scheme, which would invalidate every genesis key.
	t.Run("known answer", func(t *testing.T) {
		signature, err := key.Sign(7, seed)
		if err != nil {
			t.Fatal(err)
		}
		type vector struct {
			PublicKey string `json:"publicKey"`
			Signature string `json:"signature"`
		}
		got := vector{hex.EncodeToString(publicKey[:]), hex.EncodeToString(signature[:])}
		path := filepath.Join("testdata", "scheme_vector.json")

		if *update {
			data, err := json.MarshalIndent(got, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, append(data, '\n'), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var want vector
		if err := json.Unmarshal(data, &want); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("the scheme changed: the key or signature differs from %s; after a deliberate "+
				"leanVM bump, rerun with -run 'TestXMSS/known_answer' -update", path)
		}
	})
}
