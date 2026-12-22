// Tests that the gpuproto reference distances equal the vector set's own.

package vectorset

import (
	"math"
	"math/rand"
	"testing"

	"github.com/rabbicse/distcache/src/gpuproto"
)

// TestGPURefMatchesCPU proves the gpuproto reference distances are bit-identical
// to the distance functions the CPU index uses.
func TestGPURefMatchesCPU(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	for _, dim := range []int{1, 7, 8, 100, 1041, 2048} {
		x8, y8 := make([]int8, dim), make([]int8, dim)
		xf, yf := make([]float32, dim), make([]float32, dim)
		for n := 0; n < 10000; n++ {
			for i := 0; i < dim; i++ {
				x8[i], y8[i] = int8(rng.Intn(255)-127), int8(rng.Intn(255)-127)
				xf[i], yf[i] = rng.Float32()*2-1, rng.Float32()*2-1
			}
			ra, rb := rng.Float32()*4, rng.Float32()*4
			if n%97 == 0 {
				ra = 0
			}
			if got, want := gpuproto.DistQ8(x8, y8, ra, rb), distQ8(x8, y8, ra, rb); math.Float32bits(got) != math.Float32bits(want) {
				t.Fatalf("dim %d: DistQ8 = %v, want %v", dim, got, want)
			}
			if got, want := gpuproto.DistF32(xf, yf), distF32(xf, yf); math.Float32bits(got) != math.Float32bits(want) {
				t.Fatalf("dim %d: DistF32 = %v, want %v", dim, got, want)
			}
		}
	}
}
