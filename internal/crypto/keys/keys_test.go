package keys

import (
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	leanpq "leanvm.org/go"

	"github.com/geanlabs/gean/internal/core/crypto/bls"
	"github.com/geanlabs/gean/internal/core/crypto/xmss"
	"github.com/geanlabs/gean/internal/crypto/vrf"
	"github.com/geanlabs/gean/internal/types"
	"github.com/geanlabs/gean/testing/testkeys"
)

func bytes32(t *testing.T, text string) [32]byte {
	t.Helper()
	b, err := hex.DecodeString(text)
	if err != nil {
		t.Fatal(err)
	}
	return [32]byte(b)
}

// The keystores are the vectors of ERC-8519.
const (
	vectorSeed   = "78897286a417216b2c8fed7023496767bff03e25ce194c3c8123ab1a93feaed1"
	vectorPubkey = "a981d7cfc5f9ca875237a6beb0db78ecc00eb892783b39ff49d3bd750b317fb11a4c1b5d14cf2666"
	vectorSalt   = "d4e56740f876aef8c010b86a40d5f56745a118d0906a34e69aec8c0db1cb8fa3"
	vectorScrypt = `{"crypto":{"kdf":{"function":"scrypt","params":{"dklen":64,"n":262144,"r":8,"p":1,"salt":"` + vectorSalt + `"},"message":""},
		"checksum":{"function":"sha256","params":{},"message":"94729b1baa92f72f74cebcb4e1b1ee188a69bc1bcd889975a29a94242ef80b14"},
		"cipher":{"function":"aes-256-ctr","params":{"iv":"264daa3f303d7259501c93d997d84fe6"},"message":"418939abcc4966a0a8e8a9963704429ba647c66579fe594b08964fa5dbce5fb2"}},
		"description":"","scheme":"leanxmss","pubkey":"` + vectorPubkey + `","path":"m/5326/3600/1/0/0","uuid":"8c5b9f4a-2f0e-4b6d-9a3c-1e7d5f2b8a60","version":5}`
	vectorPBKDF2 = `{"crypto":{"kdf":{"function":"pbkdf2","params":{"dklen":64,"c":262144,"prf":"hmac-sha256","salt":"` + vectorSalt + `"},"message":""},
		"checksum":{"function":"sha256","params":{},"message":"3f25c8415d8756af1a0ee87d01b0b3adfb1b5df854dbc3b0115bc31e9024db7b"},
		"cipher":{"function":"aes-256-ctr","params":{"iv":"264daa3f303d7259501c93d997d84fe6"},"message":"8e4864769eed6c16d233a8f0a3ae8b273d0369f9acc79a562d171ab1b132e1b8"}},
		"description":"","scheme":"leanxmss","pubkey":"` + vectorPubkey + `","path":"m/5326/3600/1/0/0","uuid":"3e1f7a92-6c4d-4b8e-b5a1-9d2c0f6e7b34","version":5}`
)

