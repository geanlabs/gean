package izar

import "math/bits"

// bit reports bit i of an SSZ bitvector or bitlist, which packs bits from the low bit of each byte.
func bit(b []byte, i uint64) bool {
	return b[i/8]>>(i%8)&1 == 1
}

// bitlistLen returns how many bits an SSZ bitlist holds: the bits below its highest set bit, which
// marks the end. Decoding refuses a bitlist without one.
func bitlistLen(b []byte) uint64 {
	last := b[len(b)-1]
	n := (uint64(len(b)) - 1) * 8
	for last > 1 {
		last >>= 1
		n++
	}
	return n
}

// setBit sets bit i of an SSZ bitvector to v.
func setBit(b []byte, i uint64, v bool) {
	mask := byte(1) << (i % 8)
	b[i/8] &^= mask
	if v {
		b[i/8] |= mask
	}
}

// bitlistCount returns how many bits an SSZ bitlist sets, leaving out the bit that marks its end.
func bitlistCount(b []byte) int {
	count := -1
	for _, x := range b {
		count += bits.OnesCount8(x)
	}
	return count
}
