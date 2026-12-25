package keys

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/geanlabs/gean/internal/core/crypto/xmss"
	"github.com/geanlabs/gean/internal/crypto/vrf"
)

func bytes32(t *testing.T, text string) [32]byte {
	t.Helper()
	b, err := hex.DecodeString(text)
	if err != nil {
		t.Fatal(err)
	}
	return [32]byte(b)
}

// The keystores and seeds are the vectors of eth2-val-tools, which makes the devnets' keys.
const (
	vectorSeed   = "78897286a417216b2c8fed7023496767bff03e25ce194c3c8123ab1a93feaed1"
	vectorPubkey = "2800e8e0ff40c6fe75454b44d343a50f126e1d06a7bf79c61f70c4fa58f1ada34499a949a72a7b58"
	vectorSalt   = "d4e56740f876aef8c010b86a40d5f56745a118d0906a34e69aec8c0db1cb8fa3"
	vectorScrypt = `{"crypto":{"kdf":{"function":"scrypt","params":{"dklen":64,"n":262144,"r":8,"p":1,"salt":"` + vectorSalt + `"},"message":""},
		"checksum":{"function":"sha256","params":{},"message":"beacf7fc11c7cc9d51031d749e111ba5fcbd0d7afc7e4bac9d071b4deb3a1003"},
		"cipher":{"function":"aes-256-ctr","params":{"iv":"264daa3f303d7259501c93d997d84fe6"},"message":"418939abcc4966a0a8e8a9963704429ba647c66579fe594b08964fa5dbce5fb2"}},
		"description":"","scheme":"leanxmss","pubkey":"` + vectorPubkey + `","path":"m/5326/3600/1/0/0","uuid":"8c5b9f4a-2f0e-4b6d-9a3c-1e7d5f2b8a60","version":5}`
	vectorPBKDF2 = `{"crypto":{"kdf":{"function":"pbkdf2","params":{"dklen":64,"c":262144,"prf":"hmac-sha256","salt":"` + vectorSalt + `"},"message":""},
		"checksum":{"function":"sha256","params":{},"message":"a205b2c54f55e442302f1b9757abdb17e218c19ec0c507c15bcaea08022c0168"},
		"cipher":{"function":"aes-256-ctr","params":{"iv":"264daa3f303d7259501c93d997d84fe6"},"message":"8e4864769eed6c16d233a8f0a3ae8b273d0369f9acc79a562d171ab1b132e1b8"}},
		"description":"","scheme":"leanxmss","pubkey":"` + vectorPubkey + `","path":"m/5326/3600/1/0/0","uuid":"3e1f7a92-6c4d-4b8e-b5a1-9d2c0f6e7b34","version":5}`
)

func TestOpenKeystore(t *testing.T) {
	password, _ := hex.DecodeString("7465737470617373776f7264f09f9491")
	for name, vector := range map[string]string{"scrypt": vectorScrypt, "pbkdf2": vectorPBKDF2} {
		publicKey, seed, err := openKeystore([]byte(vector), password)
		if err != nil || hex.EncodeToString(seed[:]) != vectorSeed || hex.EncodeToString(publicKey[:]) != vectorPubkey {
			t.Errorf("%s: seed %x of %x, %v", name, seed, publicKey, err)
		}
	}
	if _, _, err := openKeystore([]byte(vectorPBKDF2), []byte("other")); !errors.Is(err, ErrPassword) {
		t.Errorf("another password: %v, want %v", err, ErrPassword)
	}
	for _, change := range [][2]string{
		{`"version":5`, `"version":4`}, {"leanxmss", "bls"}, {`"pubkey":"28`, `"pubkey":"`}, {"aes-256-ctr", "aes-128-ctr"},
		{`"dklen":64`, `"dklen":32`}, {`"c":262144`, `"c":0`}, {`"c":262144`, `"c":99999999999`}, {"hmac-sha256", "hmac-sha512"},
		{`"pbkdf2"`, `"argon2"`}, {`"iv":"26`, `"iv":"`}, {`"message":"8e`, `"message":"`}, {`"message":"8e`, `"message":"zz`},
		{`"message":"8e`, `"message":"00`}, {`"function":"sha256"`, `"function":"sha512"`},
	} {
		changed := strings.Replace(vectorPBKDF2, change[0], change[1], 1)
		if changed == vectorPBKDF2 {
			t.Fatalf("nothing to change for %q", change[0])
		}
		if _, _, err := openKeystore([]byte(changed), password); err == nil {
			t.Errorf("%s instead of %s: opened", change[1], change[0])
		}
	}
	for _, params := range []string{`"n":262143`, `"n":0`, `"n":1073741824`} {
		if _, _, err := openKeystore([]byte(strings.Replace(vectorScrypt, `"n":262144`, params, 1)), password); err == nil {
			t.Errorf("scrypt with %s: opened", params)
		}
	}
}