func TestOpenKeystore(t *testing.T) {
	password, _ := hex.DecodeString("7465737470617373776f7264f09f9491")
	// ERC-8519 had this checksum when it did not cover the public key.
	old := strings.Replace(vectorPBKDF2, "3f25c8415d8756af1a0ee87d01b0b3adfb1b5df854dbc3b0115bc31e9024db7b",
		"a205b2c54f55e442302f1b9757abdb17e218c19ec0c507c15bcaea08022c0168", 1)
	for name, vector := range map[string]string{"scrypt": vectorScrypt, "pbkdf2": vectorPBKDF2, "old checksum": old} {
		publicKey, seed, err := openKeystore([]byte(vector), password)
		if err != nil || hex.EncodeToString(seed[:]) != vectorSeed || hex.EncodeToString(publicKey[:]) != vectorPubkey {
			t.Errorf("%s: seed %x of %x, %v", name, seed, publicKey, err)
		}
	}
	if _, _, err := openKeystore([]byte(vectorPBKDF2), []byte("other")); !errors.Is(err, ErrPassword) {
		t.Errorf("another password: %v, want %v", err, ErrPassword)
	}
	for _, change := range [][2]string{
		{`"version":5`, `"version":4`}, {"leanxmss", "bls"}, {`"pubkey":"a9`, `"pubkey":"`}, {`"pubkey":"a9`, `"pubkey":"a8`}, {"aes-256-ctr", "aes-128-ctr"},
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

// These are the vectors of EIP-2335.
const (
	blsSecret = "000000000019d6689c085ae165831e934ff763ae46a2a6c172b3f1b60a8ce26f"
	blsPubkey = "9612d7a727c9d0a22e185a1c768478dfe919cada9266988cb32359c11f2b7b27f4ae4040902382ae2910c15e2b420d07"
	blsScrypt = `{"crypto":{"kdf":{"function":"scrypt","params":{"dklen":32,"n":262144,"p":1,"r":8,"salt":"` + vectorSalt + `"},"message":""},
		"checksum":{"function":"sha256","params":{},"message":"d2217fe5f3e9a1e34581ef8a78f7c9928e436d36dacc5e846690a5581e8ea484"},
		"cipher":{"function":"aes-128-ctr","params":{"iv":"264daa3f303d7259501c93d997d84fe6"},"message":"06ae90d55fe0a6e9c5c3bc5b170827b2e5cce3929ed3f116c2811e6366dfe20f"}},
		"pubkey":"` + blsPubkey + `","path":"m/12381/60/3141592653/589793238","uuid":"1d85ae20-35c5-4611-98e8-aa14a633906f","version":4}`
	blsPBKDF2 = `{"crypto":{"kdf":{"function":"pbkdf2","params":{"dklen":32,"c":262144,"prf":"hmac-sha256","salt":"` + vectorSalt + `"},"message":""},
		"checksum":{"function":"sha256","params":{},"message":"8a9f5d9912ed7e75ea794bc5a89bca5f193721d30868ade6f73043c6ea6febf1"},
		"cipher":{"function":"aes-128-ctr","params":{"iv":"264daa3f303d7259501c93d997d84fe6"},"message":"cee03fde2af33149775b7223e7845e4fb2c8ae1792e5f99fe9ecf474cc8c16ad"}},
		"pubkey":"` + blsPubkey + `","path":"m/12381/60/0/0","uuid":"64625def-3331-4eea-ab6f-782f3ed16a83","version":4}`
)

func TestOpenBLSKeystore(t *testing.T) {
	const password = "𝔱𝔢𝔰𝔱𝔭𝔞𝔰𝔰𝔴𝔬𝔯𝔡🔑"
	want, err := bls.ParseSecretKey(bytes32(t, blsSecret))
	if err != nil {
		t.Fatal(err)
	}
	for name, vector := range map[string]string{"scrypt": blsScrypt, "pbkdf2": blsPBKDF2} {
		publicKey, secret, err := openBLSKeystore([]byte(vector), []byte(password))
		if err != nil || hex.EncodeToString(publicKey[:]) != blsPubkey || secret.Sign([32]byte{1}) != want.Sign([32]byte{1}) {
			t.Errorf("%s: key %x, %v", name, publicKey, err)
		}
	}
	if _, _, err := openBLSKeystore([]byte(blsPBKDF2), []byte("\x00testpass\x1f\u0085word🔑\x7f")); err != nil {
		t.Errorf("with control codes: %v", err)
	}
	if _, _, err := openBLSKeystore([]byte(blsPBKDF2), []byte("other")); !errors.Is(err, ErrPassword) {
		t.Errorf("another password: %v, want %v", err, ErrPassword)
	}
	for _, change := range [][2]string{
		{`"version":4`, `"version":5`}, {`"version":4`, `"version":4,"scheme":"leanxmss"`}, {`"pubkey":"96`, `"pubkey":"`},
		{`"pubkey":"96`, `"pubkey":"97`}, {"aes-128-ctr", "aes-256-ctr"}, {`"dklen":32`, `"dklen":64`},
	} {
		changed := strings.Replace(blsPBKDF2, change[0], change[1], 1)
		if changed == blsPBKDF2 {
			t.Fatalf("nothing to change for %q", change[0])
		}
		if _, _, err := openBLSKeystore([]byte(changed), []byte(password)); err == nil {
			t.Errorf("%s instead of %s: opened", change[1], change[0])
		}
	}
}

func TestLoadBLS(t *testing.T) {
	dir := t.TempDir()
	keysDir, secretsDir := filepath.Join(dir, "keys"), filepath.Join(dir, "secrets")
	if _, err := LoadBLS(t.Context(), keysDir, secretsDir); err == nil {
		t.Error("loaded keys from an empty directory")
	}
	want := map[types.BLSPubkey]bool{}
	for i := range 3 {
		want[testkeys.WriteBLS(t, keysDir, secretsDir, [32]byte{31: byte(i + 1)})] = true
	}
	loaded, err := LoadBLS(t.Context(), keysDir, secretsDir)
	if err != nil || len(loaded) != 3 {
		t.Fatalf("%d keys, %v", len(loaded), err)
	}
	for _, key := range loaded {
		if !want[key.PublicKey] || key.Secret.PublicKey() != key.PublicKey {
			t.Errorf("key %x", key.PublicKey)
		}
	}
	first := filepath.Join(keysDir, fmt.Sprintf("0x%x", loaded[0].PublicKey))
	secret := filepath.Join(secretsDir, filepath.Base(first))
	if err := errors.Join(os.CopyFS(first+"00", os.DirFS(first)), os.Link(secret, secret+"00")); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadBLS(t.Context(), keysDir, secretsDir); err == nil || !strings.Contains(err.Error(), "another keystore") {
		t.Errorf("one key twice: %v", err)
	}
	if err := os.Remove(secret); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadBLS(t.Context(), keysDir, secretsDir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("without a password: %v", err)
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

func TestLoad(t *testing.T) {
	dir := t.TempDir()
	o := Options{
		KeysDir: filepath.Join(dir, "keys"), SecretsDir: filepath.Join(dir, "secrets"), CacheDir: filepath.Join(dir, "cache"),
		Leaves: Range{0, 2047}, Slots: Range{0, 63},
	}
	if _, err := Load(t.Context(), o); err == nil {
		t.Error("loaded no keys, want an error")
	}
	want := map[xmss.PublicKey]bool{}
	for account := range 2 {
		publicKey, _ := testkeys.Write(t, o.KeysDir, o.SecretsDir, [32]byte{byte(account)}, o.Leaves.Last, o.Slots.Last)
		want[publicKey] = true
	}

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

func TestRecordSizes(t *testing.T) {
	// eth2-val-tools' table of record sizes.
	full := Range{0, 1<<32 - 1}
	for _, tt := range []struct {
		r          Range
		xmss, vrfs int
	}{{Range{0, 65535}, 1288, 10288}, {Range{0, 1048575}, 20488, 41008}, {full, 8 + 20<<22, 40 + 8 + 40<<16}} {
		if got := xmssRecord(tt.r); got != tt.xmss {
			t.Errorf("XMSS record over %v: %d bytes, want %d", tt.r, got, tt.xmss)
		}
		if got := vrfRecord(tt.r); got != tt.vrfs {
			t.Errorf("VRF record over %v: %d bytes, want %d", tt.r, got, tt.vrfs)
		}
	}
}

func TestKeystoreAccount(t *testing.T) {
	if n, ok := keystoreAccount([]byte(vectorScrypt)); !ok || n != 0 {
		t.Errorf("vector: account %d, %v", n, ok)
	}
	if n, ok := keystoreAccount([]byte(`{"path":"m/5326/3600/708091751/0/44616"}`)); !ok || n != 44616 {
		t.Errorf("account %d, %v, want 44616", n, ok)
	}
	for _, path := range []string{"", "m/5326/3600/1/1/0", "m/12381/3600/0/0/0", "m/5326/3600/1/0", "m/5326/3600/1/0/x", "m/5326/3600/1/0/4294967296"} {
		if n, ok := keystoreAccount([]byte(`{"path":"` + path + `"}`)); ok {
			t.Errorf("%q: account %d", path, n)
		}
	}
}

// writeKeystore writes the keystore of an account at the ERC-8517 path of its number, and returns the
// account's seeds.
func writeKeystore(t *testing.T, o Options, n uint32) (xmssSeed, vrfSeed [32]byte) {
	t.Helper()
	account := [32]byte{byte(n)}
	publicKey, _ := testkeys.Write(t, o.KeysDir, o.SecretsDir, account, o.Leaves.Last, o.Slots.Last)
	file := filepath.Join(o.KeysDir, fmt.Sprintf("0x%x", publicKey), "voting-keystore.json")
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	data = []byte(strings.Replace(string(data), `"version":5`, fmt.Sprintf(`"path":"m/5326/3600/1/0/%d","version":5`, n), 1))
	if err := os.WriteFile(file, data, 0o600); err != nil {
		t.Fatal(err)
	}
	xmssSeed, vrfSeed, err = seeds(account)
	if err != nil {
		t.Fatal(err)
	}
	return xmssSeed, vrfSeed
}

func TestLoadNetworkCaches(t *testing.T) {
	dir := t.TempDir()
	o := Options{
		KeysDir: filepath.Join(dir, "keys"), SecretsDir: filepath.Join(dir, "secrets"), CacheDir: filepath.Join(dir, "cache"),
		Leaves: Range{0, 2047}, Slots: Range{0, 63}, XMSSCache: filepath.Join(dir, "set.xmss"), VRFCache: filepath.Join(dir, "set.vrf"),
	}
	// The files have a record at the offset of each account, and none before them.
	xmssFile, err := os.Create(o.XMSSCache)
	if err != nil {
		t.Fatal(err)
	}
	vrfFile, err := os.Create(o.VRFCache)
	if err != nil {
		t.Fatal(err)
	}
	roots := map[xmss.PublicKey][40]byte{}
	for _, n := range []uint32{1, 3} {
		xmssSeed, vrfSeed := writeKeystore(t, o, n)
		secret, err := xmss.SecretKeyFromSeed(xmssSeed, o.Leaves.First, o.Leaves.Last)
		if err != nil {
			t.Fatal(err)
		}
		publicKey, err := secret.PublicKey()
		if err != nil {
			t.Fatal(err)
		}
		cache, err := secret.Cache()
		secret.Close()
		if err != nil || len(cache) != xmssRecord(o.Leaves) {
			t.Fatalf("XMSS cache of %d bytes, %v", len(cache), err)
		}
		if _, err := xmssFile.WriteAt(cache, int64(n)*int64(len(cache))); err != nil {
			t.Fatal(err)
		}
		proofs, err := leanpq.VrfKeyFromSeedPruned(vrfSeed, o.Slots.First, o.Slots.Last)
		if err != nil {
			t.Fatal(err)
		}
		root, err := proofs.Root()
		if err != nil {
			t.Fatal(err)
		}
		cache, err = proofs.CacheBytes()
		proofs.Close()
		record := append(root[:], cache...)
		if err != nil || len(record) != vrfRecord(o.Slots) {
			t.Fatalf("VRF record of %d bytes, %v", len(record), err)
		}
		if _, err := vrfFile.WriteAt(record, int64(n)*int64(len(record))); err != nil {
			t.Fatal(err)
		}
		roots[publicKey] = root
	}
	if err := errors.Join(xmssFile.Close(), vrfFile.Close()); err != nil {
		t.Fatal(err)
	}

	check := func(when string, o Options) {
		t.Helper()
		keys, err := Load(t.Context(), o)
		if err != nil || len(keys) != 2 {
			t.Fatalf("%s: %d keys, %v", when, len(keys), err)
		}
		for _, key := range keys {
			defer key.Close()
			signature, err := key.XMSS.Sign(1500, xmss.Message{1})
			if err != nil {
				t.Fatal(err)
			}
			if err := xmss.Verify(key.PublicKey, xmss.Message{1}, signature); err != nil {
				t.Errorf("%s: %v", when, err)
			}
			root, err := key.VRF.Root()
			if err != nil || root != roots[key.PublicKey] {
				t.Errorf("%s: VRF root %x, %v, want %x", when, root, err, roots[key.PublicKey])
			}
			proof, err := key.VRF.Proof(40)
			if err != nil {
				t.Fatal(err)
			}
			if err := vrf.Verify(root, 40, &proof); err != nil {
				t.Errorf("%s: %v", when, err)
			}
		}
	}
	check("from files", o)
	fileURL := o
	fileURL.CacheDir, fileURL.XMSSCache, fileURL.VRFCache = filepath.Join(dir, "cache1"), "file://"+o.XMSSCache, "file://"+o.VRFCache
	check("by file URL", fileURL)
	if caches, err := filepath.Glob(filepath.Join(o.CacheDir, "*.xmss")); err != nil || len(caches) != 2 {
		t.Errorf("kept caches %v, %v", caches, err)
	}

	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		http.ServeFile(w, r, filepath.Join(dir, filepath.Base(r.URL.Path)))
	}))
	defer server.Close()
	byURL := o
	byURL.CacheDir, byURL.XMSSCache, byURL.VRFCache = filepath.Join(dir, "cache2"), server.URL+"/set.xmss", server.URL+"/set.vrf"
	check("by URL", byURL)
	if got := requests.Load(); got != 4 {
		t.Errorf("%d requests, want a record of each kind for each key", got)
	}

	// A record that is damaged, or that a file does not have, is derived.
	data, err := os.ReadFile(o.XMSSCache)
	if err != nil {
		t.Fatal(err)
	}
	data[xmssRecord(o.Leaves)+20]++
	if err := os.WriteFile(o.XMSSCache, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(o.VRFCache, int64(3*vrfRecord(o.Slots))); err != nil {
		t.Fatal(err)
	}
	o.CacheDir = filepath.Join(dir, "cache3")
	check("with a damaged record and one missing", o)

	// So is one of a file that cannot be read, so that keys sign without it.
	for i, location := range []string{filepath.Join(dir, "none"), server.URL + "/none", "http://127.0.0.1:0/none"} {
		o.CacheDir, o.XMSSCache, o.VRFCache = filepath.Join(dir, fmt.Sprintf("none%d", i)), location, location
		check("without "+location, o)
	}
}
