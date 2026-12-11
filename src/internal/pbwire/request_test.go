package pbwire

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/rabbicse/distcache/src/internal/resp"
)

// open are the limits of an authenticated client with the server defaults.
func open() Limits {
	return Limits{MaxFrame: 1 << 30, MaxArg: resp.DefaultMaxBulkLen, MaxArgs: resp.DefaultMaxMultiBulk}
}

// anon are the same limits before authentication.
func anon() Limits {
	l := open()
	l.Unauthenticated = true
	return l
}

func TestAppendRequest_WireBytes(t *testing.T) {
	got := AppendRequestStrings(nil, "GET", "k")
	want := []byte{8, 0x0A, 3, 'G', 'E', 'T', 0x0A, 1, 'k'}
	if !bytes.Equal(got, want) {
		t.Fatalf("got % x, want % x", got, want)
	}
}

func TestRequestReader_TranslatesPipelineToRESP(t *testing.T) {
	big := strings.Repeat("v", 100_000)
	cmds := [][]string{{"PING"}, {"SET", "k", big}, {"GET", "k"}, {"SET", "e", ""}}
	var in, want []byte
	for _, c := range cmds {
		in = AppendRequestStrings(in, c...)
		want = resp.AppendCommandStrings(want, c...)
	}
	for name, src := range map[string]io.Reader{
		"whole":     bytes.NewReader(in),
		"byte-wise": iotest.OneByteReader(bytes.NewReader(in)),
		"halves":    iotest.HalfReader(bytes.NewReader(in)),
	} {
		got, err := io.ReadAll(NewRequestReader(src, open))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("%s: got %d bytes, want %d", name, len(got), len(want))
		}
	}
}

// Everything already received must come out of one Read, so the server sees a
// pipeline as a pipeline and answers it with one write.
func TestRequestReader_ReturnsWholePipelineAtOnce(t *testing.T) {
	var in, want []byte
	for range 16 {
		in = AppendRequestStrings(in, "GET", "k")
		want = resp.AppendCommandStrings(want, "GET", "k")
	}
	p := make([]byte, 16*1024)
	n, err := NewRequestReader(bytes.NewReader(in), open).Read(p)
	if err != nil || !bytes.Equal(p[:n], want) {
		t.Fatalf("got %d bytes, err %v; want %d", n, err, len(want))
	}
}

// Before authentication the limits can change with every command, so each Read
// carries at most one.
func TestRequestReader_UnauthenticatedOneCommandPerRead(t *testing.T) {
	in := AppendRequestStrings(AppendRequestStrings(nil, "AUTH", "pw"), "SET", "k", strings.Repeat("v", 20_000))
	authed := false
	r := NewRequestReader(bytes.NewReader(in), func() Limits {
		if authed {
			return open()
		}
		return anon()
	})
	p := make([]byte, 64*1024)
	n, err := r.Read(p)
	if want := resp.AppendCommandStrings(nil, "AUTH", "pw"); err != nil || !bytes.Equal(p[:n], want) {
		t.Fatalf("got %q, %v; want only the AUTH command", p[:n], err)
	}
	authed = true
	rest, err := io.ReadAll(r)
	if err != nil || len(rest) < 20_000 {
		t.Fatalf("got %d bytes, %v; want the large SET", len(rest), err)
	}
}

func TestRequestReader_Malformed(t *testing.T) {
	cases := map[string]struct {
		in     []byte
		limits func() Limits
	}{
		"length varint overflows":    {bytes.Repeat([]byte{0xff}, 11), open},
		"unknown field":              {[]byte{2, 0x10, 1}, open},
		"wrong wire type":            {[]byte{2, 0x08, 1}, open},
		"argument runs past message": {[]byte{3, 0x0A, 5, 'a'}, open},
		"argument length missing":    {[]byte{1, 0x0A}, open},
		"frame over the query limit": {[]byte{0xff, 0xff, 0x7f}, func() Limits { l := open(); l.MaxFrame = 1000; return l }},
		"argument over the bulk limit": {AppendRequestStrings(nil, "SET", "k", strings.Repeat("v", 100)),
			func() Limits { l := open(); l.MaxArg = 99; return l }},
		"too many arguments": {AppendRequestStrings(nil, "a", "b", "c"),
			func() Limits { l := open(); l.MaxArgs = 2; return l }},
		"unauthenticated argument count": {AppendRequestStrings(nil, strings.Fields("a b c d e f g h i j k")...), anon},
		"unauthenticated argument size":  {AppendRequestStrings(nil, "AUTH", strings.Repeat("p", 16*1024+1)), anon},
		"unauthenticated frame size":     {[]byte{0xff, 0xff, 0x7f}, anon},
		"RESP sent by mistake":           {[]byte("*1\r\n$4\r\nPING\r\n" + strings.Repeat(" ", 64)), open},
		"HTTP sent by mistake":           {[]byte("GET / HTTP/1.1\r\nHost: x\r\n" + strings.Repeat(" ", 64)), open},
	}
	for name, tc := range cases {
		_, err := io.ReadAll(NewRequestReader(bytes.NewReader(tc.in), tc.limits))
		var pe *resp.ProtocolError
		if !errors.As(err, &pe) {
			t.Errorf("%s: got %v, want a ProtocolError", name, err)
		}
	}
}

// Commands that precede a bad one are delivered before the error.
func TestRequestReader_GoodCommandsBeforeBadOne(t *testing.T) {
	in := append(AppendRequestStrings(nil, "PING"), 2, 0x10, 1)
	got, err := io.ReadAll(NewRequestReader(bytes.NewReader(in), open))
	var pe *resp.ProtocolError
	if !errors.As(err, &pe) || !bytes.Equal(got, resp.AppendCommandStrings(nil, "PING")) {
		t.Fatalf("got %q, %v", got, err)
	}
}

// A declared length must not make the reader allocate before the bytes arrive.
func TestRequestReader_AllocationFollowsInput(t *testing.T) {
	in := append(appendUvarint(nil, 500<<20), make([]byte, 100)...)
	r := NewRequestReader(bytes.NewReader(in), open)
	_, err := io.ReadAll(r)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("got %v", err)
	}
	if got := cap(r.in); got > 64*1024 {
		t.Fatalf("buffer grew to %d for 100 bytes received", got)
	}
}

// A read error such as a deadline must not lose the part already received.
func TestRequestReader_ResumesAfterError(t *testing.T) {
	in := AppendRequestStrings(nil, "SET", "key", "value")
	r := NewRequestReader(iotest.TimeoutReader(iotest.HalfReader(bytes.NewReader(in))), open)
	var got []byte
	p := make([]byte, 4096)
	for range 20 {
		n, err := r.Read(p)
		got = append(got, p[:n]...)
		if err == io.EOF {
			break
		}
	}
	if want := resp.AppendCommandStrings(nil, "SET", "key", "value"); !bytes.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}
