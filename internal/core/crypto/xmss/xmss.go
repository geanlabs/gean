// Package xmss signs and verifies leanXMSS signatures with leanVM's Go bindings.
package xmss

import (
	"errors"
	"fmt"

	leanpq "leanvm.org/go"
)

// ErrInvalidSignature reports a signature that does not verify for its public key and message.
var ErrInvalidSignature = errors.New("invalid XMSS signature")

type (
	// PublicKey is a leanXMSS public key: the Merkle root followed by the public parameter.
	PublicKey = [40]byte
	// Message is what a key signs: a signing root, then 8 zero bytes.
	Message = [40]byte
	// Signature is a leanXMSS signature: the leaf index, the randomizer, the chain values, then
	// the authentication path.
	Signature = [2264]byte
)

// SecretKey is a leanXMSS secret key over a range of leaves. Each leaf signs once: signing two
// messages at one leaf lets anyone forge signatures at it.
type SecretKey struct {
	key *leanpq.XmssSecretKey
}

// SecretKeyFromSeed derives the key that signs at the leaves first to last, both included. It
// hashes every one of them, and the range is part of the key: another range has another public key.
func SecretKeyFromSeed(seed [32]byte, first, last uint32) (*SecretKey, error) {
	key, err := leanpq.XmssSecretKeyFromSeedPruned(seed, first, last)
	if err != nil {
		return nil, err
	}
	return &SecretKey{key: key}, nil
}

// SecretKeyFromCache derives the key of publicKey from the cache of an earlier derivation, without
// hashing its leaves. The public key has to come from elsewhere than the cache: a cache of another tree
// that agrees with its own public key would make the key sign wrongly.
func SecretKeyFromCache(seed [32]byte, publicKey PublicKey, cache []byte) (*SecretKey, error) {
	key, err := leanpq.XmssSecretKeyFromCacheBytes(seed, publicKey, cache)
	if err != nil {
		return nil, err
	}
	return &SecretKey{key: key}, nil
}

// Cache returns what SecretKeyFromCache takes. It holds no secret.
func (k *SecretKey) Cache() ([]byte, error) {
	return k.key.CacheBytes()
}

// Leaves returns the first and last leaf of the key's range.
func (k *SecretKey) Leaves() (first, last uint32, err error) {
	return k.key.LeafIndices()
}

// PublicKey returns the key's public key.
func (k *SecretKey) PublicKey() (PublicKey, error) {
	return k.key.PublicKey()
}

// Sign signs message at leaf, which must not have signed before.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#new-xmss_sign
func (k *SecretKey) Sign(leaf uint32, message Message) (Signature, error) {
	signature, err := k.key.Sign(message, leaf)
	return Signature(signature), err
}

// Close releases the key. It is safe to call more than once.
func (k *SecretKey) Close() {
	k.key.Close()
}

// Verify returns nil only if signature signs message under publicKey, at the leaf it carries.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/beacon-chain.md#new-xmss_verify
func Verify(publicKey PublicKey, message Message, signature Signature) error {
	if err := leanpq.XmssVerify(publicKey, message, leanpq.XmssSignature(signature)); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidSignature, err)
	}
	return nil
}
