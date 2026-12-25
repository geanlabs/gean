// Package keys reads validators' keys from ERC-8519 keystores.
package keys

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/pbkdf2"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/bits"
	"strings"

	"golang.org/x/crypto/scrypt"

	"github.com/geanlabs/gean/internal/core/crypto/xmss"
)

// ErrPassword is of a password that is not the keystore's, or a damaged keystore.
var ErrPassword = errors.New("wrong password, or damaged keystore")

// keystore is an ERC-8519 keystore: a validator's account seed, encrypted. It is like an EIP-2335
// keystore, but derives 64 bytes, encrypts with AES-256 instead of AES-128, and takes the password as it is.
type keystore struct {
	Crypto struct {
		KDF struct {
			Function string `json:"function"`
			Params   struct {
				DKLen int      `json:"dklen"`
				Salt  hexBytes `json:"salt"`
				// For PBKDF2:
				C   int    `json:"c"`
				PRF string `json:"prf"`
				// For scrypt:
				N int `json:"n"`
				R int `json:"r"`
				P int `json:"p"`
			} `json:"params"`
		} `json:"kdf"`
		Checksum struct {
			Function string   `json:"function"`
			Message  hexBytes `json:"message"`
		} `json:"checksum"`
		Cipher struct {
			Function string `json:"function"`
			Params   struct {
				IV hexBytes `json:"iv"`
			} `json:"params"`
			Message hexBytes `json:"message"`
		} `json:"cipher"`
	} `json:"crypto"`
	Scheme  string   `json:"scheme"`
	Pubkey  hexBytes `json:"pubkey"`
	Version int      `json:"version"`
}

// hexBytes is a hex string in JSON, with or without 0x.
type hexBytes []byte

func (b *hexBytes) UnmarshalText(text []byte) (err error) {
	*b, err = hex.DecodeString(strings.TrimPrefix(string(text), "0x"))
	return err
}

const (
	// A keystore needs at most this much work to open, as one could ask for any amount.
	maxIterations = 1 << 24
	maxScryptMem  = 1 << 30
)

// openKeystore returns the public key and the account seed of a keystore.
func openKeystore(data, password []byte) (publicKey xmss.PublicKey, seed [32]byte, err error) {
	var k keystore
	if err := json.Unmarshal(data, &k); err != nil {
		return publicKey, seed, err
	}
	kdf, params, encryption := k.Crypto.KDF, k.Crypto.KDF.Params, k.Crypto.Cipher
	switch {
	case k.Version != 5 || k.Scheme != "leanxmss":
		return publicKey, seed, fmt.Errorf("version %d and scheme %q, want 5 and leanxmss", k.Version, k.Scheme)
	case len(k.Pubkey) != len(publicKey):
		return publicKey, seed, fmt.Errorf("public key of %d bytes, want %d", len(k.Pubkey), len(publicKey))
	case k.Crypto.Checksum.Function != "sha256":
		return publicKey, seed, fmt.Errorf("unknown checksum %q", k.Crypto.Checksum.Function)
	case encryption.Function != "aes-256-ctr":
		return publicKey, seed, fmt.Errorf("unknown cipher %q", encryption.Function)
	case len(encryption.Message) != len(seed) || len(encryption.Params.IV) != aes.BlockSize:
		return publicKey, seed, errors.New("bad cipher message or iv")
	case params.DKLen != 64:
		return publicKey, seed, fmt.Errorf("dklen %d, want 64", params.DKLen)
	}

	var derived []byte
	switch kdf.Function {
	case "pbkdf2":
		if params.PRF != "hmac-sha256" || params.C < 1 || params.C > maxIterations {
			return publicKey, seed, fmt.Errorf("pbkdf2 with prf %q and c %d", params.PRF, params.C)
		}
		derived, err = pbkdf2.Key(sha256.New, string(password), params.Salt, params.C, params.DKLen)
	case "scrypt":
		n, r, p := params.N, params.R, params.P
		if n < 2 || bits.OnesCount(uint(n)) != 1 || r < 1 || r > 64 || p < 1 || p > 16 || n > maxScryptMem/(128*r) {
			return publicKey, seed, fmt.Errorf("scrypt with n %d, r %d and p %d", n, r, p)
		}
		derived, err = scrypt.Key(password, params.Salt, n, r, p, params.DKLen)
	default:
		err = fmt.Errorf("unknown kdf %q", kdf.Function)
	}
	if err != nil {
		return publicKey, seed, err
	}

	checksum := sha256.Sum256(append(derived[32:64:64], encryption.Message...))
	if subtle.ConstantTimeCompare(checksum[:], k.Crypto.Checksum.Message) != 1 {
		return publicKey, seed, ErrPassword
	}
	block, err := aes.NewCipher(derived[:32])
	if err != nil {
		return publicKey, seed, err
	}
	cipher.NewCTR(block, encryption.Params.IV).XORKeyStream(seed[:], encryption.Message)
	return xmss.PublicKey(k.Pubkey), seed, nil
}

// seeds returns the seeds of an account's XMSS and VRF keys, by ERC-8517.
func seeds(account [32]byte) (xmssSeed, vrfSeed [32]byte, err error) {
	x, err := hkdf.Expand(sha256.New, account[:], "leanXMSS key", len(xmssSeed))
	if err != nil {
		return xmssSeed, vrfSeed, err
	}
	v, err := hkdf.Expand(sha256.New, account[:], "VRF key", len(vrfSeed))
	if err != nil {
		return xmssSeed, vrfSeed, err
	}
	return [32]byte(x), [32]byte(v), nil
}
