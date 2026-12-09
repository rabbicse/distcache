package bloom

import (
	"bytes"
	"encoding/binary"
	"io"
	"runtime"
	"testing"
)

// streamReader hides Len, like a snapshot stream whose length is unknown.
type streamReader struct{ r io.Reader }

func (s streamReader) Read(p []byte) (int, error) { return s.r.Read(p) }

// hostileForm returns the snapshot form of a small filter whose only link
// declares link bytes of bit array, and the n a hostile stream would declare,
// followed by only a few real bit array bytes.
func hostileForm(t *testing.T, link uint64) (form []byte, n int64) {
	f := mustNew(t, 100, 0.01, cmdOpts, 2)
	if len(f.links) != 1 {
		t.Fatal("want one link")
	}
	hdr := f.AppendHeader([]byte{1})
	le := binary.LittleEndian
	le.PutUint64(hdr[1+headerSize:], link)
	le.PutUint64(hdr[1+headerSize+8:], link*8)
	return append(hdr, make([]byte, 100)...), int64(len(hdr)) + int64(link)
}

// TestDecodeFromHostileLengthDoesNotAllocateIt checks a stream that declares
// a 4 GiB bit array but delivers 100 bytes fails without allocating anywhere
// near the declared size, for a stream of unknown length and for one whose
// length is known to be short.
func TestDecodeFromHostileLengthDoesNotAllocateIt(t *testing.T) {
	old := MaxBytes
	MaxBytes = 1 << 34
	defer func() { MaxBytes = old }()
	form, n := hostileForm(t, 1<<32)
	for name, r := range map[string]io.Reader{
		"stream":      streamReader{bytes.NewReader(form)},
		"known short": bytes.NewReader(form),
	} {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		_, err := DecodeFrom(r, n)
		runtime.ReadMemStats(&after)
		if err == nil {
			t.Fatalf("%s: truncated stream accepted", name)
		}
		if got := after.TotalAlloc - before.TotalAlloc; got > 64<<20 {
			t.Fatalf("%s: allocated %d MiB for a 100 byte stream", name, got>>20)
		}
	}
}

// TestDecodeFromLargeLinkStreams checks a link bigger than the growth step
// still decodes from a stream of unknown length.
func TestDecodeFromLargeLinkStreams(t *testing.T) {
	f := mustNew(t, 3_000_000, 0.01, cmdOpts, 2) // a few MiB of bits
	addN(t, f, 1000)
	p := f.AppendEncoded(nil)
	g, err := DecodeFrom(streamReader{bytes.NewReader(p)}, int64(len(p)))
	if err != nil || !bytes.Equal(g.AppendEncoded(nil), p) {
		t.Fatalf("stream decode: %v", err)
	}
}
