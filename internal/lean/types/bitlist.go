package types

import (
	"math/bits"

	"github.com/ethereum/go-ethereum/common/hexutil"
)

// Bitlist is a list of bits as SSZ encodes it: packed from the low bit of each byte, with one more
// bit set to mark the end. Without that bit, as when nil, it is an empty list.
type Bitlist []byte

// NewBitlist returns a list of n bits, all zero.
func NewBitlist(n int) Bitlist {
	b := make(Bitlist, n/8+1)
	b[n/8] = 1 << (n % 8)
	return b
}

// BitlistOf returns the shortest list with the bits at the given indices set.
func BitlistOf(indices ...ValidatorIndex) Bitlist {
	n := 0
	for _, i := range indices {
		n = max(n, int(i)+1) //nolint:gosec // an index is below ValidatorRegistryLimit
	}
	b := NewBitlist(n)
	for _, i := range indices {
		b.Set(int(i)) //nolint:gosec // as above
	}
	return b
}

func (b Bitlist) Len() int {
	if len(b) == 0 {
		return 0
	}
	return max(0, len(b)*8-bits.LeadingZeros8(b[len(b)-1])-1)
}

// Get reports bit i. A bit past the end is not set.
func (b Bitlist) Get(i int) bool {
	return i < b.Len() && b[i/8]>>(i%8)&1 == 1
}

// Set sets bit i, which must be within the list.
func (b Bitlist) Set(i int) {
	if i >= b.Len() {
		panic("bit past the end of a bitlist")
	}
	b[i/8] |= 1 << (i % 8)
}

func (b Bitlist) Count() int {
	n := 0
	for _, x := range b {
		n += bits.OnesCount8(x)
	}
	return max(0, n-1)
}

// Indices returns which bits are set, in order.
func (b Bitlist) Indices() []ValidatorIndex {
	indices := make([]ValidatorIndex, 0, b.Count())
	n := b.Len()
	for i, x := range b {
		for ; x != 0; x &= x - 1 {
			if j := i*8 + bits.TrailingZeros8(x); j < n {
				indices = append(indices, ValidatorIndex(j)) //nolint:gosec // never negative
			}
		}
	}
	return indices
}

// Resize returns a new list of n bits that starts at bit from of b. Bits past the end of b are zero.
func (b Bitlist) Resize(from, n int) Bitlist {
	out := NewBitlist(n)
	for i := range min(n, b.Len()-from) {
		if b.Get(from + i) {
			out.Set(i)
		}
	}
	return out
}

func (b Bitlist) MarshalText() ([]byte, error)     { return hexutil.Bytes(b).MarshalText() }
func (b *Bitlist) UnmarshalText(text []byte) error { return (*hexutil.Bytes)(b).UnmarshalText(text) }

// IsSubsetOf reports whether every bit that is set in b is set in other.
func (b Bitlist) IsSubsetOf(other Bitlist) bool {
	for _, i := range b.Indices() {
		if !other.Get(int(i)) { //nolint:gosec // an index of b
			return false
		}
	}
	return true
}
