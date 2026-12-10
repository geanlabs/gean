package stark

import (
	"fmt"

	"github.com/geanlabs/gean/internal/core/crypto/xmss"
)

// Reference is the spec's stand-in for a STARK: a proof is its signatures, concatenated. The
// reference tests' proofs are made this way.
type Reference struct{}

var _ Backend = Reference{}

const signatureSize = len(xmss.Signature{})

// Prove concatenates signatures. Unlike the spec's stand-in, it first checks their leaves, as
// LeanVM must.
func (Reference) Prove(statements []Statement, signatures [][]xmss.Signature) ([]byte, error) {
	if err := checkSignatures(statements, signatures); err != nil {
		return nil, err
	}
	var proof []byte
	for _, list := range signatures {
		for _, signature := range list {
			proof = append(proof, signature[:]...)
		}
	}
	return proof, nil
}

// Merge concatenates the children's proofs.
func (Reference) Merge(children []Child) ([]byte, error) {
	var proof []byte
	for _, child := range children {
		proof = append(proof, child.Proof...)
	}
	return proof, nil
}

// Verify checks each signature in turn, and that none is left over.
func (Reference) Verify(statements []Statement, proof []byte) error {
	for i, statement := range statements {
		for j, publicKey := range statement.PublicKeys {
			if len(proof) < signatureSize {
				return fmt.Errorf("%w: ends before signature %d of statement %d", ErrInvalidProof, j, i)
			}
			err := xmss.Verify(publicKey, statement.Leaf, statement.Message, xmss.Signature(proof))
			if err != nil {
				return fmt.Errorf("%w: signature %d of statement %d: %w", ErrInvalidProof, j, i, err)
			}
			proof = proof[signatureSize:]
		}
	}
	if len(proof) != 0 {
		return fmt.Errorf("%w: %d bytes after the last signature", ErrInvalidProof, len(proof))
	}
	return nil
}
