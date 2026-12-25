package vrf

import leanpq "leanvm.org/go"

// Key makes a validator's VRF proofs for a range of slots.
type Key struct {
	key *leanpq.VrfKey
}

// KeyFromSeed derives the key for the slots first to last, both included. It hashes every one of them,
// and the range is part of the key: another range has another root.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/validator.md#vrf-tree
func KeyFromSeed(seed [32]byte, first, last uint32) (*Key, error) {
	key, err := leanpq.VrfKeyFromSeedPruned(seed, first, last)
	if err != nil {
		return nil, err
	}
	return &Key{key: key}, nil
}

// KeyFromCache derives the key of root from the cache of an earlier derivation, without hashing its
// slots. It fails if the cache does not lead to root. The cache starts with the range, first then last,
// as 4 little-endian bytes each.
func KeyFromCache(seed [32]byte, root [40]byte, cache []byte) (*Key, error) {
	key, err := leanpq.VrfKeyFromCacheBytes(seed, root, cache)
	if err != nil {
		return nil, err
	}
	return &Key{key: key}, nil
}

// Root returns the root of the key's tree, which the validator is registered with.
func (k *Key) Root() ([40]byte, error) {
	return k.key.Root()
}

// Proof returns the proof for a slot: its secret, then the Merkle branch.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/izar/validator.md#new-compute_vrf_proof
func (k *Key) Proof(slot uint32) (proof [33][40]byte, err error) {
	encoded, err := k.key.Proof(slot)
	for i := range proof {
		copy(proof[i][:], encoded[i*len(proof[i]):])
	}
	return proof, err
}

// Close releases the key. It is safe to call more than once.
func (k *Key) Close() {
	k.key.Close()
}
