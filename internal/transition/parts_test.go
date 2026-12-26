package transition

import (
	"runtime"
	"sync/atomic"
	"testing"
)

func TestInParts(t *testing.T) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(3))
	for _, n := range []int{0, 1, minPart, minPart + 1, 3*minPart + 1, 10*minPart + 7} {
		seen, calls := make([]int32, n), atomic.Int32{}
		InParts(n, func(start, end int) {
			calls.Add(1)
			for i := start; i < end; i++ {
				seen[i]++
			}
		})
		for i, times := range seen {
			if times != 1 {
				t.Fatalf("%d of %d is in %d parts", i, n, times)
			}
		}
		if got := calls.Load(); got > 3 || (n > minPart) != (got > 1) {
			t.Errorf("%d parts of %d", got, n)
		}
	}
}