func TestSeeds(t *testing.T) {
	for _, tt := range [][3]string{
		{vectorSeed, "aa81fb7ad2abaadad451a643181480e0c96b3edbfd71a09aea5fe5032072227e", "e5048c4e07939596458c5b78ce63143c8ba44d228254ab5d8e8325349d740b42"},
		{"467efb6bfc0ee03abf8895395464b3b44600de04dd19d1454ca105ddccc3d0c6", "3379ba16de185155bdb07f291453a6bd7892c2ec2bd18ee4133d849a38b29ca6", "44c79c2244df1d8e6b4b30393e223681ed1e6f60c8d74640a63dcd7841b49ca6"},
	} {
		x, v, err := seeds(bytes32(t, tt[0]))
		if err != nil || hex.EncodeToString(x[:]) != tt[1] || hex.EncodeToString(v[:]) != tt[2] {
			t.Errorf("seeds of %s: %x and %x, %v", tt[0], x, v, err)
		}
	}
}

// writeKey writes the keystore of an account over a range of leaves, and returns its public key.
func writeKey(t *testing.T, o Options, account [32]byte) xmss.PublicKey {
	t.Helper()
	xmssSeed, _, err := seeds(account)
	if err != nil {
		t.Fatal(err)
	}
	key, err := xmss.SecretKeyFromSeed(xmssSeed, o.Leaves.First, o.Leaves.Last)
	if err != nil {
		t.Fatal(err)
	}
	defer key.Close()
	publicKey, err := key.PublicKey()
	if err != nil {
		t.Fatal(err)
	}
	derived, err := pbkdf2.Key(sha256.New, "secret", []byte{1}, 1, 64)
	if err != nil {
		t.Fatal(err)
	}
	block, err := aes.NewCipher(derived[:32])
	if err != nil {
		t.Fatal(err)
	}
	var encrypted [32]byte
	cipher.NewCTR(block, make([]byte, 16)).XORKeyStream(encrypted[:], account[:])
	checksum := sha256.Sum256(append(derived[32:64:64], encrypted[:]...))
	text := fmt.Sprintf(`{"crypto":{"kdf":{"function":"pbkdf2","params":{"dklen":64,"c":1,"prf":"hmac-sha256","salt":"01"}},
		"checksum":{"function":"sha256","message":"%x"},"cipher":{"function":"aes-256-ctr","params":{"iv":"%032x"},"message":"%x"}},
		"scheme":"leanxmss","pubkey":"%x","version":5}`, checksum, 0, encrypted, publicKey)
	name := fmt.Sprintf("0x%x", publicKey)
	for path, content := range map[string]string{
		filepath.Join(o.KeysDir, name, "voting-keystore.json"): text,
		filepath.Join(o.SecretsDir, name):                      "secret\n",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return publicKey
}

func TestLoad(t *testing.T) {
	dir := t.TempDir()
	o := Options{
		KeysDir: filepath.Join(dir, "keys"), SecretsDir: filepath.Join(dir, "secrets"), CacheDir: filepath.Join(dir, "cache"),
		Leaves: Range{0, 2047}, Slots: Range{0, 63},
	}
	if _, err := Load(t.Context(), o); err == nil {
		t.Error("loaded no keys, want an error")
	}
	want := map[xmss.PublicKey]bool{writeKey(t, o, [32]byte{1}): true, writeKey(t, o, [32]byte{2}): true}

	check := func(when string) {
		t.Helper()
		keys, err := Load(t.Context(), o)
		if err != nil || len(keys) != 2 {
			t.Fatalf("%s: %d keys, %v", when, len(keys), err)
		}
		for _, key := range keys {
			defer key.Close()
			if !want[key.PublicKey] {
				t.Errorf("%s: unknown key %x", when, key.PublicKey)
			}
			signature, err := key.XMSS.Sign(1500, xmss.Message{1})
			if err != nil {
				t.Fatal(err)
			}
			if err := xmss.Verify(key.PublicKey, xmss.Message{1}, signature); err != nil {
				t.Errorf("%s: %v", when, err)
			}
			root, err := key.VRF.Root()
			if err != nil {
				t.Fatal(err)
			}
			proof, err := key.VRF.Proof(40)
			if err != nil {
				t.Fatal(err)
			}
			if err := vrf.Verify(root, 40, &proof); err != nil {
				t.Errorf("%s: %v", when, err)
			}
			if _, err := key.VRF.Proof(64); err == nil {
				t.Errorf("%s: proof for a slot outside the range", when)
			}
		}
	}
	check("first start")
	caches, err := filepath.Glob(filepath.Join(o.CacheDir, "*.xmss"))
	if err != nil || len(caches) != 2 {
		t.Fatalf("caches %v, %v", caches, err)
	}
	check("from the cache")
	if err := os.WriteFile(caches[0], []byte("damaged"), 0o600); err != nil {
		t.Fatal(err)
	}
	check("with a damaged cache")

	o.Leaves.Last = 1023
	if _, err := Load(t.Context(), o); err == nil || !strings.Contains(err.Error(), "range") {
		t.Errorf("over other leaves: %v, want an error about the range", err)
	}
}

func TestParseRange(t *testing.T) {
	if got, err := ParseRange("5:1048575"); err != nil || got != (Range{5, 1048575}) {
		t.Errorf("got %v, %v", got, err)
	}
	for _, text := range []string{"", "5", "5:", ":5", "5:4", "-1:4", "0:4294967296", "0:1:2"} {
		if got, err := ParseRange(text); err == nil {
			t.Errorf("%q: %v, want an error", text, got)
		}
	}
}
