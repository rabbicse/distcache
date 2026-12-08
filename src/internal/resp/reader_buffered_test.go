// Tests for ReadCommand's buffered fast path: it must parse exactly what the
// byte-by-byte path parses, and the allocations its arguments share must stay
// small so one retained argument cannot keep its siblings alive.
package resp

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"runtime"
	"strings"
	"testing"
	"testing/iotest"
	"weak"
)

// readAll reads commands until an error and renders every result, the error
// and the final Consumed count, so two readers can be compared.
func readAll(r *Reader) string {
	var b strings.Builder
	for range 1000 {
		args, err := r.ReadCommand()
		if err != nil {
			if errors.Is(err, io.ErrUnexpectedEOF) {
				err = io.EOF // a short read surfaces either way depending on chunking
			}
			fmt.Fprintf(&b, "err %v\n", err)
			break
		}
		fmt.Fprintf(&b, "%q\n", args)
	}
	fmt.Fprintf(&b, "consumed %d\n", r.Consumed())
	return b.String()
}

// newLimitedReader returns a reader over in with small limits, so the limit
// checks of both paths are exercised.
func newLimitedReader(in io.Reader, unauth bool) *Reader {
	r := NewReader(in, 0)
	r.MaxBulkLen = 1 << 20
	r.MaxMultiBulk = 100
	r.Unauthenticated = unauth
	return r
}

// FuzzReadCommand_BufferedMatchesStreamed checks that a stream parses the
// same whether it is fully buffered (fast path) or arrives one byte at a
// time (byte-by-byte path): same commands, same error, same Consumed.
func FuzzReadCommand_BufferedMatchesStreamed(f *testing.F) {
	for _, s := range []string{
		"*3\r\n$3\r\nSET\r\n$1\r\nk\r\n$1\r\nv\r\n*1\r\n$4\r\nPING\r\n",
		"*2\r\n$3\r\nGET\r\n$1\r\nk\r\n", "*0\r\n*1\r\n$0\r\n\r\n", "PING\r\n*1\r\n$4\r\nPING\r\n",
		"*1\n$2\nab\n", "*2\r\n$3\r\nGE", "*-1\r\n", "*1\r\n$-1\r\n", "*1\r\n:1\r\n",
		"*1\r\n$3\r\nabcXY*1\r\n$1\r\nx\r\n", "*11\r\n" + strings.Repeat("$1\r\na\r\n", 11),
		"*1\r\n$200\r\n" + strings.Repeat("x", 200) + "\r\n",
	} {
		f.Add([]byte(s), false)
		f.Add([]byte(s), true)
	}
	f.Fuzz(func(t *testing.T, data []byte, unauth bool) {
		buffered := readAll(newLimitedReader(bytes.NewReader(data), unauth))
		streamed := readAll(newLimitedReader(iotest.OneByteReader(bytes.NewReader(data)), unauth))
		if buffered != streamed {
			t.Fatalf("input %q:\nbuffered:\n%s\nstreamed:\n%s", data, buffered, streamed)
		}
	})
}

// TestReadCommand_ArgsOwnTheirBytes checks that arguments read through the
// fast path do not alias the read buffer or each other: each has len == cap,
// and appending to one or reading the next command leaves the others intact.
func TestReadCommand_ArgsOwnTheirBytes(t *testing.T) {
	in := AppendCommandStrings(nil, "SET", "key", "val")
	in = AppendCommandStrings(in, "XXX", "yyy", "zzz")
	r := NewReader(bytes.NewReader(in), 0)
	args, err := r.ReadCommand()
	if err != nil {
		t.Fatal(err)
	}
	for i, a := range args {
		if len(a) != cap(a) {
			t.Errorf("arg %d: len %d, cap %d; want equal", i, len(a), cap(a))
		}
	}
	_ = append(args[0], "!!!!"...)
	if _, err := r.ReadCommand(); err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprintf("%s", args); got != "[SET key val]" {
		t.Errorf("args after append and next read: got %s, want [SET key val]", got)
	}
}

// TestReadCommand_RetainedArgDoesNotPinSiblings reads an MSET of many small
// values, keeps one value and checks with weak pointers that the garbage
// collector frees all but at most 64 bytes (argChunkMax as designed, minus
// the kept value) of the other arguments.
func TestReadCommand_RetainedArgDoesNotPinSiblings(t *testing.T) {
	const pairs = 1000
	parts := []string{"MSET"}
	for i := range pairs {
		// 20 bytes each: chunks hold more than the tiny allocator batches.
		parts = append(parts, fmt.Sprintf("key:%016d", i), fmt.Sprintf("val:%016d", i))
	}
	in := AppendCommandStrings(nil, parts...)
	r := NewReader(bytes.NewReader(in), len(in)+16) // the whole command is buffered
	args, err := r.ReadCommand()
	if err != nil {
		t.Fatal(err)
	}
	const kept = 1001 // a value in the middle
	weaks := make([]weak.Pointer[byte], len(args))
	for i, a := range args {
		weaks[i] = weak.Make(&a[0])
	}
	keep := args[kept]
	args = nil
	runtime.GC()
	runtime.GC()
	alive := 0
	for i, w := range weaks {
		if i != kept && w.Value() != nil {
			alive += len(parts[i])
		}
	}
	if max := 64 - len(keep); alive > max {
		t.Errorf("one retained %d-byte argument keeps %d bytes of other arguments alive, want at most %d", len(keep), alive, max)
	}
	if string(keep) != parts[kept] {
		t.Errorf("kept argument: got %q, want %q", keep, parts[kept])
	}
	runtime.KeepAlive(keep)
}

// TestReadCommand_FastPathAllocations pins the fast path's allocations: one
// for the argument slice and one per chunk of small arguments.
func TestReadCommand_FastPathAllocations(t *testing.T) {
	cmd := AppendCommandStrings(nil, "SET", "key:000000012345", "xxx")
	r := NewReader(&cyclicReader{buf: bytes.Repeat(cmd, 64)}, 16*1024)
	if got := testing.AllocsPerRun(1000, func() {
		if _, err := r.ReadCommand(); err != nil {
			t.Fatal(err)
		}
	}); got > 2 {
		t.Errorf("ReadCommand of a small SET: %v allocations, want at most 2", got)
	}
}
