// Round trips, the 1/8 rule and the decoders' handling of corrupt input.
package compress

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
)

// jsonLike returns n bytes of JSON-like text, the typical cached value.
func jsonLike(n int) []byte {
	var b bytes.Buffer
	for i := 0; b.Len() < n; i++ {
		fmt.Fprintf(&b, `{"id":%d,"name":"user-%d","email":"user%d@example.com","score":%d.%d,"tags":["a","b","c"]},`,
			i, i, i*31, i*7%1000, i%10)
	}
	return b.Bytes()[:n]
}

// randomBytes returns n incompressible bytes.
func randomBytes(n int, seed uint64) []byte {
	r := rand.New(rand.NewPCG(seed, 2))
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(r.Uint32())
	}
	return b
}

// testInputs are inputs of every shape the encoders must handle.
func testInputs() map[string][]byte {
	in := map[string][]byte{
		"one byte":         {'a'},
		"twelve":           []byte("aaaaaaaaaaaa"),
		"thirteen":         []byte("aaaaaaaaaaaaa"),
		"run 100":          bytes.Repeat([]byte{'x'}, 100),
		"run 100k":         bytes.Repeat([]byte{0}, 100_000),
		"pattern":          bytes.Repeat([]byte("abcdefgh"), 5000),
		"json 1k":          jsonLike(1024),
		"json 4k":          jsonLike(4096),
		"json 16k":         jsonLike(16384),
		"json 200k":        jsonLike(200_000), // matches beyond the 64 KiB LZ4 window
		"random 4k":        randomBytes(4096, 1),
		"random then json": append(randomBytes(70_000, 2), jsonLike(10_000)...),
		"long literal run": append(randomBytes(5000, 3), bytes.Repeat([]byte("z"), 5000)...),
		"text":             []byte(strings.Repeat("the quick brown fox jumps over the lazy dog. ", 200)),
	}
	return in
}

func TestRoundTrip(t *testing.T) {
	for _, alg := range []Algorithm{LZ4, Deflate} {
		for name, src := range testInputs() {
			t.Run(alg.String()+"/"+name, func(t *testing.T) {
				out, ok := Compress(alg, src)
				if !ok {
					if alg == LZ4 && len(src) >= 100 && !strings.HasPrefix(name, "random") {
						t.Fatalf("%d compressible bytes did not compress", len(src))
					}
					return
				}
				if 8*len(out) > 7*len(src) {
					t.Fatalf("kept %d bytes for %d: saves less than an eighth", len(out), len(src))
				}
				got, err := Decompress(alg, out, len(src))
				if err != nil {
					t.Fatalf("Decompress: %v", err)
				}
				if !bytes.Equal(got, src) {
					t.Fatalf("round trip differs")
				}
				if err := Check(alg, out, len(src)); err != nil {
					t.Fatalf("Check: %v", err)
				}
			})
		}
	}
}

func TestOneEighthRule(t *testing.T) {
	for _, alg := range []Algorithm{LZ4, Deflate} {
		if _, ok := Compress(alg, randomBytes(8192, 9)); ok {
			t.Errorf("%s: random data compressed", alg)
		}
		if _, ok := Compress(alg, nil); ok {
			t.Errorf("%s: empty input compressed", alg)
		}
		if _, ok := Compress(alg, []byte("abc")); ok {
			t.Errorf("%s: three bytes compressed", alg)
		}
	}
	if _, ok := Compress(None, jsonLike(4096)); ok {
		t.Error("None compressed")
	}
	if _, ok := Compress(Algorithm(9), jsonLike(4096)); ok {
		t.Error("an unknown algorithm compressed")
	}
	// Exactly at the threshold: worthIt(n) bytes are kept, one more is not.
	for _, n := range []int{8, 9, 15, 16, 17, 4096, 4097} {
		if w := worthIt(n); 8*w > 7*n || 8*(w+1) <= 7*n {
			t.Errorf("worthIt(%d) = %d is not the largest size saving an eighth", n, w)
		}
	}
}

func TestDecodeRejectsCorruptInput(t *testing.T) {
	src := jsonLike(4096)
	for _, alg := range []Algorithm{LZ4, Deflate} {
		out, ok := Compress(alg, src)
		if !ok {
			t.Fatalf("%s did not compress", alg)
		}
		// A wrong declared length, longer or shorter.
		for _, n := range []int{len(src) - 1, len(src) + 1, 1} {
			if _, err := Decompress(alg, out, n); err == nil {
				t.Errorf("%s: length %d accepted", alg, n)
			}
		}
		// Every truncation.
		for i := 0; i < len(out); i++ {
			if _, err := Decompress(alg, out[:i], len(src)); err == nil {
				t.Errorf("%s: truncation to %d accepted", alg, i)
				break
			}
		}
		// Trailing garbage.
		if _, err := Decompress(alg, append(bytes.Clone(out), 0, 1, 2), len(src)); err == nil {
			t.Errorf("%s: trailing bytes accepted", alg)
		}
		// Invalid lengths.
		if _, err := Decompress(alg, out, 0); err == nil {
			t.Errorf("%s: length 0 accepted", alg)
		}
		if _, err := Decompress(alg, out, -5); err == nil {
			t.Errorf("%s: negative length accepted", alg)
		}
	}
	if _, err := Decompress(Algorithm(7), []byte{1}, 1); err == nil {
		t.Error("unknown algorithm accepted")
	}
	if err := Check(None, []byte{1}, 1); err == nil {
		t.Error("Check accepted None")
	}
}

