package transition

import "math/bits"

// Bit reports bit i of an SSZ bitvector or bitlist, which packs bits from the low bit of each byte.
func Bit(b []byte, i uint64) bool {
	return b[i/8]>>(i%8)&1 == 1
}

// BitlistLen returns how many bits an SSZ bitlist holds: the bits below its highest set bit, which
// marks the end. Decoding refuses a bitlist without one.
func BitlistLen(b []byte) uint64 {
	last := b[len(b)-1]
	n := (uint64(len(b)) - 1) * 8
	for last > 1 {
		last >>= 1
		n++
	}
	return n
}

// SetBit sets bit i of an SSZ bitvector to v.
func SetBit(b []byte, i uint64, v bool) {
	mask := byte(1) << (i % 8)
	b[i/8] &^= mask
	if v {
		b[i/8] |= mask
	}
}

// BitlistCount returns how many bits an SSZ bitlist sets, leaving out the bit that marks its end.
func BitlistCount(b []byte) int {
	count := -1
	for _, x := range b {
		count += bits.OnesCount8(x)
	}
	return count
}
