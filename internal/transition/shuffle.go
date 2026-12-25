package transition

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"

	"github.com/geanlabs/gean/internal/types"
)

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#get_seed
func GetSeed(c *types.Config, randaoMixes [][32]byte, epoch types.Epoch, domain [4]byte) [32]byte {
	// Adding EPOCHS_PER_HISTORICAL_VECTOR keeps the subtraction from underflowing near genesis.
	mix := randaoMixes[(uint64(epoch)+c.EpochsPerHistoricalVector-c.MinSeedLookahead-1)%c.EpochsPerHistoricalVector]
	var input [4 + 8 + 32]byte
	copy(input[:4], domain[:])
	binary.LittleEndian.PutUint64(input[4:12], uint64(epoch))
	copy(input[12:], mix[:])
	return sha256.Sum256(input[:])
}

// Shuffler computes shuffled indices of one list, keeping the hashes that one index shares with the
// others. An empty list has no index to shuffle.
type Shuffler struct {
	count  uint64
	input  [32 + 1 + 8]byte
	rounds []shuffleRound
}

type shuffleRound struct {
	number byte
	pivot  uint64
	// sources holds the hash of each bucket of 256 positions once it is needed.
	sources []*[32]byte
}

func NewShuffler(c *types.Config, count uint64, seed [32]byte) *Shuffler {
	if count == 0 {
		return &Shuffler{}
	}
	s := &Shuffler{count: count, rounds: make([]shuffleRound, c.ShuffleRoundCount)}
	copy(s.input[:32], seed[:])
	for n := range c.ShuffleRoundCount {
		s.input[32] = byte(n)
		hash := sha256.Sum256(s.input[:33])
		s.rounds[n] = shuffleRound{
			number:  byte(n),
			pivot:   binary.LittleEndian.Uint64(hash[:8]) % count,
			sources: make([]*[32]byte, (count+255)/256),
		}
	}
	return s
}

// ShuffledIndex runs the swap-or-not rounds on index alone. The spec writes it as one entry
// of compute_shuffled_permutation, which gives the same position but shuffles every index to find
// it. Callers pass an index below the count, as the spec asserts.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#compute_shuffled_index
func (s *Shuffler) ShuffledIndex(index uint64) uint64 {
	for i := range s.rounds {
		round := &s.rounds[i]
		flip := (round.pivot + s.count - index) % s.count
		position := max(index, flip)
		source := s.source(round, position/256)
		if source[(position%256)/8]>>(position%8)&1 == 1 {
			index = flip
		}
	}
	return index
}

// Shuffle puts at each index what was at its shuffled index. For a whole list that is many times
// faster than ShuffledIndex: a round swaps pairs, so it runs over them in order. The rounds run last to
// first, as each one applies to what the ones after it make of an index.
func (s *Shuffler) Shuffle(list []types.ValidatorIndex) {
	for n := len(s.rounds) - 1; n >= 0; n-- {
		round := &s.rounds[n]
		// Index i pairs with pivot-i, and past the pivot with pivot+count-i. The higher of the two
		// decides if they swap.
		s.swap(round, list, 0, round.pivot)
		s.swap(round, list, round.pivot+1, s.count-1)
	}
}

// swap makes a round's swaps between low and high, which pair with each other.
func (s *Shuffler) swap(round *shuffleRound, list []types.ValidatorIndex, low, high uint64) {
	for ; low < high; low, high = low+1, high-1 {
		if s.source(round, high/256)[high%256/8]>>(high%8)&1 == 1 {
			list[low], list[high] = list[high], list[low]
		}
	}
}

func (s *Shuffler) source(round *shuffleRound, bucket uint64) *[32]byte {
	hash := &round.sources[bucket]
	if *hash == nil {
		s.input[32] = round.number
		// The hash takes the bucket as 4 bytes. Positions are below VALIDATOR_REGISTRY_LIMIT,
		// 2**40, so the bucket fits; it is written as 8 bytes and the low 4 hashed.
		binary.LittleEndian.PutUint64(s.input[33:], bucket)
		sum := sha256.Sum256(s.input[:37])
		*hash = &sum
	}
	return *hash
}

// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/phase0/beacon-chain.md#compute_committee
func ComputeCommittee(shuffle *Shuffler, indices []types.ValidatorIndex, index, count uint64) []types.ValidatorIndex {
	n := uint64(len(indices))
	start := n * index / count
	end := n * (index + 1) / count
	committee := make([]types.ValidatorIndex, 0, end-start)
	for i := start; i < end; i++ {
		committee = append(committee, indices[shuffle.ShuffledIndex(i)])
	}
	return committee
}

// ComputeBalanceWeightedSelection takes what no fork but the state's own can tell: a validator's effective balance, and
// the most that one can have.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/beacon-chain.md#new-compute_balance_weighted_selection
func ComputeBalanceWeightedSelection(c *types.Config, effectiveBalance func(types.ValidatorIndex) types.Gwei, maxEffectiveBalance types.Gwei,
	indices []types.ValidatorIndex, seed [32]byte, size uint64, shuffleIndices bool) ([]types.ValidatorIndex, error) {
	const maxRandomValue = 1<<16 - 1
	total := uint64(len(indices))
	if total == 0 {
		return nil, errors.New("balance-weighted selection from no validators")
	}
	var input [32 + 8]byte
	copy(input[:32], seed[:])
	var randomBytes [32]byte
	var shuffle *Shuffler
	if shuffleIndices {
		shuffle = NewShuffler(c, total, seed)
	}
	var selected []types.ValidatorIndex
	for i := uint64(0); uint64(len(selected)) < size; i++ {
		offset := i % 16 * 2
		if offset == 0 {
			binary.LittleEndian.PutUint64(input[32:], i/16)
			randomBytes = sha256.Sum256(input[:])
		}
		next := i % total
		if shuffle != nil {
			next = shuffle.ShuffledIndex(next)
		}
		weight, err := CheckedMul(effectiveBalance(indices[next]), maxRandomValue,
			"weighted effective balance")
		if err != nil {
			return nil, err
		}
		randomValue := types.Gwei(binary.LittleEndian.Uint16(randomBytes[offset : offset+2]))
		if weight >= maxEffectiveBalance*randomValue {
			selected = append(selected, indices[next])
		}
	}
	return selected, nil
}

// ComputeProposerIndices takes the first slot of the epoch.
//
// https://github.com/ethereum/consensus-specs/blob/f6c5571616b2e22b1975a7da6757a026f909c49b/specs/gloas/beacon-chain.md#modified-compute_proposer_indices
func ComputeProposerIndices(c *types.Config, effectiveBalance func(types.ValidatorIndex) types.Gwei, maxEffectiveBalance types.Gwei,
	startSlot types.Slot, seed [32]byte, indices []types.ValidatorIndex) ([]types.ValidatorIndex, error) {
	var input [32 + 8]byte
	copy(input[:32], seed[:])
	proposers := make([]types.ValidatorIndex, c.SlotsPerEpoch)
	for i := range proposers {
		binary.LittleEndian.PutUint64(input[32:], uint64(startSlot)+uint64(i))
		// Each slot draws with its own seed, as the spec's comprehension rebinds seed.
		selected, err := ComputeBalanceWeightedSelection(c, effectiveBalance, maxEffectiveBalance, indices, sha256.Sum256(input[:]), 1, true)
		if err != nil {
			return nil, err
		}
		proposers[i] = selected[0]
	}
	return proposers, nil
}
