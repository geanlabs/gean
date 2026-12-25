package importer

import (
	"runtime"
	"sync"
	"sync/atomic"

	"github.com/geanlabs/gean/internal/core/crypto/xmss"
	transition "github.com/geanlabs/gean/internal/transition/izar"
)

type signature struct {
	key       xmss.PublicKey
	message   xmss.Message
	signature xmss.Signature
}

// signatures collects those of a block, which may be over a thousand, to verify them side by side.
type signatures []signature

// SideBySide calls f with a verifier that takes every signature, and then verifies them all at once.
func SideBySide(verify transition.SignatureVerifier, f func(transition.SignatureVerifier) error) error {
	var s signatures
	if err := f(s.add); err != nil {
		return err
	}
	_, err := s.verify(verify)
	return err
}

// add is a verifier that puts the answer off.
func (s *signatures) add(key xmss.PublicKey, message xmss.Message, sig xmss.Signature) error {
	*s = append(*s, signature{key, message, sig})
	return nil
}

// verify returns how many signatures it looked at, and an error if any is bad. Each worker keeps a thread busy, so one is left for
// the rest of the node.
func (s signatures) verify(verify transition.SignatureVerifier) (int, error) {
	var next atomic.Int64
	var failed atomic.Pointer[error]
	var workers sync.WaitGroup
	for range min(max(runtime.GOMAXPROCS(0)-1, 1), len(s)) {
		workers.Go(func() {
			for failed.Load() == nil {
				n := next.Add(1) - 1
				if n >= int64(len(s)) {
					return
				}
				if err := verify(s[n].key, s[n].message, s[n].signature); err != nil {
					failed.Store(&err)
				}
			}
		})
	}
	workers.Wait()
	if err := failed.Load(); err != nil {
		return int(min(next.Load(), int64(len(s)))), *err
	}
	return len(s), nil
}
