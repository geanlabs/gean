// Package testkeys writes validators' keystores for tests.
package testkeys

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/pbkdf2"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/geanlabs/gean/internal/core/crypto/bls"
	"github.com/geanlabs/gean/internal/core/crypto/xmss"
	"github.com/geanlabs/gean/internal/crypto/vrf"
)

// Write writes the keystore of an account seed and its password, for keys over the first leaves and slots.
// It returns what the validator is registered with.
func Write(t testing.TB, keysDir, secretsDir string, account [32]byte, lastLeaf, lastSlot uint32) (publicKey xmss.PublicKey, vrfRoot [40]byte) {
	t.Helper()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	seed, err := hkdf.Expand(sha256.New, account[:], "leanXMSS key", 32)
	check(err)
	secret, err := xmss.SecretKeyFromSeed([32]byte(seed), 0, lastLeaf)
	check(err)
	defer secret.Close()
	publicKey, err = secret.PublicKey()
	check(err)
	seed, err = hkdf.Expand(sha256.New, account[:], "VRF key", 32)
	check(err)
	proofs, err := vrf.KeyFromSeed([32]byte(seed), 0, lastSlot)
	check(err)
	defer proofs.Close()
	vrfRoot, err = proofs.Root()
	check(err)

	write(t, keysDir, secretsDir, publicKey[:], account, 32, publicKey[:], `,"scheme":"leanxmss","version":5`)
	return publicKey, vrfRoot
}

// WriteBLS writes the keystore of a BLS secret key and its password. It returns the public key.
func WriteBLS(t testing.TB, keysDir, secretsDir string, encoded [32]byte) (publicKey [48]byte) {
	t.Helper()
	secret, err := bls.ParseSecretKey(encoded)
	if err != nil {
		t.Fatal(err)
	}
	publicKey = secret.PublicKey()
	write(t, keysDir, secretsDir, publicKey[:], encoded, 16, nil, `,"version":4`)
	return publicKey
}

// write writes the keystore of a secret, encrypted with a key of a size, and its password. The checksum is also of
// the bytes covered. The rest is the keystore's other fields.
func write(t testing.TB, keysDir, secretsDir string, publicKey []byte, secret [32]byte, keySize int, covered []byte, rest string) {
	t.Helper()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	derived, err := pbkdf2.Key(sha256.New, "secret", []byte{1}, 1, 2*keySize)
	check(err)
	block, err := aes.NewCipher(derived[:keySize])
	check(err)
	var encrypted [32]byte
	cipher.NewCTR(block, make([]byte, aes.BlockSize)).XORKeyStream(encrypted[:], secret[:])
	checksum := sha256.Sum256(slices.Concat(derived[keySize:2*keySize], encrypted[:], covered))
	keystore := fmt.Sprintf(`{"crypto":{"kdf":{"function":"pbkdf2","params":{"dklen":%d,"c":1,"prf":"hmac-sha256","salt":"01"}},
		"checksum":{"function":"sha256","message":"%x"},"cipher":{"function":"aes-%d-ctr","params":{"iv":"%032x"},"message":"%x"}},
		"pubkey":"%x"%s}`, 2*keySize, checksum, 8*keySize, 0, encrypted, publicKey, rest)
	name := fmt.Sprintf("0x%x", publicKey)
	check(os.MkdirAll(filepath.Join(keysDir, name), 0o700))
	check(os.MkdirAll(secretsDir, 0o700))
	check(os.WriteFile(filepath.Join(keysDir, name, "voting-keystore.json"), []byte(keystore), 0o600))
	check(os.WriteFile(filepath.Join(secretsDir, name), []byte("secret\n"), 0o600))
}
