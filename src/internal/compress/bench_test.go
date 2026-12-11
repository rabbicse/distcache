// Benchmarks of both algorithms on 1, 4 and 16 KiB of JSON-like and random
// data: compression and decompression time, allocations, and the ratio
// (reported as the "ratio" metric: original bytes over stored bytes, 1 when
// the value would be stored uncompressed).
//
//	go test ./src/internal/compress -run '^$' -bench . -benchmem
package compress

import (
	"fmt"
	"testing"
)

// benchInputs are the benchmark data sets.
func benchInputs() []struct {
	name string
	data []byte
} {
	var out []struct {
		name string
		data []byte
	}
	for _, n := range []int{1 << 10, 4 << 10, 16 << 10} {
		out = append(out,
			struct {
				name string
				data []byte
			}{fmt.Sprintf("json-%dk", n>>10), jsonLike(n)},
			struct {
				name string
				data []byte
			}{fmt.Sprintf("random-%dk", n>>10), randomBytes(n, uint64(n))})
	}
	return out
}

func BenchmarkCompress(b *testing.B) {
	for _, alg := range []Algorithm{LZ4, Deflate} {
		for _, in := range benchInputs() {
			b.Run(alg.String()+"/"+in.name, func(b *testing.B) {
				out, ok := Compress(alg, in.data)
				ratio := 1.0
				if ok {
					ratio = float64(len(in.data)) / float64(len(out))
				}
				b.SetBytes(int64(len(in.data)))
				b.ReportAllocs()
				for b.Loop() {
					Compress(alg, in.data)
				}
				b.ReportMetric(ratio, "ratio")
			})
		}
	}
}

func BenchmarkDecompress(b *testing.B) {
	for _, alg := range []Algorithm{LZ4, Deflate} {
		for _, in := range benchInputs() {
			out, ok := Compress(alg, in.data)
			if !ok {
				continue // stored uncompressed: nothing to decompress
			}
			b.Run(alg.String()+"/"+in.name, func(b *testing.B) {
				b.SetBytes(int64(len(in.data)))
				b.ReportAllocs()
				for b.Loop() {
					if _, err := Decompress(alg, out, len(in.data)); err != nil {
						b.Fatal(err)
					}
				}
				b.ReportMetric(float64(len(in.data))/float64(len(out)), "ratio")
			})
		}
	}
}
