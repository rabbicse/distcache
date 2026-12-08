package xxh3

import (
	"fmt"
	"testing"
)

// vectors were produced with the reference xxhash.h 0.8 (XXH3_64bits) over
// the input byte(i*31+7), i = 0..len-1, and cover every length branch:
// 0, 1-3, 4-8, 9-16, 17-128, 129-240 and the long path (several blocks).
var vectors = []struct {
	n    int
	want uint64
}{
	{0, 0x2d06800538d394c2},
	{1, 0x4c5cca45d0f4811f},
	{2, 0xa7e250c97710ff27},
	{3, 0x15f7093b173d005c},
	{4, 0xdca012f95811b6b9},
	{5, 0xb290cafc7b254345},
	{8, 0xdec6a9a43575982e},
	{9, 0xcbe393399f17ffbd},
	{15, 0x545e19990471dc37},
	{16, 0x7e484c18d74895d0},
	{17, 0x208bde5ee2bed407},
	{31, 0xa937652b0119ca11},
	{32, 0x03df0ac5255d1446},
	{33, 0x199a362122d71f46},
	{64, 0xdd30702ab46b3745},
	{96, 0xd245cd2541582982},
	{128, 0xf92b70eaa21a6288},
	{129, 0xf8f76713f2bb60fa},
	{130, 0x303a2c3823c3c34a},
	{160, 0xc90911ffcef461e2},
	{192, 0x084028fa06f01d30},
	{239, 0xcaa9b7a588464745},
	{240, 0xccc7375172c41f03},
	{241, 0x0b3b630948ce4a00},
	{255, 0x89932170686cdd9a},
	{256, 0xec85b75bafe6ca74},
	{257, 0x12ef0ff633841459},
	{512, 0xefc2e52d1c2ffbaa},
	{1000, 0x989765d0ea7a5ecd},
	{1024, 0x23bc880ebf0d29c6},
	{2048, 0x19f6f9c987331373},
	{4096, 0xa3c19f8174cde0bb},
}

func vectorInput(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i*31 + 7)
	}
	return b
}

func TestSum64Vectors(t *testing.T) {
	for _, v := range vectors {
		if got := Sum64(vectorInput(v.n)); got != v.want {
			t.Errorf("len %d: got %016x want %016x", v.n, got, v.want)
		}
	}
}

// TestSum64Hello checks the digest the Redis documentation shows for "Hello".
func TestSum64Hello(t *testing.T) {
	if got := fmt.Sprintf("%016x", Sum64([]byte("Hello"))); got != "38e23bf5a2a77616" {
		t.Fatalf("got %s", got)
	}
}

func BenchmarkSum64(b *testing.B) {
	for _, n := range []int{0, 3, 8, 16, 64, 200, 1024, 65536} {
		buf := vectorInput(n)
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			b.SetBytes(int64(n))
			for i := 0; i < b.N; i++ {
				Sum64(buf)
			}
		})
	}
}

// sanityVectors are the XXH3_64bits (seed 0) values of the official xxhsum
// sanity check: the input is sanityBuffer, at lengths that reach every code
// path including block boundaries and the overlapping last stripe.
var sanityVectors = []struct {
	n    int
	want uint64
}{
	{0, 0x2d06800538d394c2},
	{1, 0xc44bdff4074eecdb},
	{6, 0x27b56a84cd2d7325},
	{12, 0xa713daf0dfbb77e7},
	{24, 0xa3fe70bf9d3510eb},
	{48, 0x397da259ecba1f11},
	{80, 0xbcdefbbb2c47c90a},
	{195, 0xcd94217ee362ec3a},
	{403, 0xcdeb804d65c6dea4},
	{512, 0x617e49599013cb6b},
	{2048, 0xdd59e2c3a5f038e0},
	{2240, 0x6e73a90539cf2948},
	{2367, 0xcb37aeb9e5d361ed},
}

// sanityBuffer is the xxhsum sanity buffer: byteGen starts at PRIME32 and each
// byte is its top 8 bits, then byteGen is multiplied by PRIME64.
func sanityBuffer(n int) []byte {
	b := make([]byte, n)
	gen := uint64(2654435761)
	for i := range b {
		b[i] = byte(gen >> 56)
		gen *= 11400714785074694797
	}
	return b
}

func TestSum64SanityVectors(t *testing.T) {
	for _, v := range sanityVectors {
		if got := Sum64(sanityBuffer(v.n)); got != v.want {
			t.Errorf("sanity len %d: got %016x want %016x", v.n, got, v.want)
		}
	}
}
