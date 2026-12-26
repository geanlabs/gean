// Package signer signs with validators' keys. It is the only place that does, as it keeps two promises:
// an XMSS key never signs twice at one leaf, which would let anyone forge its signatures, and no key signs what
// may get its validator slashed. What a key signs is on disk before the signature exists, so a crash
// can waste a leaf but not use it again.
package signer

import (
	"errors"
	"fmt"
	"maps"
	"runtime"
	"slices"
	"sync"

	"golang.org/x/sync/errgroup"

	"github.com/geanlabs/gean/internal/core/crypto/bls"
	"github.com/geanlabs/gean/internal/core/crypto/xmss"
	"github.com/geanlabs/gean/internal/crypto/keys"
	"github.com/geanlabs/gean/internal/transition/heze"
	transition "github.com/geanlabs/gean/internal/transition/izar"
	"github.com/geanlabs/gean/internal/types"
)

// Signer signs with a set of keys on one chain.
type Signer struct {
	config *types.Config
	keys   map[xmss.PublicKey]*key
	// blsKeys sign before Izar.
	blsKeys map[types.BLSPubkey]*bls.SecretKey

	mu      sync.Mutex
	history *history
}

type key struct {
	*keys.Key
	first, last uint64
}

// Options is what a signer is made of.
type Options struct {
	Config *types.Config
	// Dir is where the signing history is. It must never go back to an earlier copy.
	Dir                   string
	GenesisValidatorsRoot types.Root
	Keys                  []*keys.Key
	BLSKeys               []*keys.BLSKey
	// NewKeys lets keys without a history start one.
	NewKeys bool
	// FirstUnusedLeaf is a leaf before which no XMSS key signs, whatever its history says. It is 0 if keys without
	// a history have signed nothing but their registration.
	FirstUnusedLeaf uint64
}

// New opens the signing history of keys. The keys stay the caller's to close, after the signer.
func New(o Options) (_ *Signer, err error) {
	h, err := openHistory(o.Dir, &o.GenesisValidatorsRoot, false)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, h.close())
		}
	}()
	s := &Signer{config: o.Config, keys: map[xmss.PublicKey]*key{}, blsKeys: map[types.BLSPubkey]*bls.SecretKey{}, history: h}
	changed := map[keyID]record{}
	for _, k := range o.Keys {
		first, last, err := k.XMSS.Leaves()
		if err != nil {
			return nil, err
		}
		s.keys[k.PublicKey] = &key{Key: k, first: uint64(first), last: uint64(last)}
		firstUnused := s.keys[k.PublicKey].firstUnused()
		if o.FirstUnusedLeaf != 0 && (o.FirstUnusedLeaf < firstUnused || o.FirstUnusedLeaf > uint64(last)) {
			return nil, fmt.Errorf("the first unused leaf %d is not one of the leaves %d to %d of %x", o.FirstUnusedLeaf, firstUnused, last, k.PublicKey)
		}
		id := keyID(k.PublicKey[:])
		r, err := h.get(id)
		isNew := errors.Is(err, ErrNoHistory) && o.NewKeys
		if isNew {
			r, err = h.start(id).merge(record{nextLeaf: firstUnused}), nil
		}
		if err != nil {
			return nil, err
		}
		if isNew || r.nextLeaf < o.FirstUnusedLeaf {
			r.nextLeaf = max(r.nextLeaf, o.FirstUnusedLeaf)
			changed[id] = r
		}
	}
	for _, k := range o.BLSKeys {
		s.blsKeys[k.PublicKey] = k.Secret
		id := keyID(k.PublicKey[:])
		if _, err := h.get(id); errors.Is(err, ErrNoHistory) && o.NewKeys {
			changed[id] = h.start(id)
		} else if err != nil {
			return nil, err
		}
	}
	if len(changed) > 0 {
		if err := h.put(changed); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// Close closes the signing history. Nothing can be signed after it.
func (s *Signer) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if errors.Is(s.history.failed, errClosed) {
		return nil
	}
	s.history.failed = errClosed
	return s.history.close()
}

var errClosed = errors.New("the signer is closed")

// Request asks for a key's signature of an object, given as a pointer to its container. The object must not change
// until Sign returns.
type Request struct {
	Key    xmss.PublicKey
	Object any
}

// Result is the answer to one request.
type Result struct {
	Signature xmss.Signature
	Err       error
}

// Sign answers requests, in their order. They share one write to disk, so it is faster to make them
// together.
func (s *Signer) Sign(requests ...Request) []Result {
	results := make([]Result, len(requests))
	messages := make([]xmss.Message, len(requests))
	for i, r := range requests {
		messages[i], results[i].Err = transition.SigningRoot(s.config, s.history.root, r.Object)
	}
	leaves := s.reserve(requests, results)

	var g errgroup.Group
	g.SetLimit(runtime.GOMAXPROCS(0))
	for i, r := range requests {
		if results[i].Err != nil {
			continue
		}
		g.Go(func() error {
			results[i] = s.keys[r.Key].sign(leaves[i], messages[i])
			return nil
		})
	}
	_ = g.Wait() // The errors are in the results.
	return results
}

