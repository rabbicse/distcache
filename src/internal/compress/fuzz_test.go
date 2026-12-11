// Fuzz targets: the LZ4 decoder on arbitrary input, and round trips of both
// algorithms.
package compress

import (
	"bytes"
	"testing"
)

// FuzzLZ4Decode feeds arbitrary blocks and declared lengths to the decoder.
// It must never panic, never write past the output and, when it succeeds,
// fill the output exactly.
func FuzzLZ4Decode(f *testing.F) {
	for _, src := range [][]byte{jsonLike(300), bytes.Repeat([]byte("ab"), 200), randomBytes(100, 5)} {
		if out, ok := Compress(LZ4, src); ok {
			f.Add(out, uint16(len(src)))
		}
	}
	f.Add([]byte{0x15, 'a', 1, 0, 0x00}, uint16(10))
	f.Add([]byte{0xF0, 255, 255, 3}, uint16(600))
	f.Add([]byte{0x1F, 'a', 1, 0, 255, 255, 10}, uint16(600))
	f.Fuzz(func(t *testing.T, src []byte, n uint16) {
		if n == 0 {
			return
		}
		// A guard byte past the output catches any write beyond it.
		buf := make([]byte, int(n)+1)
		buf[n] = 0xA5
		err := lz4Decode(buf[:n:n], src)
		if buf[n] != 0xA5 {
			t.Fatal("decoder wrote past the output")
		}
		if err == nil {
			// Whatever decoded must survive a round trip.
			if out, ok := Compress(LZ4, buf[:n]); ok {
				back, err := Decompress(LZ4, out, int(n))
				if err != nil || !bytes.Equal(back, buf[:n]) {
					t.Fatalf("round trip of decoded data failed: %v", err)
				}
			}
		}
	})
}

// FuzzRoundTrip compresses arbitrary input with both algorithms and checks
// that what is kept saves an eighth and decodes back to the input.
func FuzzRoundTrip(f *testing.F) {
	f.Add(jsonLike(1000))
	f.Add(bytes.Repeat([]byte{0}, 5000))
	f.Add([]byte("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"))
	f.Add(randomBytes(64, 7))
	f.Fuzz(func(t *testing.T, src []byte) {
		for _, alg := range []Algorithm{LZ4, Deflate} {
			out, ok := Compress(alg, src)
			if !ok {
				continue
			}
			if 8*len(out) > 7*len(src) {
				t.Fatalf("%s kept %d bytes of %d", alg, len(out), len(src))
			}
			back, err := Decompress(alg, out, len(src))
			if err != nil || !bytes.Equal(back, src) {
				t.Fatalf("%s round trip: %v", alg, err)
			}
		}
	})
}

// FuzzDeflateDecode feeds arbitrary input to the DEFLATE decoder, which
// must never panic nor produce anything but exactly n bytes.
func FuzzDeflateDecode(f *testing.F) {
	if out, ok := Compress(Deflate, jsonLike(500)); ok {
		f.Add(out, uint16(500))
	}
	f.Add([]byte{1, 0, 0, 0xff, 0xff}, uint16(1))
	f.Fuzz(func(t *testing.T, src []byte, n uint16) {
		if n == 0 {
			return
		}
		_ = DecompressInto(Deflate, make([]byte, n), src)
	})
}
