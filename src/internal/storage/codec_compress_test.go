// Tests of the compressed snapshot format (version 2): round trips, exact
// consumption of the input, and rejection of corrupt or hostile framing.
package storage

import (
	"bufio"
	"bytes"
	"compress/flate"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc64"
	"io"
	"math/rand/v2"
	"reflect"
	"runtime"
	"testing"
)

// snapshotEntries encodes ents in database 0 with enc and returns the file.
func snapshotEntries(t testing.TB, compress bool, ents map[string]*Entry) []byte {
	t.Helper()
	var buf bytes.Buffer
	enc := NewEncoder(&buf)
	if compress {
		enc = NewCompressedEncoder(&buf)
	}
	enc.WriteAux("lib", []byte("code"))
	for k, e := range ents {
		enc.WriteEntry(0, k, e)
	}
	if err := enc.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// decodeNormalized decodes data into comparable values by key.
func decodeNormalized(data []byte) (map[string]any, error) {
	got := map[string]any{}
	err := Decode(bufio.NewReader(bytes.NewReader(data)), func(db int, key string, v any, exp int64) error {
		got[fmt.Sprintf("%d/%s/%d", db, key, exp)] = normalize(v)
		return nil
	})
	return got, err
}

// multiBlockEntries returns entries whose record stream spans several blocks:
// many small compressible values, one compressible value and one random
// (incompressible) value that are each larger than a block.
func multiBlockEntries() map[string]*Entry {
	rng := rand.NewChaCha8([32]byte{1})
	random := make([]byte, 3*compressBlockSize+17)
	_, _ = rng.Read(random) // never fails
	ents := map[string]*Entry{
		"random": {Value: random},
		"big":    {Value: bytes.Repeat([]byte("abcdefgh"), compressBlockSize/2)},
		"empty":  {Value: []byte{}},
	}
	for i := range 4000 {
		ents[fmt.Sprintf("user:%d", i)] = &Entry{Value: fmt.Appendf(nil, `{"id":%d,"name":"user %d","active":true,"tags":["a","b"]}`, i, i)}
	}
	return ents
}

// TestSnapshot_UncompressedBytesUnchanged pins the version 1 format, which is
// what is written with compression off.
func TestSnapshot_UncompressedBytesUnchanged(t *testing.T) {
	var buf bytes.Buffer
	enc := NewEncoder(&buf)
	enc.WriteEntry(0, "k", &Entry{Value: []byte("v")})
	if err := enc.Close(); err != nil {
		t.Fatal(err)
	}
	want := []byte("DCSNAP\x01\xfe\x00\x00\x01k\x01v\xff")
	want = binary.LittleEndian.AppendUint64(want, crc64.Checksum(want, crc64.MakeTable(crc64.ECMA)))
	if !bytes.Equal(buf.Bytes(), want) {
		t.Fatalf("got %x, want %x", buf.Bytes(), want)
	}
}

func TestCompressed_RoundTrip(t *testing.T) {
	for name, ents := range map[string]map[string]*Entry{
		"all types":  buildAllTypes(),
		"many block": multiBlockEntries(),
		"no keys":    {},
	} {
		t.Run(name, func(t *testing.T) {
			plain := snapshotEntries(t, false, ents)
			packed := snapshotEntries(t, true, ents)
			if packed[len(snapMagic)] != snapVersionCompressed {
				t.Fatalf("version byte: got %d, want %d", packed[len(snapMagic)], snapVersionCompressed)
			}
			want, err := decodeNormalized(plain)
			if err != nil {
				t.Fatal(err)
			}
			got, err := decodeNormalized(packed)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("decoded %d keys, want %d, or values differ", len(got), len(want))
			}
		})
	}
}

func TestCompressed_Shrinks(t *testing.T) {
	ents := map[string]*Entry{}
	for i := range 2000 {
		ents[fmt.Sprintf("user:%d", i)] = &Entry{Value: fmt.Appendf(nil, `{"id":%d,"name":"user %d","active":true}`, i, i)}
	}
	plain, packed := snapshotEntries(t, false, ents), snapshotEntries(t, true, ents)
	if len(packed) >= len(plain)/2 {
		t.Fatalf("compressed %d bytes, uncompressed %d: want less than half", len(packed), len(plain))
	}
}

// TestCompressed_ConsumesExactly decodes a compressed snapshot followed by
// other data, as the AOF preamble is followed by commands.
func TestCompressed_ConsumesExactly(t *testing.T) {
	const tail = "*1\r\n$4\r\nPING\r\n"
	for name, ents := range map[string]map[string]*Entry{"small": buildAllTypes(), "large": multiBlockEntries()} {
		t.Run(name, func(t *testing.T) {
			data := append(snapshotEntries(t, true, ents), tail...)
			for _, size := range []int{16, 4096, 1 << 16} {
				br := bufio.NewReaderSize(bytes.NewReader(data), size)
				if err := Decode(br, func(int, string, any, int64) error { return nil }); err != nil {
					t.Fatalf("buffer %d: %v", size, err)
				}
				rest, err := io.ReadAll(br)
				if err != nil || string(rest) != tail {
					t.Fatalf("buffer %d: left %q (%v), want %q", size, rest, err, tail)
				}
			}
		})
	}
}

