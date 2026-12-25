// Package bls verifies the BLS signatures that validators and builders make before Izar.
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

// VerifySyncAggregate is Verify, but takes the point at infinity as the signature of no keys.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/altair/bls.md#eth_fast_aggregate_verify
func VerifySyncAggregate(keys []*PublicKey, message [32]byte, signature [96]byte) error {
	if len(keys) == 0 && signature == [96]byte{0xc0} {
		return nil
	}
	return Verify(keys, message, signature)
}

func points(keys []*PublicKey) []*blst.P1Affine {
	points := make([]*blst.P1Affine, len(keys))
	for i, k := range keys {
		points[i] = &k.point
	}
	return points
}
