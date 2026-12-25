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
	"testing"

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

	derived, err := pbkdf2.Key(sha256.New, "secret", []byte{1}, 1, 64)
	check(err)
	block, err := aes.NewCipher(derived[:32])
	check(err)
	var encrypted [32]byte
	cipher.NewCTR(block, make([]byte, aes.BlockSize)).XORKeyStream(encrypted[:], account[:])
	checksum := sha256.Sum256(append(derived[32:64:64], encrypted[:]...))
	keystore := fmt.Sprintf(`{"crypto":{"kdf":{"function":"pbkdf2","params":{"dklen":64,"c":1,"prf":"hmac-sha256","salt":"01"}},
		"checksum":{"function":"sha256","message":"%x"},"cipher":{"function":"aes-256-ctr","params":{"iv":"%032x"},"message":"%x"}},
		"scheme":"leanxmss","pubkey":"%x","version":5}`, checksum, 0, encrypted, publicKey)
	name := fmt.Sprintf("0x%x", publicKey)
	check(os.MkdirAll(filepath.Join(keysDir, name), 0o700))
	check(os.MkdirAll(secretsDir, 0o700))
	check(os.WriteFile(filepath.Join(keysDir, name, "voting-keystore.json"), []byte(keystore), 0o600))
	check(os.WriteFile(filepath.Join(secretsDir, name), []byte("secret\n"), 0o600))
	return publicKey, vrfRoot
}
