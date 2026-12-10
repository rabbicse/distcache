// Tests of the hash against values from RedisBloom's C code.

package murmur2

import "testing"

// TestSum32KnownValues checks the hash against values computed by
// RedisBloom's own MurmurHash2.c (deps/murmur2): two chained rounds, the
// first with seed 0x9747b28c, the second seeded with the first's result. The
// lengths cover the block loop and the tail lengths.
func TestSum32KnownValues(t *testing.T) {
	for _, v := range []struct {
		in   string
		a, b uint32
	}{
		{"a", 0xa2d0b27c, 0x2e36e8b4},
		{"abcdefg", 0xeb595499, 0x3219f5ed},
		{"abcdefgh", 0xc70d55dd, 0xd8fd56f3},
		{"hello world!!", 0x0b2090e6, 0xc4db5756},
		{"The quick brown fox jumps over the lazy dog", 0x1d84d036, 0x40703714},
	} {
		a := Sum32([]byte(v.in), 0x9747b28c)
		if b := Sum32([]byte(v.in), a); a != v.a || b != v.b {
			t.Errorf("Sum32(%q) = %#x, %#x; want %#x, %#x", v.in, a, b, v.a, v.b)
		}
	}
}