// reserve takes a leaf for each request without an error, once what it signs is on disk.
func (s *Signer) reserve(requests []Request, results []Result) []uint32 {
	leaves := make([]uint32, len(requests))
	s.advance(len(requests), func(i int) *error { return &results[i].Err }, func(i int, before func(keyID) (record, error)) (id keyID, after record, err error) {
		k, id := s.keys[requests[i].Key], keyID(requests[i].Key[:])
		if k == nil {
			return id, after, fmt.Errorf("no key %s", id)
		}
		if after, err = before(id); err != nil {
			return id, after, err
		}
		leaves[i], after, err = k.next(after, requests[i].Object)
		return id, after, err
	})
	return leaves
}

// BLSRequest asks for a BLS key's signature of an object, in the form that the SigningRoot of Heze's transition takes.
// The object must not change until SignBLS returns.
type BLSRequest struct {
	Key    types.BLSPubkey
	Object any
}

// BLSResult is the answer to one request.
type BLSResult struct {
	Signature types.BLSSignature
	Err       error
}

// SignBLS answers requests, in their order, as Sign does.
func (s *Signer) SignBLS(requests ...BLSRequest) []BLSResult {
	results := make([]BLSResult, len(requests))
	messages := make([]types.Root, len(requests))
	for i, r := range requests {
		messages[i], results[i].Err = heze.SigningRoot(s.config, s.history.root, r.Object)
	}
	s.advance(len(requests), func(i int) *error { return &results[i].Err }, func(i int, before func(keyID) (record, error)) (id keyID, after record, err error) {
		id = keyID(requests[i].Key[:])
		if s.blsKeys[requests[i].Key] == nil {
			return id, after, fmt.Errorf("no key %s", id)
		}
		if after, err = before(id); err != nil {
			return id, after, err
		}
		after, err = after.with(requests[i].Object)
		return id, after, err
	})
	var g errgroup.Group
	g.SetLimit(runtime.GOMAXPROCS(0))
	for i, r := range requests {
		if results[i].Err == nil {
			g.Go(func() error {
				results[i].Signature = s.blsKeys[r.Key].Sign(messages[i])
				return nil
			})
		}
	}
	_ = g.Wait() // Nothing returns an error.
	return results
}

// advance changes the records of keys for a number of requests, and returns once they are on disk. For each request
// without an error, next returns a key and its new record, given one to look up what the record is so far.
func (s *Signer) advance(requests int, failure func(i int) *error, next func(i int, before func(keyID) (record, error)) (keyID, record, error)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	changed := map[keyID]record{}
	before := func(id keyID) (record, error) {
		if r, ok := changed[id]; ok {
			return r, nil
		}
		return s.known(id)
	}
	for i := range requests {
		if *failure(i) != nil {
			continue
		}
		id, after, err := next(i, before)
		if err != nil {
			*failure(i) = err
			continue
		}
		if r, err := before(id); err != nil || r != after {
			changed[id] = after
		}
	}
	if len(changed) == 0 {
		return
	}
	if err := s.history.put(changed); err != nil {
		for i := range requests {
			if *failure(i) == nil {
				*failure(i) = err
			}
		}
	}
}

func (s *Signer) known(id keyID) (record, error) {
	if s.history.failed != nil {
		return record{}, s.history.failed
	}
	return s.history.get(id)
}

// firstUnused returns the first leaf for the signer to use. The one before signed the key's registration.
func (k *key) firstUnused() uint64 { return k.first + 1 }

// next returns the leaf to sign an object at, and the record after that.
func (k *key) next(r record, object any) (leaf uint32, after record, err error) {
	if r, err = r.with(object); err != nil {
		return 0, r, err
	}
	next := max(r.nextLeaf, k.firstUnused())
	if next > k.last {
		return 0, r, ErrSpent
	}
	r.nextLeaf = next + 1
	return uint32(next), r, nil //nolint:gosec // The last leaf fits.
}

func (k *key) sign(leaf uint32, message xmss.Message) Result {
	signature, err := k.XMSS.Sign(leaf, message)
	if err == nil {
		// A key whose tree was damaged on disk signs wrongly.
		err = xmss.Verify(k.PublicKey, message, signature)
	}
	if err != nil {
		return Result{Err: err}
	}
	return Result{Signature: signature}
}

// LeavesLeft returns how many leaves each XMSS key has left.
func (s *Signer) LeavesLeft() (map[xmss.PublicKey]uint64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	left := map[xmss.PublicKey]uint64{}
	for _, publicKey := range slices.Collect(maps.Keys(s.keys)) {
		r, err := s.known(keyID(publicKey[:]))
		if err != nil {
			return nil, err
		}
		k := s.keys[publicKey]
		left[publicKey] = k.last + 1 - min(max(r.nextLeaf, k.firstUnused()), k.last+1)
	}
	return left, nil
}
