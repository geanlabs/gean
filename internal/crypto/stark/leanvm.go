package stark

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	leanpq "leanvm.org/go"

	"github.com/geanlabs/gean/internal/core/crypto/xmss"
)

// maxChildren is the most proofs leanVM merges in one call.
const maxChildren = 16

// nativePanic marks the error leanVM's native library returns when it caught a panic.
const nativePanic = "native lean-pq operation panicked"

// LeanVM proves with leanVM in process, one proof at a time.
//
// A leanVM claim is a public key and a message, without the leaf: Prove checks each signature's
// leaf, but Verify cannot.
type LeanVM struct {
	// proving serializes prove and merge. leanVM already runs only one at a time, so this just
	// makes the next caller block in Go instead of tying up an OS thread inside leanVM.
	proving sync.Mutex
	// broken is set once leanVM panics, as its process-wide state may then be corrupt.
	broken atomic.Bool
}

var _ Backend = (*LeanVM)(nil)

// NewLeanVM starts leanVM's prover on the given number of threads, or one per physical core if
// threads is 0, so a count or CPU leanVM cannot run fails here rather than on the first proof.
func NewLeanVM(threads int) (*LeanVM, error) {
	if err := leanpq.Setup(threads); err != nil {
		return nil, fmt.Errorf("start the leanVM prover: %w", err)
	}
	return &LeanVM{}, nil
}

// Prove proves signatures after checking their leaves.
func (l *LeanVM) Prove(statements []Statement, signatures [][]xmss.Signature) ([]byte, error) {
	if err := checkSignatures(statements, signatures); err != nil {
		return nil, err
	}
	var signed []leanpq.XmssSignedMessage
	for i, statement := range statements {
		for j, signature := range signatures[i] {
			signed = append(signed, leanpq.XmssSignedMessage{
				PublicKey: statement.PublicKeys[j],
				Message:   statement.Message,
				Signature: signature,
			})
		}
	}
	if len(signed) == 0 {
		return nil, nil
	}
	proof, err := l.aggregate(nil, signed)
	if err != nil {
		return nil, err
	}
	defer proof.Close()
	return proof.Bytes()
}

// Merge merges up to maxChildren proofs per leanVM call, then merges the results the same way
// until one is left.
func (l *LeanVM) Merge(children []Child) ([]byte, error) {
	return l.merge(children, maxChildren)
}

// merge merges up to size proofs per leanVM call.
func (l *LeanVM) merge(children []Child, size int) ([]byte, error) {
	var level []*leanpq.Aggregate
	defer func() { closeAll(level) }()
	for i, child := range children {
		claims := claimsOf(child.Statements)
		if len(claims) == 0 && len(child.Proof) == 0 {
			continue
		}
		proof, err := l.load(child.Proof, claims)
		if err != nil {
			return nil, fmt.Errorf("child %d: %w", i, err)
		}
		level = append(level, proof)
	}
	if len(level) == 0 {
		return nil, nil
	}
	for len(level) > 1 {
		var next []*leanpq.Aggregate
		for chunk := range slices.Chunk(level, size) {
			if len(chunk) == 1 {
				next = append(next, chunk[0])
				continue
			}
			merged, err := l.aggregate(chunk, nil)
			if err != nil {
				// The deferred close covers level; closing a proof twice is safe.
				closeAll(next)
				return nil, err
			}
			closeAll(chunk)
			next = append(next, merged)
		}
		level = next
	}
	return level[0].Bytes()
}

// Verify checks that proof proves the statements' claims.
func (l *LeanVM) Verify(statements []Statement, proof []byte) error {
	claims := claimsOf(statements)
	if len(claims) == 0 && len(proof) == 0 {
		return nil
	}
	loaded, err := l.load(proof, claims)
	if err != nil {
		return err
	}
	loaded.Close()
	return nil
}

// aggregate proves children and signed together, one call at a time. It calls usable only after
// taking the lock, since the call it waited on may have panicked.
func (l *LeanVM) aggregate(children []*leanpq.Aggregate, signed []leanpq.XmssSignedMessage) (*leanpq.Aggregate, error) {
	l.proving.Lock()
	defer l.proving.Unlock()
	if err := l.usable(); err != nil {
		return nil, err
	}
	proof, err := leanpq.AggregateSignatures(children, signed, nil)
	if err != nil {
		return nil, l.fail(err, nil)
	}
	return proof, nil
}

// load reads proof as a proof of claims.
func (l *LeanVM) load(proof []byte, claims []leanpq.Claim) (*leanpq.Aggregate, error) {
	if err := l.usable(); err != nil {
		return nil, err
	}
	loaded, err := leanpq.AggregateFromBytes(proof, claims, nil)
	if err != nil {
		return nil, l.fail(err, ErrInvalidProof)
	}
	return loaded, nil
}

// usable fails once leanVM has panicked.
func (l *LeanVM) usable() error {
	if l.broken.Load() {
		return fmt.Errorf("%w: leanVM panicked earlier", ErrUnavailable)
	}
	return nil
}

// fail returns err from leanVM as ErrUnavailable if leanVM panicked, marking the backend broken,
// and otherwise wrapped in blame, if any. The bindings return a panic as an error that only its
// text tells apart.
func (l *LeanVM) fail(err, blame error) error {
	if strings.Contains(err.Error(), nativePanic) {
		l.broken.Store(true)
		return fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	if blame != nil {
		return fmt.Errorf("%w: %w", blame, err)
	}
	return err
}

// claimsOf returns a claim for each public key of each statement.
func claimsOf(statements []Statement) []leanpq.Claim {
	var claims []leanpq.Claim
	for _, statement := range statements {
		for _, publicKey := range statement.PublicKeys {
			claims = append(claims, leanpq.Claim{PublicKey: publicKey, Message: statement.Message})
		}
	}
	return claims
}

func closeAll(proofs []*leanpq.Aggregate) {
	for _, proof := range proofs {
		proof.Close()
	}
}
