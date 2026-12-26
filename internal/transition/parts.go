package transition

import (
	"runtime"
	"sync"
)

// minPart is how many validators are worth a goroutine.
const minPart = 1 << 13

// InParts calls f at once for parts of 0 up to n that together are all of it, and returns when all have. The networks have
// so many validators that to read them all takes a core long.
func InParts(n int, f func(start, end int)) {
	size := max(minPart, (n+runtime.GOMAXPROCS(0)-1)/runtime.GOMAXPROCS(0))
	if n <= size {
		f(0, n)
		return
	}
	var group sync.WaitGroup
	for start := 0; start < n; start += size {
		group.Go(func() { f(start, min(start+size, n)) })
	}
	group.Wait()
}
