package pbwire

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/rabbicse/distcache/src/internal/resp"
)

// respReplies are replies of every type, as the server writes them.
var respReplies = []string{
	"+OK\r\n",
	"+\r\n",
	"-ERR unknown command 'x\xff'\r\n",
	":0\r\n",
	":-9223372036854775807\r\n",
	":9223372036854775807\r\n",
	"$0\r\n\r\n",
	"$7\r\na\r\nb\x00cd\r\n",
	"$-1\r\n",
	"*-1\r\n",
	"_\r\n",
	"*0\r\n",
	"*3\r\n:1\r\n$1\r\na\r\n$-1\r\n",
	"*2\r\n*2\r\n*0\r\n+x\r\n*1\r\n*1\r\n$3\r\nabc\r\n",
	"%2\r\n+a\r\n:1\r\n+b\r\n%0\r\n",
	"~2\r\n$1\r\nx\r\n$1\r\ny\r\n",
	">3\r\n$7\r\nmessage\r\n$2\r\nch\r\n$2\r\nhi\r\n",
	",3.25\r\n",
	",inf\r\n",
	",-inf\r\n",
	"#t\r\n",
	"#f\r\n",
	"=15\r\ntxt:Some string\r\n",
	"(3492890328409238509324850943850943825024385\r\n",
	"$300\r\n" + strings.Repeat("a", 300) + "\r\n",
	"*2\r\n$100000\r\n" + strings.Repeat("b", 100000) + "\r\n:5\r\n",
	"$100000\r\n" + strings.Repeat("c", 100000) + "\r\n",
}

// render formats every part of a value that both formats carry. testutil's
// Render cannot be used: testutil imports the server, which imports this
// package.
func render(v resp.Value) string {
	if v.Null {
		return fmt.Sprintf("%c null", v.Type)
	}
	switch v.Type {
	case ':', '#':
		return fmt.Sprintf("%c%d", v.Type, v.Int)
	case ',':
		return fmt.Sprintf(",%v", v.Float)
	}
	elems := make([]string, len(v.Elems))
	for i, e := range v.Elems {
		elems[i] = render(e)
	}
	return fmt.Sprintf("%c%q%v", v.Type, v.Str, elems)
}

// parseRESP decodes every value in stream with the RESP reader.
func parseRESP(t *testing.T, stream string) []string {
	t.Helper()
	r := resp.NewReader(strings.NewReader(stream), 0)
	var out []string
	for {
		v, err := r.ReadValue()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatalf("RESP: %v", err)
		}
		out = append(out, render(v))
	}
}

// parseProto decodes every protobuf reply frame in stream.
func parseProto(t *testing.T, stream []byte) []string {
	t.Helper()
	br := bufio.NewReader(bytes.NewReader(stream))
	var out []string
	for {
		v, err := ReadReply(br)
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatalf("protobuf: %v", err)
		}
		out = append(out, render(v))
	}
}

func TestReplyWriter_EveryType(t *testing.T) {
	for _, in := range respReplies {
		var dst bytes.Buffer
		if _, err := NewReplyWriter(&dst, nil).Write([]byte(in)); err != nil {
			t.Fatalf("%.40q: %v", in, err)
		}
		want, got := parseRESP(t, in), parseProto(t, dst.Bytes())
		if strings.Join(got, "|") != strings.Join(want, "|") {
			t.Errorf("%.40q: got %.100s, want %.100s", in, got, want)
		}
	}
}

func TestReplyWriter_WireBytes(t *testing.T) {
	cases := map[string][]byte{
		"+OK\r\n":           {4, 0x0A, 2, 'O', 'K'},
		":-1\r\n":           {2, 0x18, 1},
		":0\r\n":            {2, 0x18, 0},
		"$1\r\nv\r\n":       {3, 0x22, 1, 'v'},
		"$-1\r\n":           {2, 0x28, 0},
		"*1\r\n:1\r\n":      {6, 0x32, 4, 0x0A, 2, 0x18, 2},
		"#t\r\n":            {2, 0x50, 1},
		"=7\r\ntxt:abc\r\n": {12, 0x5A, 10, 0x0A, 3, 't', 'x', 't', 0x12, 3, 'a', 'b', 'c'},
		",1\r\n":            {9, 0x49, 0, 0, 0, 0, 0, 0, 0xf0, 0x3f},
		"-ERR x\r\n+a\r\n":  {7, 0x12, 5, 'E', 'R', 'R', ' ', 'x', 3, 0x0A, 1, 'a'},
	}
	for in, want := range cases {
		var dst bytes.Buffer
		if _, err := NewReplyWriter(&dst, nil).Write([]byte(in)); err != nil {
			t.Fatalf("%q: %v", in, err)
		}
		if !bytes.Equal(dst.Bytes(), want) {
			t.Errorf("%q: got % x, want % x", in, dst.Bytes(), want)
		}
	}
}

