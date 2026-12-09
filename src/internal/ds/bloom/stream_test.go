package bloom

import (
	"bytes"
	"testing"
	"testing/iotest"

	"github.com/rabbicse/distcache/src/internal/storage/moduletest"
)

// TestEncodingIsCanonical runs the shared encode-twice and round-trip checks
// on empty, small, scaled-out, non-scaling and 32-bit-hash filters, and
// checks two filters built the same way encode to the same bytes.
func TestEncodingIsCanonical(t *testing.T) {
	moduletest.CheckEncoding(t, mustNew(t, 10, 0.01, cmdOpts, 2))
	small := mustNew(t, 100, 0.01, cmdOpts, 2)
	addN(t, small, 20)
	moduletest.CheckEncoding(t, small)
	grown := mustNew(t, 4, 0.01, cmdOpts, 3)
	addN(t, grown, 500)
	moduletest.CheckEncoding(t, grown)
	moduletest.CheckEncoding(t, mustNew(t, 50, 0.001, cmdOpts|OptNoScaling, 0))
	moduletest.CheckEncoding(t, mustNew(t, 50, 0.001, OptNoRound, 2)) // 32-bit hashing, as old dumps
	// The same items added in the same order give the same bytes in two
	// separately built filters.
	a, b := mustNew(t, 4, 0.01, cmdOpts, 2), mustNew(t, 4, 0.01, cmdOpts, 2)
	addN(t, a, 100)
	addN(t, b, 100)
	if !bytes.Equal(a.AppendEncoded(nil), b.AppendEncoded(nil)) {
		t.Fatal("two filters built the same way encode differently")
	}
}

// TestStreamingMatchesVersion1Form builds the version 1 form the way the
// pre-streaming encoder did (version byte, SCANDUMP header, bit arrays) and
// checks WriteEncoded produces those bytes and DecodeFrom reads them, so
// existing snapshots, AOF preambles and DUMP payloads still load.
func TestStreamingMatchesVersion1Form(t *testing.T) {
	f := mustNew(t, 20, 0.01, cmdOpts, 3)
	addN(t, f, 200)
	old := f.AppendHeader([]byte{1})
	for iter := int64(1); ; {
		next, chunk := f.Chunk(iter, 7)
		if chunk == nil {
			break
		}
		old = append(old, chunk...)
		iter = next
	}
	var w bytes.Buffer
	if err := f.WriteEncoded(&w); err != nil || !bytes.Equal(w.Bytes(), old) {
		t.Fatalf("WriteEncoded differs from the version 1 form (err %v)", err)
	}
	if int64(len(old)) != f.EncodedSize() {
		t.Fatalf("EncodedSize %d, form is %d bytes", f.EncodedSize(), len(old))
	}
	g, err := DecodeFrom(iotest.OneByteReader(bytes.NewReader(old)), int64(len(old)))
	if err != nil || !bytes.Equal(g.AppendEncoded(nil), old) {
		t.Fatalf("version 1 form not read back: %v", err)
	}
	// A reader that ends early, or a length that disagrees with the header,
	// is rejected rather than half-decoded.
	if _, err := DecodeFrom(bytes.NewReader(old[:len(old)-1]), int64(len(old))); err == nil {
		t.Error("truncated stream accepted")
	}
	if _, err := DecodeFrom(bytes.NewReader(old), int64(len(old))+1); err == nil {
		t.Error("length past the bit arrays accepted")
	}
}