func TestLZ4DecoderHostileBlocks(t *testing.T) {
	for name, tc := range map[string]struct {
		src []byte
		n   int
	}{
		"empty":                 {nil, 1},
		"offset zero":           {[]byte{0x10, 'a', 0, 0, 0x50, 1, 2, 3, 4, 5}, 10},
		"offset before start":   {[]byte{0x10, 'a', 2, 0, 0x00}, 10},
		"literals past input":   {[]byte{0xF0, 200}, 300},
		"literals past output":  {[]byte{0x50, 1, 2, 3, 4, 5}, 3},
		"match past output":     {[]byte{0x1F, 'a', 1, 0, 255, 255, 10}, 20},
		"endless 255 run":       {append([]byte{0xF0}, bytes.Repeat([]byte{255}, 1000)...), 100},
		"missing offset":        {[]byte{0x10, 'a', 1}, 10},
		"length run cut off":    {[]byte{0x1F, 'a', 1, 0, 255}, 1000},
		"short output":          {[]byte{0x20, 'a', 'b'}, 5},
		"literal length cutoff": {[]byte{0xF0}, 100},
	} {
		if err := lz4Decode(make([]byte, tc.n), tc.src); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// A valid overlapping match: one literal repeated by a match of 9.
	dst := make([]byte, 10)
	if err := lz4Decode(dst, []byte{0x15, 'a', 1, 0, 0x00}); err != nil || string(dst) != "aaaaaaaaaa" {
		t.Errorf("overlapping match: %q, %v", dst, err)
	}
}

// TestLZ4BlockRules checks the format rules other LZ4 decoders rely on: the
// block ends with at least five literals and no match starts in the last
// twelve bytes.
func TestLZ4BlockRules(t *testing.T) {
	for name, src := range testInputs() {
		out, ok := Compress(LZ4, src)
		if !ok {
			continue
		}
		pos, s := 0, 0
		for {
			tok := out[s]
			s++
			lits := int(tok >> 4)
			if lits == 15 {
				for {
					b := out[s]
					s++
					lits += int(b)
					if b != 255 {
						break
					}
				}
			}
			s += lits
			pos += lits
			if s == len(out) {
				if lits < lz4LastLiterals && len(src) >= lz4LastLiterals {
					t.Errorf("%s: last sequence has %d literals", name, lits)
				}
				break
			}
			if pos > len(src)-lz4MatchLimit {
				t.Errorf("%s: a match starts at %d of %d", name, pos, len(src))
			}
			s += 2
			match := int(tok & 15)
			if match == 15 {
				for {
					b := out[s]
					s++
					match += int(b)
					if b != 255 {
						break
					}
				}
			}
			pos += match + lz4MinMatch
		}
		if pos != len(src) {
			t.Errorf("%s: sequences cover %d of %d bytes", name, pos, len(src))
		}
	}
}

func TestParseAndNames(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want Algorithm
		ok   bool
	}{{"lz4", LZ4, true}, {"LZ4", LZ4, true}, {"deflate", Deflate, true}, {"Deflate", Deflate, true}, {"zstd", None, false}, {"none", None, false}} {
		if got, ok := Parse(tc.in); got != tc.want || ok != tc.ok {
			t.Errorf("Parse(%q) = %v, %v", tc.in, got, ok)
		}
	}
	for a, want := range map[Algorithm]string{None: "none", LZ4: "lz4", Deflate: "deflate", 9: "unknown"} {
		if a.String() != want {
			t.Errorf("%d.String() = %q", a, a.String())
		}
	}
	if !PlausibleLen(10, 1000) || PlausibleLen(10, 1_000_000) || PlausibleLen(10, 0) {
		t.Error("PlausibleLen bounds")
	}
}

// TestCompressAllocations checks that the pools keep compression to the one
// allocation of its result, and LZ4 decompression to its output.
func TestCompressAllocations(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector drops pooled objects at random")
	}
	src := jsonLike(4096)
	for _, alg := range []Algorithm{LZ4, Deflate} {
		out, _ := Compress(alg, src)
		Compress(alg, src) // warm the pools
		if n := testing.AllocsPerRun(100, func() { Compress(alg, src) }); n > 1 {
			t.Errorf("%s Compress: %.1f allocations, want 1", alg, n)
		}
		dst := make([]byte, len(src))
		if n := testing.AllocsPerRun(100, func() { _ = DecompressInto(alg, dst, out) }); n > 0 {
			t.Errorf("%s DecompressInto: %.1f allocations, want 0", alg, n)
		}
	}
}