func TestCompressed_ScanAux(t *testing.T) {
	data := snapshotEntries(t, true, buildAllTypes())
	var got []string
	err := ScanAux(bufio.NewReader(bytes.NewReader(data)), func(name string, d []byte) error {
		got = append(got, name+"="+string(d))
		return nil
	})
	if err != nil || len(got) != 1 || got[0] != "lib=code" {
		t.Fatalf("ScanAux = %v, %v", got, err)
	}
}

func TestCompressed_RejectsTruncation(t *testing.T) {
	data := snapshotEntries(t, true, buildAllTypes())
	for n := range len(data) {
		if _, err := decodeNormalized(data[:n]); err == nil {
			t.Fatalf("truncated to %d of %d: got nil error", n, len(data))
		}
	}
	big := snapshotEntries(t, true, multiBlockEntries())
	for n := 0; n < len(big); n += 4999 {
		if _, err := decodeNormalized(big[:n]); err == nil {
			t.Fatalf("truncated to %d of %d: got nil error", n, len(big))
		}
	}
}

// TestCompressed_RejectsCorruption flips every byte: the load must fail, or
// (an unused bit of a deflate stream) give exactly the original data.
func TestCompressed_RejectsCorruption(t *testing.T) {
	data := snapshotEntries(t, true, buildAllTypes())
	want, err := decodeNormalized(data)
	if err != nil {
		t.Fatal(err)
	}
	for i := range data {
		for _, mask := range []byte{0x01, 0x55, 0x80, 0xFF} {
			bad := bytes.Clone(data)
			bad[i] ^= mask
			got, err := decodeNormalized(bad)
			if err == nil && !reflect.DeepEqual(got, want) {
				t.Fatalf("byte %d ^ %#x: loaded different data without an error", i, mask)
			}
		}
	}
}

// deflate compresses p as one flate stream.
func deflate(t testing.TB, p []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w, err := flate.NewWriter(&buf, flate.BestSpeed)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write(p)
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestCompressed_RejectsHostileFraming(t *testing.T) {
	head := []byte{'D', 'C', 'S', 'N', 'A', 'P', snapVersionCompressed}
	zeros := make([]byte, compressBlockSize)
	bomb := deflate(t, make([]byte, 64<<20))
	short := deflate(t, zeros[:100])
	long := deflate(t, zeros[:300])
	block := func(raw uint64, stored []byte) []byte { return cat(uv(raw), uv(uint64(len(stored))), stored) }
	for name, body := range map[string][]byte{
		"no blocks, no trailer":      nil,
		"raw size over the limit":    block(compressBlockSize+1, short),
		"huge raw size":              cat(uv(1<<62), uv(10), []byte("0123456789")),
		"huge stored size":           cat(uv(100), uv(1<<62)),
		"stored larger than raw":     block(2, []byte("abc")),
		"zero stored size":           cat(uv(100), uv(0)),
		"inflates past the raw size": block(200, long),
		"inflates short of raw size": block(200, short),
		"bomb":                       block(compressBlockSize, bomb[:min(len(bomb), compressBlockSize-1)]),
		"bytes after the deflate":    block(100, append(bytes.Clone(short), 'x')),
		"not deflate":                block(100, []byte{0xff, 0xff, 0xff, 0xff}),
		"data after EOF in block":    cat(block(2, []byte{opEOF, 0}), []byte{0}, make([]byte, 8)),
		"block after EOF":            cat(block(1, []byte{opEOF}), block(1, []byte{0}), []byte{0}, make([]byte, 8)),
		"ends before EOF record":     cat([]byte{0}, make([]byte, 8)),
		"overlong varint":            bytes.Repeat([]byte{0x80}, 11),
	} {
		t.Run(name, func(t *testing.T) {
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			_, err := decodeNormalized(cat(head, body))
			runtime.ReadMemStats(&after)
			if err == nil {
				t.Fatal("got nil error")
			}
			if n := after.TotalAlloc - before.TotalAlloc; n > 8<<20 {
				t.Errorf("allocated %d bytes rejecting it", n)
			}
		})
	}
}

func TestCompressed_BadChecksum(t *testing.T) {
	data := snapshotEntries(t, true, buildAllTypes())
	data[len(data)-1] ^= 0xFF
	if _, err := decodeNormalized(data); !errors.Is(err, ErrBadSnapshot) {
		t.Fatalf("got %v, want ErrBadSnapshot", err)
	}
}

// failAfter fails every write once n bytes have been accepted.
type failAfter struct{ n int }

var errDiskFull = errors.New("disk full")

func (f *failAfter) Write(p []byte) (int, error) {
	if f.n -= len(p); f.n < 0 {
		return 0, errDiskFull
	}
	return len(p), nil
}

func TestCompressed_WriteErrors(t *testing.T) {
	ents := multiBlockEntries()
	for _, limit := range []int{0, 7, 100, 200_000, 780_000} {
		enc := NewCompressedEncoder(&failAfter{n: limit})
		for k, e := range ents {
			enc.WriteEntry(0, k, e)
		}
		if err := enc.Close(); !errors.Is(err, errDiskFull) {
			t.Errorf("limit %d: Close = %v, want the write error", limit, err)
		}
	}
}
