package types

import "testing"

func TestNewBitlistSSZ(t *testing.T) {
	bl := NewBitlistSSZ(8)
	if BitlistLen(bl) != 8 {
		t.Fatalf("expected length 8, got %d", BitlistLen(bl))
	}
	for i := range uint64(8) {
		if BitlistGet(bl, i) {
			t.Fatalf("bit %d should be false", i)
		}
	}
}

func TestBitlistSetAndGet(t *testing.T) {
	bl := NewBitlistSSZ(16)
	BitlistSet(bl, 0)
	BitlistSet(bl, 5)
	BitlistSet(bl, 15)
	if !BitlistGet(bl, 0) || !BitlistGet(bl, 5) || !BitlistGet(bl, 15) {
		t.Fatal("set bits not readable")
	}
	if BitlistGet(bl, 1) || BitlistGet(bl, 14) {
		t.Fatal("unset bits should be false")
	}
	if BitlistCount(bl) != 3 {
		t.Fatalf("expected count 3, got %d", BitlistCount(bl))
	}
}

func TestBitlistSetDoesNotMoveDelimiter(t *testing.T) {
	bl := NewBitlistSSZ(4)
	BitlistSet(bl, 4)
	BitlistSet(bl, 7)
	if got := BitlistLen(bl); got != 4 {
		t.Fatalf("BitlistLen after out-of-range set=%d, want 4", got)
	}
}

func TestBitlistExtend(t *testing.T) {
	bl := NewBitlistSSZ(4)
	BitlistSet(bl, 1)
	BitlistSet(bl, 3)
	bl = BitlistExtend(bl, 10)
	if BitlistLen(bl) != 10 {
		t.Fatalf("expected length 10, got %d", BitlistLen(bl))
	}
	if !BitlistGet(bl, 1) || !BitlistGet(bl, 3) {
		t.Fatal("original bits lost after extend")
	}
	if BitlistGet(bl, 5) {
		t.Fatal("extended bits should be false")
	}
}

func TestBitlistEmpty(t *testing.T) {
	bl := NewBitlistSSZ(0)
	if BitlistLen(bl) != 0 {
		t.Fatalf("expected length 0, got %d", BitlistLen(bl))
	}
	if BitlistCount(bl) != 0 {
		t.Fatalf("expected count 0, got %d", BitlistCount(bl))
	}
	if BitlistGet(bl, 0) {
		t.Fatal("terminator bit must not be exposed as data")
	}
}

func TestBitlistFromRawBytes(t *testing.T) {
	bl := []byte{0x0d}
	if BitlistLen(bl) != 3 {
		t.Fatalf("expected length 3, got %d", BitlistLen(bl))
	}
	if !BitlistGet(bl, 0) || BitlistGet(bl, 1) || !BitlistGet(bl, 2) {
		t.Fatal("incorrect bits")
	}
}

func TestBitlistIndices(t *testing.T) {
	bl := NewBitlistSSZ(8)
	BitlistSet(bl, 0)
	BitlistSet(bl, 3)
	BitlistSet(bl, 7)

	got := BitlistIndices(bl)
	want := []uint64{0, 3, 7}
	if len(got) != len(want) {
		t.Fatalf("indices=%v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("indices=%v, want %v", got, want)
		}
	}
}

func TestBitlistFromIndices(t *testing.T) {
	bits := BitlistFromIndices([]uint64{0, 3, 7})
	if !BitlistGet(bits, 0) || !BitlistGet(bits, 3) || !BitlistGet(bits, 7) {
		t.Fatal("expected bits 0, 3, 7 set")
	}
	if BitlistGet(bits, 1) || BitlistGet(bits, 5) {
		t.Fatal("bits 1, 5 should not be set")
	}
	if BitlistLen(bits) != 8 {
		t.Fatalf("expected length 8, got %d", BitlistLen(bits))
	}
}

