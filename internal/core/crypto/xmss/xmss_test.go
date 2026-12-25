package xmss

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"testing"
)

var update = flag.Bool("update", false, "rewrite testdata/scheme_vector.json from this build")

// Each subtest signs at its own leaf, as a leaf signs only once.
func TestXMSS(t *testing.T) {
	seed := [32]byte{'g', 'e', 'a', 'n'}
	key, err := SecretKeyFromSeed(seed, 0, 7)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(key.Close)
	publicKey, err := key.PublicKey()
	if err != nil {
		t.Fatal(err)
	}

	t.Run("sign and verify", func(t *testing.T) {
		const leaf = 3
		message := Message{0x42}
		signature, err := key.Sign(leaf, message)
		if err != nil {
			t.Fatal(err)
		}
		if err := Verify(publicKey, message, signature); err != nil {
			t.Fatalf("Verify = %v, want nil", err)
		}
		anotherLeaf := signature
		anotherLeaf[3]++ // the last byte of the big-endian leaf index
		for _, tt := range []struct {
			name      string
			message   Message
			signature Signature
		}{
			{"another leaf", message, anotherLeaf},
			{"another message", Message{0x43}, signature},
		} {
			if err := Verify(publicKey, tt.message, tt.signature); !errors.Is(err, ErrInvalidSignature) {
				t.Errorf("%s: Verify = %v, want ErrInvalidSignature", tt.name, err)
			}
		}
		if _, err := key.Sign(8, message); err == nil {
			t.Error("Sign past the key's last leaf succeeded")
		}
	})

	// Derivation and signing are deterministic, so this fails only when a leanVM upgrade changes
	// the scheme, which would invalidate every genesis key.
	t.Run("known answer", func(t *testing.T) {
		signature, err := key.Sign(7, Message{})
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
