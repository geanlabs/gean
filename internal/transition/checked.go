package transition

import (
	"fmt"
	"math/bits"
)

// The spec's uint64 arithmetic raises on overflow, which makes the transition invalid; where its
// operands can reach that, gean checks rather than wraps.

func CheckedAdd[T ~uint64](a, b T, what string) (T, error) {
	sum, carry := bits.Add64(uint64(a), uint64(b), 0)
	if carry != 0 {
		return 0, fmt.Errorf("%s overflows", what)
	}
	return T(sum), nil
}

func CheckedMul[T ~uint64](a, b T, what string) (T, error) {
	high, product := bits.Mul64(uint64(a), uint64(b))
	if high != 0 {
		return 0, fmt.Errorf("%s overflows", what)
	}
	return T(product), nil
}

func CheckedSub[T ~uint64](a, b T, what string) (T, error) {
	if a < b {
		return 0, fmt.Errorf("%s is negative", what)
	}
	return a - b, nil
}
