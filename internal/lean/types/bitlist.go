package types

import "math/bits"

const maxBitlistBytes = JustificationValidatorsLimit/8 + 1

func BitlistLen(b []byte) uint64 {
	for i := len(b) - 1; i >= 0; i-- {
		if b[i] != 0 {
			return uint64(i)*8 + uint64(bits.Len8(b[i])-1)
		}
	}
	return 0
}

func BitlistGet(b []byte, i uint64) bool {
	if i >= BitlistLen(b) {
		return false
	}
	return bitlistRawGet(b, i)
}

func bitlistRawGet(b []byte, i uint64) bool {
	if i/8 >= uint64(len(b)) {
		return false
	}
	return b[i/8]&(1<<(i%8)) != 0
}

func BitlistSet(b []byte, i uint64) {
	if i >= BitlistLen(b) || i/8 >= uint64(len(b)) {
		return
	}
	b[i/8] |= 1 << (i % 8)
}

func BitlistCount(b []byte) uint64 {
	length := BitlistLen(b)
	if length == 0 {
		return 0
	}
	lastByte := int(length / 8)
	var count uint64
	for _, v := range b[:lastByte+1] {
		count += uint64(bits.OnesCount8(v))
	}
	return count - 1
}

func NewBitlistSSZ(length uint64) []byte {
	numBytes, ok := bitlistByteLen(length)
	if !ok {
		return []byte{0x01}
	}
	data := make([]byte, numBytes)
	data[length/8] |= 1 << (length % 8)
	return data
}

func BitlistFromIndices(ids []uint64) []byte {
	if len(ids) == 0 {
		return NewBitlistSSZ(0)
	}
	maxID := uint64(0)
	for _, id := range ids {
		if id > maxID {
			maxID = id
		}
	}
	if maxID == ^uint64(0) {
		return NewBitlistSSZ(0)
	}
	bits := NewBitlistSSZ(maxID + 1)
	for _, id := range ids {
		BitlistSet(bits, id)
	}
	return bits
}

func BitlistIndices(b []byte) []uint64 {
	length := BitlistLen(b)
	if length == 0 {
		return nil
	}
	lastByte := int(length / 8)
	var indices []uint64
	for i := 0; i <= lastByte; i++ {
		v := b[i]
		if i == lastByte {
			v &^= 1 << (length % 8)
		}
		for v != 0 {
			bit := uint64(bits.TrailingZeros8(v))
			indices = append(indices, uint64(i)*8+bit)
			v &= v - 1
		}
	}
	return indices
}

func BitlistExtend(b []byte, newLen uint64) []byte {
	oldLen := BitlistLen(b)
	if newLen <= oldLen {
		return b
	}
	needed, ok := bitlistByteLen(newLen)
	if !ok {
		return b
	}
	if oldLen < uint64(len(b))*8 {
		b[oldLen/8] &^= 1 << (oldLen % 8)
	}
	for len(b) < needed {
		b = append(b, 0)
	}
	b[newLen/8] |= 1 << (newLen % 8)
	return b
}

func bitlistByteLen(length uint64) (int, bool) {
	n := length/8 + 1
	if n > maxBitlistBytes {
		return 0, false
	}
	return int(n), true
}

// BitlistIsSubset reports whether every bit set in sub is also set in super.
func BitlistIsSubset(super, sub []byte) bool {
	subLen := BitlistLen(sub)
	if subLen == 0 {
		return true
	}
	superLen := BitlistLen(super)
	subLast := int(subLen / 8)
	superLast := int(superLen / 8)
	for i := 0; i <= subLast; i++ {
		subByte := sub[i]
		if i == subLast {
			subByte &^= 1 << (subLen % 8)
		}
		if subByte == 0 {
			continue
		}
		if i > superLast {
			return false
		}
		superByte := super[i]
		if i == superLast {
			superByte &^= 1 << (superLen % 8)
		}
		if subByte&^superByte != 0 {
			return false
		}
	}
	return true
}
