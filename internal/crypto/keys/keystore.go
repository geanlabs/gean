// Package keys reads validators' keys from their keystores: ERC-8519 has those of XMSS keys, and EIP-2335 those of BLS
// keys, which sign before Izar.
package keys

import (
	"bytes"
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
	"slices"
	"strings"

	"golang.org/x/crypto/scrypt"
	"golang.org/x/text/unicode/norm"

	"github.com/geanlabs/gean/internal/core/crypto/bls"
	"github.com/geanlabs/gean/internal/core/crypto/xmss"
	"github.com/geanlabs/gean/internal/types"
)

// ErrPassword is of a password that is not the keystore's, or a damaged keystore.
var ErrPassword = errors.New("wrong password, or damaged keystore")

// keystore is a secret of 32 bytes, encrypted: an ERC-8519 keystore of a validator's account seed, or an EIP-2335 keystore
// of a BLS secret key. The former derives 64 bytes instead of 32, encrypts with AES-256 instead of AES-128, has a
// checksum that in newer ones also covers the public key, and takes the password as it is.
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

// openKeystore returns the public key and the account seed of an ERC-8519 keystore.
func openKeystore(data, password []byte) (publicKey xmss.PublicKey, seed [32]byte, err error) {
	var k keystore
	if err := json.Unmarshal(data, &k); err != nil {
		return publicKey, seed, err
	}
	switch {
	case k.Version != 5 || k.Scheme != "leanxmss":
		return publicKey, seed, fmt.Errorf("version %d and scheme %q, want 5 and leanxmss", k.Version, k.Scheme)
	case len(k.Pubkey) != len(publicKey):
		return publicKey, seed, fmt.Errorf("public key of %d bytes, want %d", len(k.Pubkey), len(publicKey))
	}
	seed, err = k.decrypt(password, 32, k.Pubkey)
	return xmss.PublicKey(k.Pubkey), seed, err
}

// openBLSKeystore returns the public and the secret key of an EIP-2335 keystore.
//
// https://eips.ethereum.org/EIPS/eip-2335
func openBLSKeystore(data, password []byte) (publicKey types.BLSPubkey, secret *bls.SecretKey, err error) {
	var k keystore
	if err := json.Unmarshal(data, &k); err != nil {
		return publicKey, nil, err
	}
	switch {
	case k.Version != 4 || k.Scheme != "":
		return publicKey, nil, fmt.Errorf("version %d and scheme %q, want 4 and none", k.Version, k.Scheme)
	case len(k.Pubkey) != len(publicKey):
		return publicKey, nil, fmt.Errorf("public key of %d bytes, want %d", len(k.Pubkey), len(publicKey))
	}
	encoded, err := k.decrypt(normalize(password), 16, nil)
	if err != nil {
		return publicKey, nil, err
	}
	if secret, err = bls.ParseSecretKey(encoded); err != nil {
		return publicKey, nil, err
	}
	if publicKey = secret.PublicKey(); publicKey != types.BLSPubkey(k.Pubkey) {
		return publicKey, nil, fmt.Errorf("the public key is %x, not the keystore's %x", publicKey, []byte(k.Pubkey))
	}
	return publicKey, secret, nil
}

// normalize returns a password in the form that EIP-2335 takes it in: decomposed, and without control codes.
func normalize(password []byte) []byte {
	return bytes.Map(func(r rune) rune {
		if r < 0x20 || r >= 0x7f && r < 0xa0 {
			return -1
		}
		return r
	}, norm.NFKD.Bytes(password))
}

// decrypt returns the secret, which is encrypted with a key of keySize bytes. The checksum is also of
// the bytes covered, except in older ERC-8519 keystores, whose public key is not authenticated. Nothing in a keystore
// tells which it is, so either is accepted.
func (k *keystore) decrypt(password []byte, keySize int, covered []byte) (secret [32]byte, err error) {
	kdf, params, encryption := k.Crypto.KDF, k.Crypto.KDF.Params, k.Crypto.Cipher
	switch {
	case k.Crypto.Checksum.Function != "sha256":
		return secret, fmt.Errorf("unknown checksum %q", k.Crypto.Checksum.Function)
	case encryption.Function != fmt.Sprintf("aes-%d-ctr", 8*keySize):
		return secret, fmt.Errorf("unknown cipher %q", encryption.Function)
	case len(encryption.Message) != len(secret) || len(encryption.Params.IV) != aes.BlockSize:
		return secret, errors.New("bad cipher message or iv")
	case params.DKLen != 2*keySize:
		return secret, fmt.Errorf("dklen %d, want %d", params.DKLen, 2*keySize)
	}

	var derived []byte
	switch kdf.Function {
	case "pbkdf2":
		if params.PRF != "hmac-sha256" || params.C < 1 || params.C > maxIterations {
			return secret, fmt.Errorf("pbkdf2 with prf %q and c %d", params.PRF, params.C)
		}
		derived, err = pbkdf2.Key(sha256.New, string(password), params.Salt, params.C, params.DKLen)
	case "scrypt":
		n, r, p := params.N, params.R, params.P
		if n < 2 || bits.OnesCount(uint(n)) != 1 || r < 1 || r > 64 || p < 1 || p > 16 || n > maxScryptMem/(128*r) {
			return secret, fmt.Errorf("scrypt with n %d, r %d and p %d", n, r, p)
		}
		derived, err = scrypt.Key(password, params.Salt, n, r, p, params.DKLen)
	default:
		err = fmt.Errorf("unknown kdf %q", kdf.Function)
	}
	if err != nil {
		return secret, err
	}

	covering := sha256.Sum256(slices.Concat(derived[keySize:2*keySize], encryption.Message, covered))
	without := sha256.Sum256(slices.Concat(derived[keySize:2*keySize], encryption.Message))
	want := k.Crypto.Checksum.Message
	if subtle.ConstantTimeCompare(covering[:], want)|subtle.ConstantTimeCompare(without[:], want) != 1 {
		return secret, ErrPassword
	}
	block, err := aes.NewCipher(derived[:keySize])
	if err != nil {
		return secret, err
	}
	cipher.NewCTR(block, encryption.Params.IV).XORKeyStream(secret[:], encryption.Message)
	return secret, nil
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
