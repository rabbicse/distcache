package storage

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"testing"
)

// TestTruncatedModuleFieldKeepsStreamError checks a snapshot cut in the
// middle of a module value fails with the stream's own error, as it did
// before module values were streamed, not with ErrInvalidValue.
func TestTruncatedModuleFieldKeepsStreamError(t *testing.T) {
	var buf bytes.Buffer
	e := NewEncoder(&buf)
	e.WriteEntry(0, "k", &Entry{Value: &counterValue{n: []uint64{1, 2, 3, 4}}})
	_ = e.Close()
	cut := buf.Bytes()[:buf.Len()-14] // inside the module field, before the trailer
	err := Decode(bufio.NewReader(bytes.NewReader(cut)), func(int, string, any, int64) error { return nil })
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("err = %v, want io.ErrUnexpectedEOF", err)
	}
}
