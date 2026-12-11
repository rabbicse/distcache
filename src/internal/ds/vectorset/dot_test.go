package vectorset

import (
	"math/rand/v2"
	"testing"
)

// The fast dot product must agree exactly with the plain one at every length,
// including the tail that does not fill a vector register, and at the
// extremes of int8.
func TestDotQ8MatchesGeneric(t *testing.T) {
	r := rand.New(rand.NewPCG(7, 11))
	lengths := []int{4096, 65536}
	for n := range 301 {
		lengths = append(lengths, n)
	}
	fills := map[string]func() int8{
		"random": func() int8 { return int8(r.IntN(256) - 128) },
		"min":    func() int8 { return -128 },
		"max":    func() int8 { return 127 },
	}
	for name, fill := range fills {
		for _, n := range lengths {
			// An odd offset makes the loads unaligned.
			x, y := make([]int8, n+1)[1:], make([]int8, n+3)[3:]
			for i := range n {
				x[i], y[i] = fill(), fill()
			}
			if got, want := dotQ8(x, y), dotQ8Generic(x, y); got != want {
				t.Fatalf("%s, length %d: dotQ8 = %d, want %d", name, n, got, want)
			}
		}
	}
}
