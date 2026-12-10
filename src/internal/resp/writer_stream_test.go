package resp

import (
	"bytes"
	"errors"
	"io"
	"testing"
)

// chunkRecorder collects what is written and remembers the largest write.
type chunkRecorder struct {
	bytes.Buffer
	largest int
}

func (r *chunkRecorder) Write(p []byte) (int, error) {
	r.largest = max(r.largest, len(p))
	return r.Buffer.Write(p)
}

// pieces writes data in slices of size n.
func pieces(data []byte, n int) func(io.Writer) error {
	return func(w io.Writer) error {
		for p := data; len(p) > 0; {
			k := min(n, len(p))
			if _, err := w.Write(p[:k]); err != nil {
				return err
			}
			p = p[k:]
		}
		return nil
	}
}

// WriteBulkFrom produces the bytes WriteBulk does, in bounded writes even
// when the producer hands over everything at once.
func TestWriteBulkFromMatchesWriteBulk(t *testing.T) {
	for _, size := range []int{0, 10, flushThreshold, 5*flushThreshold + 7} {
		data := bytes.Repeat([]byte{'x'}, size)
		var want bytes.Buffer
		w := NewWriter(&want, 2)
		w.WriteBulk(data)
		if err := w.Flush(); err != nil {
			t.Fatal(err)
		}
		for _, step := range []int{3000, size + 1} {
			var got chunkRecorder
			w := NewWriter(&got, 2)
			if err := w.WriteBulkFrom(int64(size), pieces(data, step)); err != nil {
				t.Fatal(err)
			}
			if err := w.Flush(); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got.Bytes(), want.Bytes()) {
				t.Fatalf("size %d step %d: %d bytes differ from WriteBulk's %d", size, step, got.Len(), want.Len())
			}
			if got.largest > 2*flushThreshold+64 {
				t.Fatalf("size %d step %d: a write of %d bytes", size, step, got.largest)
			}
		}
		// Without Out the reply is captured whole.
		c := NewWriter(nil, 2)
		if err := c.WriteBulkFrom(int64(size), pieces(data, 3000)); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(c.Bytes(), want.Bytes()) {
			t.Fatalf("size %d: captured reply differs", size)
		}
	}
}

// A producer that fails or disagrees with the declared length before
// anything was sent leaves no trace, so an error reply can follow.
func TestWriteBulkFromErrorBeforeFlush(t *testing.T) {
	boom := errors.New("boom")
	for name, body := range map[string]func(io.Writer) error{
		"error": func(w io.Writer) error { _, _ = w.Write([]byte("ab")); return boom },
		"short": pieces([]byte("ab"), 2),
		"long":  pieces([]byte("abcdef"), 6),
	} {
		var out bytes.Buffer
		w := NewWriter(&out, 2)
		w.WriteOK()
		if err := w.WriteBulkFrom(4, body); err == nil {
			t.Fatalf("%s: no error", name)
		}
		if w.Err() != nil || string(w.Bytes()) != "+OK\r\n" || out.Len() != 0 {
			t.Fatalf("%s: writer err %v, buffered %q", name, w.Err(), w.Bytes())
		}
	}
}

// Once part of the reply is on the wire the stream cannot be repaired: the
// writer fails and sends nothing more.
func TestWriteBulkFromErrorAfterFlush(t *testing.T) {
	var out bytes.Buffer
	w := NewWriter(&out, 2)
	boom := errors.New("boom")
	err := w.WriteBulkFrom(10*flushThreshold, func(s io.Writer) error {
		_, _ = s.Write(make([]byte, 3*flushThreshold))
		return boom
	})
	if !errors.Is(err, boom) || !errors.Is(w.Err(), boom) {
		t.Fatalf("err = %v, writer err = %v", err, w.Err())
	}
	sent := out.Len()
	w.WriteError("ERR nope")
	_ = w.Flush()
	if out.Len() != sent {
		t.Fatal("bytes were sent after the failure")
	}
}
