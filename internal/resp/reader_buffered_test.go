// Tests for Reader.CommandBuffered, which the server relies on to keep shard
// locks across pipelined commands: a true answer must mean ReadCommand
// returns without reading the connection.

package resp

import (
	"bytes"
	"errors"
	"io"
	"testing"
)

// noMoreReads serves data once and then fails the test on any further read,
// standing in for a connection with nothing more to send.
type noMoreReads struct {
	t    *testing.T
	data []byte
	done bool
}

func (r *noMoreReads) Read(p []byte) (int, error) {
	if r.done {
		r.t.Fatal("ReadCommand read the connection after CommandBuffered reported true")
		return 0, io.EOF
	}
	r.done = true
	return copy(p, r.data), nil
}

func TestReader_CommandBuffered(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want bool
	}{
		{"complete", "*2\r\n$3\r\nGET\r\n$1\r\nk\r\n", true},
		{"complete with more after", "*1\r\n$4\r\nPING\r\n*1\r\n$4\r\nPI", true},
		{"empty bulk", "*2\r\n$3\r\nGET\r\n$0\r\n\r\n", true},
		{"missing final CRLF", "*2\r\n$3\r\nGET\r\n$1\r\nk", false},
		{"payload cut short", "*2\r\n$3\r\nGET\r\n$5\r\nab", false},
		{"bulk header cut short", "*2\r\n$3\r\nGET\r\n$1", false},
		{"count line cut short", "*2", false},
		{"fewer args than declared", "*3\r\n$3\r\nGET\r\n$1\r\nk\r\n", false},
		{"inline", "PING\r\n", false},
		{"empty multibulk", "*0\r\n", false},
		{"negative multibulk", "*-1\r\n", false},
		{"bad marker", "*1\r\n:3\r\nGET\r\n", false},
		{"negative bulk", "*1\r\n$-1\r\n", false},
		{"LF without CR", "*1\n$4\r\nPING\r\n", false},
		{"huge declared length", "*1\r\n$99999999999\r\nx\r\n", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := &noMoreReads{t: t, data: []byte(tc.in)}
			r := NewReader(src, 1024)
			// Fill the buffer the way the server's loop would have.
			if _, err := r.Underlying().Peek(1); err != nil {
				t.Fatal(err)
			}
			if got := r.CommandBuffered(); got != tc.want {
				t.Fatalf("CommandBuffered(%q) = %v, want %v", tc.in, got, tc.want)
			}
			if !tc.want {
				return
			}
			args, err := r.ReadCommand()
			if err != nil || len(args) == 0 {
				t.Fatalf("ReadCommand after true CommandBuffered: args=%q err=%v", args, err)
			}
		})
	}
}

// A command larger than the read buffer can never be fully buffered.
func TestReader_CommandBufferedLargerThanBuffer(t *testing.T) {
	var b bytes.Buffer
	b.WriteString("*2\r\n$3\r\nSET\r\n$40000\r\n")
	b.Write(bytes.Repeat([]byte("x"), 40000))
	b.WriteString("\r\n")
	r := NewReader(&b, 16*1024)
	if _, err := r.Underlying().Peek(1); err != nil {
		t.Fatal(err)
	}
	if r.CommandBuffered() {
		t.Fatal("a 40 KB command reported as buffered in a 16 KB reader")
	}
	if _, err := r.ReadCommand(); err != nil && !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
}

// FuzzReader_CommandBuffered checks the contract on arbitrary input: when
// CommandBuffered says yes, ReadCommand returns a command without reading
// the connection again.
func FuzzReader_CommandBuffered(f *testing.F) {
	f.Add([]byte("*2\r\n$3\r\nGET\r\n$1\r\nk\r\n"))
	f.Add([]byte("*1\r\n$4\r\nPING\r\n*1\r\n$4\r\nPI"))
	f.Add([]byte("*3\r\n$3\r\nSET\r\n$1\r\nk\r\n$0\r\n\r\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) == 0 {
			return
		}
		src := &noMoreReads{t: t, data: data}
		r := NewReader(src, 4096)
		if _, err := r.Underlying().Peek(1); err != nil {
			return
		}
		if !r.CommandBuffered() {
			return
		}
		args, err := r.ReadCommand()
		if err != nil || len(args) == 0 {
			t.Fatalf("ReadCommand after true CommandBuffered on %q: args=%q err=%v", data, args, err)
		}
	})
}
