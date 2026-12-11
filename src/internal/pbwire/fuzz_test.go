package pbwire

import (
	"bufio"
	"bytes"
	"io"
	"testing"
	"testing/iotest"

	"github.com/rabbicse/distcache/src/internal/resp"
)

// FuzzRequestReader feeds arbitrary bytes to the request decoder, whole and a
// byte at a time. It must not panic, must not allocate far beyond what it
// received, must give the same result however the bytes arrive, and whatever
// it emits must be RESP the server's reader accepts. The seeds include typed
// operations.
func FuzzRequestReader(f *testing.F) {
	f.Add(AppendRequestStrings(nil, "PING"), false)
	f.Add(AppendRequestStrings(AppendRequestStrings(nil, "AUTH", "pw"), "SET", "k", "v"), true)
	f.Add([]byte{0, 0, 0}, false)
	f.Add([]byte{0xff, 0xff, 0xff, 0xff, 0x0f, 0x0A}, false)
	f.Add([]byte{3, 0x0A, 5, 'a'}, true)
	f.Add([]byte("GET / HTTP/1.1\r\n\r\n"), false)
	f.Add(AppendOpRequest(nil, OpSet, msg(nil).b(1, "k").b(2, "v").v(3, 100).v(4, 1).v(5, 1).v(6, 1)), false)
	f.Add(AppendOpRequest(AppendRequestStrings(nil, "PING"), OpMSet, msg(nil).sub(1, kv("a", "b"))), true)
	f.Add(append(AppendOpRequest(nil, OpIncrBy, msg(nil).b(1, "n").v(2, zigzag(-1))), 4, 0x12, 0, 0x0A, 0), false)
	f.Fuzz(func(t *testing.T, in []byte, unauth bool) {
		limits := func() Limits {
			l := open()
			l.Unauthenticated = unauth
			return l
		}
		r := NewRequestReader(bytes.NewReader(in), limits)
		out, err := io.ReadAll(r)
		if got, most := cap(r.in), 2*len(in)+2*minBuffer; got > most {
			t.Fatalf("input buffer %d for %d bytes of input", got, len(in))
		}
		out2, err2 := io.ReadAll(NewRequestReader(iotest.OneByteReader(bytes.NewReader(in)), limits))
		if !bytes.Equal(out, out2) || (err == nil) != (err2 == nil) {
			t.Fatalf("result depends on how input arrives: %q %v / %q %v", out, err, out2, err2)
		}
		rd := resp.NewReader(bytes.NewReader(out), 0)
		for {
			if _, err := rd.ReadCommand(); err != nil {
				if err != io.EOF {
					t.Fatalf("emitted bad RESP %q: %v", out, err)
				}
				return
			}
		}
	})
}

// FuzzReadReply feeds arbitrary bytes to the client's reply decoder.
func FuzzReadReply(f *testing.F) {
	for _, r := range respReplies {
		if len(r) < 1000 {
			var b bytes.Buffer
			if _, err := NewReplyWriter(&b, nil).Write([]byte(r)); err != nil {
				f.Fatal(err)
			}
			f.Add(b.Bytes())
		}
	}
	f.Fuzz(func(t *testing.T, in []byte) {
		_, _ = ReadReply(bufio.NewReader(bytes.NewReader(in)))
	})
}
