package importer

import (
	"crypto/sha256"
	"runtime"
	"sync"
	"sync/atomic"

	"github.com/geanlabs/gean/internal/core/crypto/xmss"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/transition/rules"
)

type signature struct {
	key       xmss.PublicKey
	message   xmss.Message
	signature xmss.Signature
}

// verifier checks signatures, and remembers the good ones: a vote comes by gossip, and then in a block. Looking one up
// takes a tenth of the time that verifying does. A nil one takes every signature. It may be used from any goroutine.
type verifier struct {
	verify transition.SignatureVerifier

	mu sync.Mutex
	// recent and older are the hashes of good ones. Older is dropped when recent is full.
	recent, older map[[sha256.Size]byte]struct{}
}

// remembered is how many signatures recent holds. Mainnet has some 25,000 votes per epoch, which blocks can have until
// the end of the next.
const remembered = 1 << 16

func newVerifier(verify transition.SignatureVerifier) *verifier {
	return &verifier{verify: verify, recent: map[[sha256.Size]byte]struct{}{}}
}

// check reports whether a signature was found good before, or else verifies it.
func (v *verifier) check(s *signature) (known bool, err error) {
	if v == nil {
		return true, nil
	}
	h := sha256.New()
	h.Write(s.key[:])
	h.Write(s.message[:])
	h.Write(s.signature[:])
	hash := [sha256.Size]byte(h.Sum(nil))
	v.mu.Lock()
	_, known = v.recent[hash]
	if !known {
		_, known = v.older[hash]
	}
	v.mu.Unlock()
	if known {
		return true, nil
	}
	if err := v.verify(s.key, s.message, s.signature); err != nil {
		return false, err
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if len(v.recent) == remembered {
		v.recent, v.older = map[[sha256.Size]byte]struct{}{}, v.recent
	}
	v.recent[hash] = struct{}{}
	return false, nil
}

// Verify is a transition.SignatureVerifier.
func (v *verifier) Verify(key xmss.PublicKey, message xmss.Message, sig xmss.Signature) error {
	_, err := v.check(&signature{key, message, sig})
	return err
}

// Verify returns nil only for a good signature. Any goroutine may call it.
func (i *Importer) Verify(key xmss.PublicKey, message xmss.Message, sig xmss.Signature) error {
	return i.verify.Verify(key, message, sig)
}

// signatures collects those of a block, which may be over a thousand, to verify them side by side.
type signatures []signature

// SideBySide calls f with a verifier that takes every XMSS signature, and then verifies them all at once. Any goroutine
// may call it.
func (i *Importer) SideBySide(f func(rules.Verifiers) error) error {
	var s signatures
	if err := f(rules.Verifiers{BLS: i.VerifyBLS, XMSS: s.add}); err != nil {
		return err
	}
	_, _, err := s.verify(i.verify)
	return err
}

// add is a verifier that puts the answer off.
func (s *signatures) add(key xmss.PublicKey, message xmss.Message, sig xmss.Signature) error {
	*s = append(*s, signature{key, message, sig})
	return nil
}

// verify returns how many signatures it verified and how many were known to be good, and an error if any is bad, after
// which it stops. Each worker keeps a thread busy, so one is left for the rest of the node.
func (s signatures) verify(verifier *verifier) (fresh, known int, err error) {
	var next, hits, misses atomic.Int64
	var failed atomic.Pointer[error]
	var workers sync.WaitGroup
	for range min(max(runtime.GOMAXPROCS(0)-1, 1), len(s)) {
		workers.Go(func() {
			for failed.Load() == nil {
				n := next.Add(1) - 1
				if n >= int64(len(s)) {
					return
				}
				hit, err := verifier.check(&s[n])
				if hit {
					hits.Add(1)
				} else {
					misses.Add(1)
				}
				if err != nil {
					failed.Store(&err)
				}
			}
		})
	}
	workers.Wait()
	if first := failed.Load(); first != nil {
		err = *first
	}
	return int(misses.Load()), int(hits.Load()), err
}
