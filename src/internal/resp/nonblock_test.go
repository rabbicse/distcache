// Tests for TryReadCommand and FillOnce, the event loop's parsing.

package resp

import (
	"bufio"
	"errors"
	"strings"
	"testing"
)

// errAgain stands in for a non-blocking socket's would-block error.
var errAgain = errors.New("would block")

// feedSource hands out queued chunks, one per Read, then errAgain.
type feedSource struct{ chunks []string }

// Read implements io.Reader.
func (f *feedSource) Read(p []byte) (int, error) {
	if len(f.chunks) == 0 {
		return 0, errAgain
	}
	n := copy(p, f.chunks[0])
	if n == len(f.chunks[0]) {
		f.chunks = f.chunks[1:]
	} else {
		f.chunks[0] = f.chunks[0][n:]
	}
	return n, nil
}

// TestTryReadCommand_Results checks TryOK, TryMore and TrySlow on complete,
// partial and unsupported input, and that only TryOK consumes.
func TestTryReadCommand_Results(t *testing.T) {
	cases := []struct {
		in   string
		want TryResult
	}{
		{"", TryMore},
		{"*", TryMore},
		{"*2\r", TryMore},
		{"*2\r\n$3\r\nGET\r\n$1\r\n", TryMore},
		{"*2\r\n$3\r\nGET\r\n$1\r\nk", TryMore},
		{"*2\r\n$3\r\nGET\r\n$1\r\nk\r\n", TryOK},
		{"PING\r\n", TrySlow},                    // inline
		{"\r\n", TrySlow},                        // blank line
		{"*0\r\n", TrySlow},                      // empty request
		{"*x\r\n", TrySlow},                      // malformed count
		{"*1\r\n+PING\r\n", TrySlow},             // not a bulk
		{"*1\r\n$-5\r\n", TrySlow},               // negative length
		{"*" + strings.Repeat("9", 40), TrySlow}, // runaway header
	}
	for _, c := range cases {
		r := NewReader(strings.NewReader(c.in), 64)
		if c.in != "" {
			_, _ = r.br.Peek(len(c.in))
		}
		before := r.Buffered()
		args, got := r.TryReadCommand()
		if got != c.want {
			t.Errorf("%q: got %v, want %v", c.in, got, c.want)
			continue
		}
		if got == TryOK {
			if len(args) != 2 || string(args[0]) != "GET" || string(args[1]) != "k" {
				t.Errorf("%q: args %q", c.in, args)
			}
		} else if r.Buffered() != before {
			t.Errorf("%q: consumed input on %v", c.in, got)
		}
	}
}

// TestTryReadCommand_LargerThanBuffer checks that a request that cannot fit
// the buffer is TrySlow once the buffer is full, and that ReadCommand then
// reads it.
func TestTryReadCommand_LargerThanBuffer(t *testing.T) {
	val := strings.Repeat("v", 100)
	in := "*3\r\n$3\r\nSET\r\n$1\r\nk\r\n$100\r\n" + val + "\r\n"
	r := NewReader(&feedSource{chunks: []string{in}}, 32)
	for {
		_, res := r.TryReadCommand()
		if res == TrySlow {
			break
		}
		if res != TryMore {
			t.Fatalf("got %v before the buffer filled", res)
		}
		if err := r.FillOnce(); err != nil {
			t.Fatalf("FillOnce: %v", err)
		}
	}
	args, err := r.ReadCommand()
	if err != nil || len(args) != 3 || string(args[2]) != val {
		t.Fatalf("ReadCommand = %q, %v", args, err)
	}
}

// TestFillOnce_SplitPipeline feeds a pipeline in odd chunks and checks every
// request comes out in order, with the source's would-block error between
// chunks.
func TestFillOnce_SplitPipeline(t *testing.T) {
	var all strings.Builder
	for i := range 20 {
		all.WriteString("*2\r\n$4\r\nECHO\r\n$2\r\n" + string(rune('a'+i)) + "z\r\n")
	}
	s := all.String()
	var chunks []string
	for i := 0; i < len(s); i += 7 {
		chunks = append(chunks, s[i:min(i+7, len(s))])
	}
	src := &feedSource{chunks: chunks}
	r := NewGrowingReader(src, 16, 4096)
	got := 0
	for got < 20 {
		args, res := r.TryReadCommand()
		switch res {
		case TryOK:
			if want := string(rune('a'+got)) + "z"; string(args[1]) != want {
				t.Fatalf("request %d = %q, want %q", got, args[1], want)
			}
			got++
		case TryMore:
			if err := r.FillOnce(); err != nil && !errors.Is(err, errAgain) {
				t.Fatalf("FillOnce: %v", err)
			} else if err != nil && len(src.chunks) == 0 {
				t.Fatalf("source drained after %d requests", got)
			}
		default:
			t.Fatalf("TrySlow after %d requests", got)
		}
	}
	if err := r.FillOnce(); !errors.Is(err, errAgain) {
		t.Fatalf("FillOnce on a drained source = %v, want the would-block error", err)
	}
}

// TestFill_Short checks Fill's short flag: false when a read fills all the
// room in the buffer, true when it returns less or nothing, and false with
// the full-buffer error.
func TestFill_Short(t *testing.T) {
	r := NewReader(&feedSource{chunks: []string{strings.Repeat("x", 20), "yy"}}, 16)
	if short, err := r.Fill(); err != nil || short {
		t.Fatalf("read filling the buffer: short=%v err=%v, want false, nil", short, err)
	}
	if short, err := r.Fill(); !errors.Is(err, bufio.ErrBufferFull) || short {
		t.Fatalf("full buffer: short=%v err=%v, want false, ErrBufferFull", short, err)
	}
	_, _ = r.br.Discard(16)
	// 4 bytes of the first chunk are left: a read of 4 into 16 bytes of room.
	if short, err := r.Fill(); err != nil || !short {
		t.Fatalf("short read: short=%v err=%v, want true, nil", short, err)
	}
	// 12 bytes of room left, 2 bytes come: short again.
	if short, err := r.Fill(); err != nil || !short {
		t.Fatalf("short read: short=%v err=%v, want true, nil", short, err)
	}
	if short, err := r.Fill(); !errors.Is(err, errAgain) || !short {
		t.Fatalf("drained source: short=%v err=%v, want true, the would-block error", short, err)
	}
	if got, _ := r.br.Peek(r.Buffered()); string(got) != "xxxxyy" {
		t.Fatalf("buffered %q, want %q", got, "xxxxyy")
	}
}

// TestFillOnce_BufferFull checks the full-buffer error.
func TestFillOnce_BufferFull(t *testing.T) {
	r := NewReader(&feedSource{chunks: []string{strings.Repeat("x", 64)}}, 16)
	_ = r.FillOnce()
	if err := r.FillOnce(); !errors.Is(err, bufio.ErrBufferFull) {
		t.Fatalf("FillOnce on a full buffer = %v", err)
	}
}
