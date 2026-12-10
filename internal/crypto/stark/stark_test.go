package stark

import (
	"errors"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/geanlabs/gean/internal/core/crypto/xmss"
)

// TestBackends runs the same cases on each backend. It derives two keys, as deriving one takes
// seconds, and each key signs each leaf at most once.
func TestBackends(t *testing.T) {
	keys, publicKeys := testKeys(t, 2)
	sign := func(key *xmss.SecretKey, leaf uint64, message [32]byte) xmss.Signature {
		t.Helper()
		signature, err := key.Sign(leaf, message)
		if err != nil {
			t.Fatal(err)
		}
		return signature
	}

	// Both keys sign a at leaf 7; the first also signs b at leaf 8.
	a := Statement{PublicKeys: publicKeys, Leaf: 7, Message: [32]byte{'a'}}
	aSignatures := []xmss.Signature{sign(keys[0], 7, a.Message), sign(keys[1], 7, a.Message)}
	b := Statement{PublicKeys: publicKeys[:1], Leaf: 8, Message: [32]byte{'b'}}
	bSignatures := []xmss.Signature{sign(keys[0], 8, b.Message)}
	otherMessage := a
	otherMessage.Message = [32]byte{'c'}
	otherLeaf := a
	otherLeaf.Leaf = 8

	leanVM, err := NewLeanVM(0)
	if err != nil {
		t.Fatal(err)
	}
	backends := []struct {
		name    string
		backend Backend
	}{
		{"reference", Reference{}},
		{"leanVM", leanVM},
	}
	for _, bb := range backends {
		backend := bb.backend
		t.Run(bb.name, func(t *testing.T) {
			prove := func(statements []Statement, signatures ...[]xmss.Signature) []byte {
				t.Helper()
				proof, err := backend.Prove(statements, signatures)
				if err != nil {
					t.Fatal(err)
				}
				return proof
			}
			merge := func(children ...Child) []byte {
				t.Helper()
				proof, err := backend.Merge(children)
				if err != nil {
					t.Fatal(err)
				}
				return proof
			}
			aProof := prove([]Statement{a}, aSignatures)
			bProof := prove([]Statement{b}, bSignatures)

			tests := []struct {
				name       string
				statements []Statement
				proof      []byte
				valid      bool
			}{
				{"proved", []Statement{a}, aProof, true},
				{"merged", []Statement{a, b}, merge(Child{[]Statement{a}, aProof}, Child{[]Statement{b}, bProof}), true},
				{"merged with an empty child", []Statement{a}, merge(Child{}, Child{[]Statement{a}, aProof}), true},
				{"nothing", nil, prove(nil), true},
				// A leanVM proof does not bind the leaf.
				{"another leaf", []Statement{otherLeaf}, aProof, bb.name == "leanVM"},
				{"another proof", []Statement{a}, bProof, false},
				{"another message", []Statement{otherMessage}, aProof, false},
				{"empty", []Statement{a}, nil, false},
				{"short", []Statement{a}, aProof[:len(aProof)-1], false},
				{"extra byte", []Statement{a}, append(aProof[:len(aProof):len(aProof)], 0), false},
			}
			for _, tt := range tests {
				t.Run(tt.name, func(t *testing.T) {
					err := backend.Verify(tt.statements, tt.proof)
					if tt.valid && err != nil {
						t.Fatalf("Verify = %v, want nil", err)
					}
					if !tt.valid && !errors.Is(err, ErrInvalidProof) {
						t.Fatalf("Verify = %v, want ErrInvalidProof", err)
					}
				})
			}

			for name, signatures := range map[string][][]xmss.Signature{
				"at another leaf":        {aSignatures},
				"one missing":            {bSignatures},
				"lists for no statement": {aSignatures, bSignatures},
			} {
				if _, err := backend.Prove([]Statement{otherLeaf}, signatures); err == nil {
					t.Errorf("Prove with signatures %s succeeded", name)
				}
			}
		})
	}

	t.Run("leanVM merges merged proofs", func(t *testing.T) {
		// Merging two proofs per call makes three children take two levels.
		small := &LeanVM{chunk: 2}
		children := []Child{{}}
		var statements []Statement
		for i := range 3 {
			leaf := uint64(100 + i)
			statement := Statement{PublicKeys: publicKeys[1:], Leaf: leaf, Message: [32]byte{byte(i)}}
			proof, err := small.Prove([]Statement{statement},
				[][]xmss.Signature{{sign(keys[1], leaf, statement.Message)}})
			if err != nil {
				t.Fatal(err)
			}
			children = append(children, Child{[]Statement{statement}, proof})
			statements = append(statements, statement)
		}
		merged, err := small.Merge(children)
		if err != nil {
			t.Fatal(err)
		}
		if err := small.Verify(statements, merged); err != nil {
			t.Fatalf("Verify = %v, want nil", err)
		}
	})
}

// TestLeanVMPanic checks that a backend whose leanVM panicked reports itself unavailable from then
// on, rather than blaming the proof, and that any other error blames it.
func TestLeanVMPanic(t *testing.T) {
	var l LeanVM
	if err := l.fail(errors.New("leanpq: proof does not decode"), ErrInvalidProof); !errors.Is(err, ErrInvalidProof) || l.usable() != nil {
		t.Fatalf("fail = %v and usable = %v, want ErrInvalidProof and nil", err, l.usable())
	}
	if err := l.fail(errors.New("leanpq: "+nativePanic+": index out of bounds"), ErrInvalidProof); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("fail = %v, want ErrUnavailable", err)
	}
	if err := l.Verify([]Statement{{PublicKeys: make([]xmss.PublicKey, 1)}}, []byte{1}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Verify after a panic = %v, want ErrUnavailable", err)
	}

	t.Run("while waiting for the lock", func(t *testing.T) {
		// A proof waiting for the lock when the one before it panics must not run on leanVM's
		// corrupt state.
		var l LeanVM
		l.proving.Lock()
		result := make(chan error, 1)
		go func() {
			_, err := l.aggregate(nil, nil)
			result <- err
		}()
		// Wait until the proof blocks on the lock, past anything aggregate does before it.
		buf := make([]byte, 1<<20)
		for deadline := time.Now().Add(10 * time.Second); !waitingForLock(buf); {
			if time.Now().After(deadline) {
				t.Fatal("aggregate never waited for the lock")
			}
			runtime.Gosched()
		}
		l.broken.Store(true)
		l.proving.Unlock()
		if err := <-result; !errors.Is(err, ErrUnavailable) {
			t.Fatalf("aggregate after a panic = %v, want ErrUnavailable", err)
		}
	})
}

// waitingForLock reports whether a goroutine is blocked in LeanVM.aggregate on its lock, reading
// every goroutine's stack into buf.
func waitingForLock(buf []byte) bool {
	for _, stack := range strings.Split(string(buf[:runtime.Stack(buf, true)]), "\n\n") {
		if strings.Contains(stack, "sync.(*Mutex).Lock") && strings.Contains(stack, "(*LeanVM).aggregate") {
			return true
		}
	}
	return false
}

func testKeys(t *testing.T, n int) ([]*xmss.SecretKey, []xmss.PublicKey) {
	t.Helper()
	keys := make([]*xmss.SecretKey, n)
	publicKeys := make([]xmss.PublicKey, n)
	for i := range n {
		key, err := xmss.SecretKeyFromSeed([32]byte{byte(i + 1)})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(key.Close)
		keys[i] = key
		if publicKeys[i], err = key.PublicKey(); err != nil {
			t.Fatal(err)
		}
	}
	return keys, publicKeys
}
