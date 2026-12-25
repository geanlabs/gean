// Package bls makes, verifies and aggregates the BLS signatures of validators and builders before Izar.
package bls

import (
	"errors"

	blst "github.com/supranational/blst/bindings/go"
)

var (
	// ErrInvalidPublicKey reports bytes that are not a public key.
	ErrInvalidPublicKey = errors.New("invalid BLS public key")
	// ErrInvalidSignature reports a signature that does not verify for its public keys and message.
	ErrInvalidSignature = errors.New("invalid BLS signature")
	errNoPublicKeys     = errors.New("no BLS public keys")
	errInvalidSecretKey = errors.New("invalid BLS secret key")
)

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#bls-signatures
var domainSeparationTag = []byte("BLS_SIG_BLS12381G2_XMD:SHA-256_SSWU_RO_POP_")

// PublicKey is a public key that is ready to verify with. To parse one takes about a twentieth of the time that a
// verification does, so a caller that needs many keys again and again keeps them.
type PublicKey struct {
	point blst.P1Affine
}

// ParsePublicKey reads a compressed public key. It refuses the point at infinity and one outside the subgroup.
func ParsePublicKey(compressed [48]byte) (*PublicKey, error) {
	k := &PublicKey{}
	if k.point.Uncompress(compressed[:]) == nil || !k.point.KeyValidate() {
		return nil, ErrInvalidPublicKey
	}
	return k, nil
}

// SecretKey is a key to sign with. It is safe for concurrent use.
type SecretKey struct {
	scalar *blst.SecretKey
}

// ParseSecretKey reads a secret key in big endian. It refuses 0, and numbers that are not below the order of the curve.
func ParseSecretKey(encoded [32]byte) (*SecretKey, error) {
	scalar := new(blst.SecretKey).Deserialize(encoded[:])
	if scalar == nil || !scalar.Valid() {
		return nil, errInvalidSecretKey
	}
	return &SecretKey{scalar}, nil
}

// PublicKey returns the key's public key, compressed.
func (k *SecretKey) PublicKey() [48]byte {
	return [48]byte(new(blst.P1Affine).From(k.scalar).Compress())
}

// Sign returns the signature of a message, compressed.
func (k *SecretKey) Sign(message [32]byte) [96]byte {
	return [96]byte(new(blst.P2Affine).Sign(k.scalar, message[:], domainSeparationTag).Compress())
}

// AggregatePublicKeys returns the sum of the keys, compressed.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/altair/bls.md#eth_aggregate_pubkeys
func AggregatePublicKeys(keys []*PublicKey) ([48]byte, error) {
	if len(keys) == 0 {
		return [48]byte{}, errNoPublicKeys
	}
	var sum blst.P1Aggregate
	sum.Aggregate(points(keys), false)
	return [48]byte(sum.ToAffine().Compress()), nil
}

// Verify checks the aggregate of the signatures that all of the keys made of message. A single key's is one too. Each
// key's owner must have proven to have its secret key, as a deposit does.
func Verify(keys []*PublicKey, message [32]byte, signature [96]byte) error {
	if len(keys) == 0 {
		return errNoPublicKeys
	}
	var point blst.P2Affine
	if point.Uncompress(signature[:]) == nil || !point.FastAggregateVerify(true, points(keys), message[:], domainSeparationTag) {
		return ErrInvalidSignature
	}
	return nil
}

// AggregateSignatures returns the sum of signatures, compressed. That of none is the point at infinity.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#bls-signatures
func AggregateSignatures(signatures [][96]byte) ([96]byte, error) {
	if len(signatures) == 0 {
		return [96]byte{0xc0}, nil
	}
	points := make([]*blst.P2Affine, len(signatures))
	for i := range signatures {
		points[i] = new(blst.P2Affine).Uncompress(signatures[i][:])
		if points[i] == nil {
			return [96]byte{}, ErrInvalidSignature
		}
	}
	var sum blst.P2Aggregate
	if !sum.Aggregate(points, true) {
		return [96]byte{}, ErrInvalidSignature
	}
	return [96]byte(sum.ToAffine().Compress()), nil
}

func points(keys []*PublicKey) []*blst.P1Affine {
	points := make([]*blst.P1Affine, len(keys))
	for i, k := range keys {
		points[i] = &k.point
	}
	return points
}
