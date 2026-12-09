package bloom

import (
	"bytes"
	"testing"
	"testing/iotest"
)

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
