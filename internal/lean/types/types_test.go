package types

import (
	"math"
	"reflect"
	"slices"
	"testing"
)

func TestBitlist(t *testing.T) {
	for _, n := range []int{0, 1, 7, 8, 9, 64, 1000} {
		b := NewBitlist(n)
		if b.Len() != n || b.Count() != 0 || len(b.Indices()) != 0 {
			t.Fatalf("new list of %d: length %d, count %d", n, b.Len(), b.Count())
		}
		var want []ValidatorIndex
		for i := 0; i < n; i += 3 {
			b.Set(i)
			want = append(want, ValidatorIndex(i))
		}
		if b.Len() != n || b.Count() != len(want) || !slices.Equal(b.Indices(), want) {
			t.Fatalf("list of %d: length %d, count %d, indices %v", n, b.Len(), b.Count(), b.Indices())
		}
		if b.Get(n) || b.Get(n+100) {
			t.Fatalf("list of %d has a bit past its end", n)
		}
		if n > 2 {
			for _, size := range []int{0, 1, n - 2, n, n + 9} {
				got := b.Resize(2, size)
				if got.Len() != size {
					t.Fatalf("resized to %d, not %d", got.Len(), size)
				}
				for i := range size {
					if got.Get(i) != b.Get(i+2) {
						t.Fatalf("bit %d of %d moved wrongly", i, n)
					}
				}
			}
		}
	}
	if b := BitlistOf(4, 1); b.Len() != 5 || !slices.Equal(b.Indices(), []ValidatorIndex{1, 4}) {
		t.Errorf("list of bits 1 and 4: %08b", b)
	}
	for _, b := range []Bitlist{nil, {}, {0}} {
		if b.Len() != 0 || b.Count() != 0 || b.Get(0) || len(b.Indices()) != 0 {
			t.Errorf("%v is not empty", b)
		}
	}
}

func TestSlotClock(t *testing.T) {
	c := SlotClock{GenesisTime: 100, SlotMs: 8000}
	for _, test := range []struct {
		ms        uint64
		slot      Slot
		intervals uint64
		next      uint64
	}{
		{0, 0, 0, 100_000},
		{99_999, 0, 0, 100_000},
		{100_000, 0, 0, 101_600},
		{101_599, 0, 0, 101_600},
		{101_600, 0, 1, 103_200},
		{108_000, 1, 5, 109_600},
	} {
		if s, i, n := c.Slot(test.ms), c.Intervals(test.ms), c.NextInterval(test.ms); s != test.slot || i != test.intervals || n != test.next {
			t.Errorf("%d ms: slot %d, %d intervals, next at %d", test.ms, s, i, n)
		}
		if got := c.Interval(test.ms); got != test.intervals%IntervalsPerSlot {
			t.Errorf("%d ms: interval %d", test.ms, got)
		}
	}
	never := SlotClock{GenesisTime: math.MaxUint64, SlotMs: DefaultSlotMs}
	if s, n := never.Slot(1e15), never.NextInterval(1e15); s != 0 || n != math.MaxUint64 {
		t.Errorf("genesis out of range: slot %d, next interval at %d", s, n)
	}
}

// A field that Copy forgets would leave two states changing each other.
func TestStateCopy(t *testing.T) {
	s := &State{
		HistoricalBlockHashes:    []Root{{1}},
		JustifiedSlots:           BitlistOf(1),
		Validators:               []Validator{{Index: 1}},
		JustificationsRoots:      []Root{{2}},
		JustificationsValidators: BitlistOf(2),
	}
	c := s.Copy()
	if !reflect.DeepEqual(s, c) {
		t.Fatal("the copy differs")
	}
	a, b := reflect.ValueOf(s).Elem(), reflect.ValueOf(c).Elem()
	for i := range a.NumField() {
		if f := a.Field(i); f.Kind() == reflect.Slice && f.Len() == 0 {
			t.Errorf("the test leaves %s empty", a.Type().Field(i).Name)
		} else if f.Kind() == reflect.Slice && f.Pointer() == b.Field(i).Pointer() {
			t.Errorf("the copy shares %s", a.Type().Field(i).Name)
		}
	}
}
