package storage

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"testing"
)

// liarValue declares a size that WriteEncoded does not write.
type liarValue struct{ *counterValue }

func (l liarValue) EncodedSize() int64 { return l.counterValue.EncodedSize() + 1 }

// failingWriterValue fails in the middle of WriteEncoded.
type failingWriterValue struct{ *counterValue }

func (f failingWriterValue) WriteEncoded(w io.Writer) error {
	if _, err := w.Write([]byte{1}); err != nil {
		return err
	}
	return errors.New("boom")
}

func TestEncodedSizeCountsWhenUnsized(t *testing.T) {
	v := &counterValue{n: []uint64{1, 2, 3}}
	if EncodedSize(v) != int64(len(mustEncodeModule(t, v))) {
		t.Fatal("sized EncodedSize wrong")
	}
	// Hide EncodedSize behind a wrapper type that has only the interface.
	var plain ModuleValue = struct{ ModuleValue }{v}
	if _, ok := plain.(SizedModuleValue); ok {
		t.Fatal("wrapper must not be sized")
	}
	if EncodedSize(plain) != EncodedSize(v) {
		t.Fatalf("counting pass = %d, want %d", EncodedSize(plain), EncodedSize(v))
	}
}

func mustEncodeModule(t *testing.T, v ModuleValue) []byte {
	t.Helper()
	p, err := EncodeModule(v)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// TestStreamedFieldMatchesBytesFraming checks the module field is still the
// plain length-prefixed bytes field of the first module version.
func TestStreamedFieldMatchesBytesFraming(t *testing.T) {
	v := &counterValue{n: []uint64{9, 8}}
	var a, b bytes.Buffer
	ea, eb := NewEncoder(&a), NewEncoder(&b)
	ea.WriteEntry(0, "k", &Entry{Value: v})
	// The old encoder: bytes(AppendEncoded(nil)).
	eb.byte1(opSelectDB)
	eb.uvarint(0)
	eb.byte1(testModuleTag)
	eb.str("k")
	eb.bytes(mustEncodeModule(t, v))
	if err := ea.Close(); err != nil {
		t.Fatal(err)
	}
	if err := eb.Close(); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a.Bytes(), b.Bytes()) {
		t.Fatal("streamed snapshot differs from the length-prefixed bytes framing")
	}
}

func TestModuleEncoderErrors(t *testing.T) {
	for name, v := range map[string]ModuleValue{
		"size mismatch": liarValue{&counterValue{n: []uint64{1}}},
		"write error":   failingWriterValue{&counterValue{n: []uint64{1}}},
	} {
		var buf bytes.Buffer
		e := NewEncoder(&buf)
		e.WriteEntry(0, "k", &Entry{Value: v})
		if e.Close() == nil {
			t.Errorf("%s: snapshot encoder reported success", name)
		}
		if EncodeValueTo(io.Discard, v) == nil {
			t.Errorf("%s: EncodeValueTo reported success", name)
		}
	}
}

// partialDecode reads only half its input.
func partialDecode(r io.Reader, n int64) (ModuleValue, error) {
	_, err := io.ReadFull(r, make([]byte, n/2))
	return &counterValue{}, err
}

func TestModuleDecodeMustConsumeItsField(t *testing.T) {
	typ := *counterType
	typ.Decode = partialDecode
	var buf bytes.Buffer
	e := NewEncoder(&buf)
	e.WriteEntry(0, "k", &Entry{Value: &counterValue{n: []uint64{1, 2}}})
	_ = e.Close()
	// Decode through a registry whose decoder leaves bytes unread.
	old := moduleByTag[testModuleTag]
	moduleByTag[testModuleTag] = &typ
	defer func() { moduleByTag[testModuleTag] = old }()
	if err := Decode(bufio.NewReader(&buf), func(int, string, any, int64) error { return nil }); err == nil {
		t.Fatal("a decoder that leaves its field unread was accepted")
	}
}

func TestEncodeValueToMatchesEncodeValue(t *testing.T) {
	v := &counterValue{n: []uint64{4, 5, 6}}
	var b bytes.Buffer
	if err := EncodeValueTo(&b, v); err != nil {
		t.Fatal(err)
	}
	if n, err := DumpSize(v); err != nil || !bytes.Equal(b.Bytes(), EncodeValue(v)) || n != int64(b.Len()) {
		t.Fatal("EncodeValueTo, EncodeValue and DumpSize disagree")
	}
}