// The server flushes in the middle of replies, so the writer must accept the
// stream cut anywhere.
func TestReplyWriter_AnySplit(t *testing.T) {
	var all strings.Builder
	for _, r := range respReplies {
		if len(r) < 1000 {
			all.WriteString(r)
		}
	}
	in := all.String()
	var whole bytes.Buffer
	if _, err := NewReplyWriter(&whole, nil).Write([]byte(in)); err != nil {
		t.Fatal(err)
	}
	for _, step := range []int{1, 2, 3, 5, 7, 64, 299} {
		var dst bytes.Buffer
		w := NewReplyWriter(&dst, nil)
		for i := 0; i < len(in); i += step {
			// A copy, overwritten afterwards: the writer must not keep p.
			p := []byte(in[i:min(i+step, len(in))])
			if n, err := w.Write(p); err != nil || n != len(p) {
				t.Fatalf("step %d: %d, %v", step, n, err)
			}
			clear(p)
		}
		if !bytes.Equal(dst.Bytes(), whole.Bytes()) {
			t.Fatalf("step %d: output differs", step)
		}
	}
	for cut := range len(in) {
		var dst bytes.Buffer
		w := NewReplyWriter(&dst, nil)
		_, err1 := w.Write([]byte(in[:cut]))
		_, err2 := w.Write([]byte(in[cut:]))
		if err1 != nil || err2 != nil || !bytes.Equal(dst.Bytes(), whole.Bytes()) {
			t.Fatalf("cut %d: %v %v", cut, err1, err2)
		}
	}
}

func TestReplyWriter_LargeBulkInPieces(t *testing.T) {
	for _, in := range respReplies[len(respReplies)-2:] {
		var dst bytes.Buffer
		w := NewReplyWriter(&dst, nil)
		for i := 0; i < len(in); i += 4096 {
			if _, err := w.Write([]byte(in[i:min(i+4096, len(in))])); err != nil {
				t.Fatal(err)
			}
		}
		if got, want := parseProto(t, dst.Bytes()), parseRESP(t, in); strings.Join(got, "|") != strings.Join(want, "|") {
			t.Fatalf("large reply differs")
		}
	}
}

// A top-level bulk string is passed on as it arrives, not held until complete.
func TestReplyWriter_StreamsTopLevelBulk(t *testing.T) {
	var dst bytes.Buffer
	w := NewReplyWriter(&dst, func(int) bool { return true })
	if _, err := w.Write([]byte("$1000000\r\n" + strings.Repeat("a", 65536))); err != nil {
		t.Fatal(err)
	}
	if dst.Len() < 65536 {
		t.Fatalf("only %d bytes passed on", dst.Len())
	}
}

// An unfinished aggregate has to be held, and counts against the output limit.
func TestReplyWriter_OutputLimitOnHeldReply(t *testing.T) {
	var dst bytes.Buffer
	w := NewReplyWriter(&dst, func(held int) bool { return held > 1000 })
	_, err := w.Write([]byte("+first\r\n*100\r\n"))
	if err != nil {
		t.Fatal(err)
	}
	for range 50 {
		if _, err = w.Write([]byte("$100\r\n" + strings.Repeat("a", 100) + "\r\n")); err != nil {
			break
		}
	}
	if !errors.Is(err, resp.ErrOutputLimit) {
		t.Fatalf("got %v, want ErrOutputLimit", err)
	}
	if got := parseProto(t, dst.Bytes()); len(got) != 1 || got[0] != `+"first"[]` {
		t.Fatalf("got %v, want only the complete reply", got)
	}
}

func TestReplyWriter_RejectsNonRESP(t *testing.T) {
	for _, in := range []string{"\n", "hello\r\n", ":x\r\n", "$x\r\n", "|1\r\n+a\r\n+b\r\n"} {
		if _, err := NewReplyWriter(io.Discard, nil).Write([]byte(in)); err == nil {
			t.Errorf("%q: no error", in)
		}
	}
}

func TestReadReply_Malformed(t *testing.T) {
	cases := map[string][]byte{
		"empty message":     {0},
		"truncated":         {5, 0x0A},
		"unknown field":     {2, 0x78, 0},
		"bulk past end":     {3, 0x22, 9, 'a'},
		"huge length":       {0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x7f},
		"length overflow":   bytes.Repeat([]byte{0xff}, 11),
		"bad array item":    {4, 0x32, 2, 0x10, 0},
		"truncated integer": {1, 0x18},
		"short double":      {3, 0x49, 0, 0},
	}
	for name, in := range cases {
		if _, err := ReadReply(bufio.NewReader(bytes.NewReader(in))); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}
