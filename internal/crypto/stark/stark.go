// Package stark proves, merges and verifies aggregates of XMSS signatures, the spec's stark module.
package stark

import (
	"errors"
	"fmt"

	"github.com/geanlabs/gean/internal/core/crypto/xmss"
)

var (
	// ErrInvalidProof reports a proof that does not prove its statements: its sender is at fault.
	ErrInvalidProof = errors.New("invalid attestation proof")
	// ErrUnavailable reports a backend that could not decide, so no one is at fault.
	ErrUnavailable = errors.New("proof backend unavailable")
)

const signatureSize = len(xmss.Signature{})

// Statement says that each of PublicKeys signed Message at Leaf.
//
// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/_features/pq/beacon-chain.md#xmssaggregatestatement
type Statement struct {
	PublicKeys []xmss.PublicKey
	Leaf       uint64
	Message    [32]byte
}

// Child is one input of a merge: a proof and the statements it proves.
type Child struct {
	Statements []Statement
	Proof      []byte
}

// Backend proves, merges and verifies. Every node on a network must use the same one, as a
// backend reads only proofs in its own format. Its calls may take seconds.
type Backend interface {
	// Prove returns a proof of signatures, where signatures[i] holds statement i's signatures in
	// the order of its public keys. Each must be at its statement's leaf.
	//
	// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/_features/pq/beacon-chain.md#new-stark_prove_aggregates
	Prove(statements []Statement, signatures [][]xmss.Signature) ([]byte, error)

	// Merge returns one proof of the children's statements, in order. Children are trusted:
	// verify one from a peer first.
	//
	// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/_features/pq/beacon-chain.md#new-stark_merge_proofs
	Merge(children []Child) ([]byte, error)

	// Verify returns nil only if proof proves statements. Otherwise its error wraps
	// ErrInvalidProof or ErrUnavailable.
	//
	// https://github.com/ethereum/consensus-specs/blob/66f143ec87da07452e3059b0954584014043125e/specs/_features/pq/beacon-chain.md#new-stark_verify_aggregates
	Verify(statements []Statement, proof []byte) error
}

// checkSignatures fails unless signatures holds one signature per public key of each statement,
// each at its statement's leaf.
func checkSignatures(statements []Statement, signatures [][]xmss.Signature) error {
	if len(statements) != len(signatures) {
		return fmt.Errorf("%d statements but %d signature lists", len(statements), len(signatures))
	}
	for i, statement := range statements {
		if len(signatures[i]) != len(statement.PublicKeys) {
			return fmt.Errorf("statement %d has %d public keys but %d signatures",
				i, len(statement.PublicKeys), len(signatures[i]))
		}
		for j, signature := range signatures[i] {
			if leaf := xmss.LeafIndex(signature); leaf != statement.Leaf {
				return fmt.Errorf("signature %d of statement %d is at leaf %d, want %d",
					j, i, leaf, statement.Leaf)
			}
		}
	}
	return nil
}