func TestBitlistHandlesUnrepresentableLengths(t *testing.T) {
	bits := NewBitlistSSZ(^uint64(0))
	if BitlistLen(bits) != 0 {
		t.Fatalf("unrepresentable bitlist length=%d, want 0", BitlistLen(bits))
	}

	bits = NewBitlistSSZ(1)
	BitlistSet(bits, 0)
	extended := BitlistExtend(bits, ^uint64(0))
	if BitlistLen(extended) != 1 || !BitlistGet(extended, 0) {
		t.Fatalf("overflow extend changed bitlist: len=%d bits=%x", BitlistLen(extended), extended)
	}

	bits = BitlistFromIndices([]uint64{^uint64(0)})
	if BitlistLen(bits) != 0 || BitlistCount(bits) != 0 {
		t.Fatalf("unrepresentable indices produced len=%d count=%d", BitlistLen(bits), BitlistCount(bits))
	}
}

func TestBitlistCountAndIndicesEdgeCases(t *testing.T) {
	for _, tc := range []struct {
		name  string
		bits  []byte
		count uint64
		ids   []uint64
	}{
		{"nil", nil, 0, nil},
		{"zero_byte", []byte{0x00}, 0, nil},
		{"empty_ssz", []byte{0x01}, 0, nil},
		{"trailing_zero", []byte{0x05, 0x01, 0x00}, 2, []uint64{0, 2}},
		{"sparse_multi_byte", []byte{0x81, 0x00, 0x02, 0x01}, 3, []uint64{0, 7, 17}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := BitlistCount(tc.bits); got != tc.count {
				t.Fatalf("BitlistCount=%d, want %d", got, tc.count)
			}
			gotIDs := BitlistIndices(tc.bits)
			if len(gotIDs) != len(tc.ids) {
				t.Fatalf("BitlistIndices=%v, want %v", gotIDs, tc.ids)
			}
			for i := range tc.ids {
				if gotIDs[i] != tc.ids[i] {
					t.Fatalf("BitlistIndices=%v, want %v", gotIDs, tc.ids)
				}
			}
		})
	}
}

func TestBitlistIsSubset(t *testing.T) {
	super := NewBitlistSSZ(5)
	BitlistSet(super, 0)
	BitlistSet(super, 2)

	subEqual := NewBitlistSSZ(5)
	BitlistSet(subEqual, 0)
	BitlistSet(subEqual, 2)
	if !BitlistIsSubset(super, subEqual) {
		t.Fatal("equal bitlist should be a subset")
	}

	// sub has length 6 (delimiter bit at index 6), super has length 5 (delimiter bit at index 5).
	// Bit 5 in sub must not match super's delimiter bit at index 5.
	subWithBitAtSuperDelimiter := NewBitlistSSZ(6)
	BitlistSet(subWithBitAtSuperDelimiter, 5)
	if BitlistIsSubset(super, subWithBitAtSuperDelimiter) {
		t.Fatal("sub bit at super delimiter position must not match")
	}

	// Longer sub with no set bits beyond super's length is still a subset.
	subLongerEmptyTail := NewBitlistSSZ(16)
	BitlistSet(subLongerEmptyTail, 2)
	if !BitlistIsSubset(super, subLongerEmptyTail) {
		t.Fatal("subset with zero tail beyond super length should be accepted")
	}

	if !BitlistIsSubset(super, NewBitlistSSZ(0)) {
		t.Fatal("empty bitlist should be a subset of any bitlist")
	}
	if BitlistIsSubset(NewBitlistSSZ(0), super) {
		t.Fatal("non-empty bitlist should not be a subset of empty bitlist")
	}
}

func BenchmarkBitlistCount(b *testing.B) {
	bl := NewBitlistSSZ(4096)
	for i := uint64(0); i < 4096; i += 3 {
		BitlistSet(bl, i)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = BitlistCount(bl)
	}
}

func BenchmarkBitlistIndices(b *testing.B) {
	bl := NewBitlistSSZ(4096)
	for i := uint64(0); i < 4096; i += 3 {
		BitlistSet(bl, i)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = BitlistIndices(bl)
	}
}

func BenchmarkBitlistIsSubset(b *testing.B) {
	super := NewBitlistSSZ(4096)
	sub := NewBitlistSSZ(4096)
	for i := uint64(0); i < 4096; i += 2 {
		BitlistSet(super, i)
	}
	for i := uint64(0); i < 4096; i += 4 {
		BitlistSet(sub, i)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if !BitlistIsSubset(super, sub) {
			b.Fatal("expected subset")
		}
	}
}
