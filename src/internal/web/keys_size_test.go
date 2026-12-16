package web

import (
	"net/http"
	"strings"
	"testing"
)

// protoMsg is a hand-encoded message: 1: 150, 2: "Alice", 3: {1: 7},
// 4: fixed32 1.5, 5: bytes 00 ff.
var protoMsg = "\x08\x96\x01" + "\x12\x05Alice" + "\x1a\x02\x08\x07" + "\x25\x00\x00\xc0\x3f" + "\x2a\x02\x00\xff"

func TestProtoView_Decodes(t *testing.T) {
	n, ok := decodeProtoTree([]byte(protoMsg))
	if !ok || len(n.Children) != 5 {
		t.Fatalf("got %+v %v, want five fields", n, ok)
	}
	want := []struct{ name, kind, text string }{
		{"1", "number", "150"}, {"2", "string", `"Alice"`}, {"3", "object", ""},
		{"4", "number", "1069547520 (float 1.5)"}, {"5", "string", "bytes[2] 00 ff"},
	}
	for i, w := range want {
		c := n.Children[i]
		if c.Name != w.name || c.Kind != w.kind || c.Text != w.text {
			t.Errorf("field %d: got %q %q %q, want %q %q %q", i, c.Name, c.Kind, c.Text, w.name, w.kind, w.text)
		}
	}
	if sub := n.Children[2].Children; len(sub) != 1 || sub[0].Text != "7" {
		t.Fatalf("nested message: got %+v", sub)
	}
}

func TestProtoView_RejectsNonProto(t *testing.T) {
	for _, in := range []string{"", "\x00\xff\x01", "\x08", "\x12\x09ab", "\x0b\x0c", "\x0f"} {
		if _, ok := decodeProtoTree([]byte(in)); ok {
			t.Errorf("%q decoded as protobuf", in)
		}
	}
	if v := varintText(1<<64 - 1); v != "18446744073709551615 (int64 -1)" {
		t.Fatalf("got %q", v)
	}
}

func TestSizeCard(t *testing.T) {
	if buildSize(keyHeader{Type: "string", MemBytes: -1}) != nil {
		t.Fatal("no MEMORY USAGE: want no card")
	}
	z := buildSize(keyHeader{Type: "string", Count: 40000, MemBytes: 10000, Compression: "lz4"})
	if !z.Good || z.Headline != "Stored compressed with lz4: 75% smaller (4.0× ratio)" || z.Rows[0].Pct != 100 || z.Rows[1].Pct != 25 || z.Rows[1].Label != "In memory (lz4)" {
		t.Fatalf("compressed: got %+v", z)
	}
	p := buildSize(keyHeader{Type: "string", Count: 5, MemBytes: 80, Compression: "none"})
	if p.Good || p.Headline != "" || p.Rows[0].Pct != 6.25 || !strings.HasPrefix(p.Note, "Stored as is") || strings.Contains(p.Note, "value-compression") {
		t.Fatalf("small plain: got %+v", p)
	}
	big := buildSize(keyHeader{Type: "string", Count: 8192, MemBytes: 8300, Compression: "none"})
	if !strings.Contains(big.Note, "value-compression") {
		t.Fatalf("large plain value: want the compression hint, got %q", big.Note)
	}
	h := buildSize(keyHeader{Type: "hash", Count: 4, MemBytes: 400})
	if len(h.Rows) != 1 || h.Headline != "About 100 B per element" {
		t.Fatalf("hash: got %+v", h)
	}
}

func TestKeys_ViewAsAndSize(t *testing.T) {
	e := newConsoleEnv(t)
	e.must(t, "SET", "pb", protoMsg)
	e.must(t, "SET", "plain", "hello")
	_, body := e.get("/key?k="+encodeKey("pb"), nil)
	for _, w := range []string{`data-mode="protobuf"`, "Decoded without a schema", "Alice", ">View as<", "In memory"} {
		if !strings.Contains(body, w) {
			t.Fatalf("protobuf key: missing %q", w)
		}
	}
	_, body = e.get("/key?k="+encodeKey("plain")+"&view=json", nil)
	if !strings.Contains(body, `data-mode="text"`) || !strings.Contains(body, "Not a JSON object or array; showing text instead.") {
		t.Fatal("view=json on text: want a note and the text view")
	}
	_, body = e.get("/key?k="+encodeKey("plain")+"&view=protobuf", nil)
	if !strings.Contains(body, "Does not parse as a protobuf message") {
		t.Fatal("view=protobuf on text: want a note")
	}

	e.must(t, "CONFIG", "SET", "value-compression", "yes")
	e.must(t, "CONFIG", "SET", "value-compression-min-size", "0")
	e.must(t, "SET", "big", strings.Repeat("compress me please ", 2000))
	code, body := e.get("/key?k="+encodeKey("big"), nil)
	if code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	for _, w := range []string{"Stored compressed with", "smaller", "decompressed value", "compress me please"} {
		if !strings.Contains(body, w) {
			t.Fatalf("compressed key: missing %q", w)
		}
	}
}
