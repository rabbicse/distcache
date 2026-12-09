package bloom

import (
	"bytes"
	"io"
	"runtime"
	"slices"
	"testing"
	"time"
)

// appendLink is the previous readLink, kept to compare against: it regrows
// one slice by append as data arrives.
func appendLink(r io.Reader, size uint64) ([]byte, error) {
	buf := make([]byte, 0, min(size, growStep))
	for uint64(len(buf)) < size {
		k := int(min(size-uint64(len(buf)), growStep))
		buf = slices.Grow(buf, k)
		old := len(buf)
		buf = buf[:old+k]
		if _, err := io.ReadFull(r, buf[old:]); err != nil {
			return nil, err
		}
	}
	return buf, nil
}

// TestReadLinkLargeStream reads a 64 MiB honest link from a stream of unknown
// length and logs time and allocation for the chunked read, the old append
// growth and the single allocation of a payload in memory. It fails only if
// the data is wrong or the chunked read allocates more than 2.2x the link.
func TestReadLinkLargeStream(t *testing.T) {
	const size = 64 << 20
	data := bytes.Repeat([]byte{0xA5, 1, 2, 3}, size/4)
	for _, c := range []struct {
		name string
		read func() ([]byte, error)
	}{
		{"chunked", func() ([]byte, error) { return readLink(streamReader{bytes.NewReader(data)}, size) }},
		{"append", func() ([]byte, error) { return appendLink(streamReader{bytes.NewReader(data)}, size) }},
		{"in-memory", func() ([]byte, error) { return readLink(bytes.NewReader(data), size) }},
	} {
		runtime.GC()
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		start := time.Now()
		got, err := c.read()
		el := time.Since(start)
		runtime.ReadMemStats(&after)
		if err != nil || !bytes.Equal(got, data) {
			t.Fatalf("%s: wrong data (%v)", c.name, err)
		}
		alloc := after.TotalAlloc - before.TotalAlloc
		t.Logf("%-9s %6.1f ms, allocated %4d MiB (%.2fx), capacity slack %d KiB", c.name,
			float64(el.Microseconds())/1000, alloc>>20, float64(alloc)/size, uint64(cap(got)-len(got))>>10)
		if c.name == "chunked" && float64(alloc) > 2.2*size {
			t.Errorf("chunked read allocated %.2fx the link", float64(alloc)/size)
		}
	}
}

// BenchmarkReadLinkStream measures reading a 64 MiB link from a stream.
func BenchmarkReadLinkStream(b *testing.B) {
	const size = 64 << 20
	data := make([]byte, size)
	b.SetBytes(size)
	b.ReportAllocs()
	for range b.N {
		if _, err := readLink(streamReader{bytes.NewReader(data)}, size); err != nil {
			b.Fatal(err)
		}
	}
}
