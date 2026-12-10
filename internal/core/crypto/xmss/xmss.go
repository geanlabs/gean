// Package xmss signs and verifies leanXMSS signatures with leanVM's Go bindings.
package xmss

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"

	leanpq "leanvm.org/go"
)

// ErrInvalidSignature reports a signature that does not verify for its public key, leaf and
// message.
var ErrInvalidSignature = errors.New("invalid XMSS signature")

// PublicKey is a leanXMSS public key: the Merkle root followed by the public parameter.
type PublicKey [32]byte

// Signature is a leanXMSS signature: the leaf index, then one signature per layer.
type Signature = leanpq.XmssSignature

// SecretKey is a leanXMSS secret key. Each leaf signs once: signing two messages at one leaf
// reveals the key.
type SecretKey struct {
	key *leanpq.XmssSecretKey
}

// SecretKeyFromSeed derives a secret key from seed.
func SecretKeyFromSeed(seed [32]byte) (*SecretKey, error) {
	key, err := leanpq.XmssSecretKeyFromSeed(seed)
	if err != nil {
		return nil, err
	}
	return &SecretKey{key: key}, nil
}

// PublicKey returns the key's public key.
func (k *SecretKey) PublicKey() (PublicKey, error) {
	return k.key.PublicKey()
}

// Sign signs message at leaf.
//
// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/_features/pq/beacon-chain.md#new-xmss_sign
func (k *SecretKey) Sign(leaf uint64, message [32]byte) (Signature, error) {
	if leaf > math.MaxUint32 {
		return Signature{}, fmt.Errorf("leaf %d past the 32 bits a signature carries", leaf)
	}
	return k.key.Sign(message, uint32(leaf))
}

// Close releases the key. It is safe to call more than once.
func (k *SecretKey) Close() {
	k.key.Close()
}

// LeafIndex returns the leaf a signature carries in its first 4 bytes, little-endian.
//
// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/_features/pq/beacon-chain.md#new-xmss_get_leaf_index
func LeafIndex(signature Signature) uint64 {
	return uint64(binary.LittleEndian.Uint32(signature[:4]))
}

// Verify returns nil only if signature signs message under publicKey at leaf.
//
// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/_features/pq/beacon-chain.md#new-xmss_verify
func Verify(publicKey PublicKey, leaf uint64, message [32]byte, signature Signature) error {
	// The bindings accept a signature at whichever leaf it carries, and the spec verifies at the
	// expected one.
	if signed := LeafIndex(signature); signed != leaf {
		return fmt.Errorf("%w: signed at leaf %d, want %d", ErrInvalidSignature, signed, leaf)
	}
	if err := leanpq.XmssVerify(publicKey, message, signature); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidSignature, err)
	}
	return nil
}
