// Tests for the gpuproto wire format: golden frames, malformed input and fuzzing.

package gpuproto

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"flag"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// update makes TestFrameGolden write any golden file that is missing.
var update = flag.Bool("update", false, "write missing golden files under testdata")

// goldenCase is one message with the frame kind and request id it travels under.
type goldenCase struct {
	name  string
	kind  Kind
	reqID uint64
	msg   Message
}

// goldenCases returns one non-empty message of every kind.
func goldenCases() []goldenCase {
	return []goldenCase{
		{"hello", KindHello, 1, &Hello{Proto: ProtoVersion, RunID: [16]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}}},
		{"hello_ack", KindHelloAck, 2, &HelloAck{Proto: ProtoVersion, Device: "NVIDIA Test GPU", CC: 89, MemTotal: 24 << 30, MemLimit: 20 << 30, MemUsed: 1 << 20}},
		{"mirror_create", KindMirrorCreate, 3, &MirrorCreate{Mirror: 7, Quant: QuantQ8, Dim: 1041, Capacity: 100000}},
		{"mirror_ack", KindMirrorAck, 4, &MirrorAck{Mirror: 7, OK: false, Reason: "out of memory"}},
		{"mirror_put", KindMirrorPut, 5, &MirrorPut{Mirror: 7, Slots: []uint32{0, 5, 9}, Live: []bool{true, false, true}, Vecs: []byte{1, 2, 3, 4, 5, 6}, Ranges: []float32{0.5, 0, 2.25}}},
		{"mirror_free", KindMirrorFree, 6, &MirrorFree{Mirror: 7, Slots: []uint32{3, 4}}},
		{"mirror_drop", KindMirrorDrop, 7, &MirrorDrop{Mirror: 7}},
		{"search", KindSearch, 8, &Search{Mirror: 7, K: 10, Query: []byte{9, 8, 7, 6}, QRange: 1.5}},
		{"results", KindResults, 9, &Results{Slots: []uint32{4, 2}, Dists: []float32{0.25, 0.75}}},
		{"error", KindError, 10, &Error{Code: ErrBusy, Text: "queue full"}},
		{"stats", KindStats, 11, &Stats{}},
		{"stats_reply", KindStatsReply, 12, &StatsReply{Mirrors: 2, MemUsed: 4096, Batches: 11, Queries: 99, GPUNanos: 123456789}},
	}
}

// TestFrameGolden checks every kind against its golden file, byte for byte,
// and decodes each golden back into the original value.
func TestFrameGolden(t *testing.T) {
	for _, c := range goldenCases() {
		t.Run(c.name, func(t *testing.T) {
			got := AppendFrame(nil, c.kind, c.reqID, c.msg)
			path := filepath.Join("testdata", c.name+".bin")
			want, err := os.ReadFile(path)
			if err != nil {
				if !*update {
					t.Fatalf("golden %s missing (run with -update): %v", path, err)
				}
				if err := os.WriteFile(path, got, 0o644); err != nil {
					t.Fatal(err)
				}
				want = got
			}
			if !bytes.Equal(got, want) {
				t.Fatalf("frame mismatch\n got %x\nwant %x", got, want)
			}
			kind, reqID, body, err := ReadFrame(bufio.NewReader(bytes.NewReader(want)), nil)
			if err != nil {
				t.Fatal(err)
			}
			if kind != c.kind || reqID != c.reqID {
				t.Fatalf("header = %d/%d, want %d/%d", kind, reqID, c.kind, c.reqID)
			}
			msg, err := NewMessage(kind)
			if err != nil {
				t.Fatal(err)
			}
			if err := msg.Decode(body); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(msg, c.msg) {
				t.Fatalf("decoded %+v, want %+v", msg, c.msg)
			}
		})
	}
}

// TestFrameRejects checks that malformed frames return an error.
func TestFrameRejects(t *testing.T) {
	hdr := func(n uint32, kind Kind) []byte {
		b := binary.LittleEndian.AppendUint32(nil, n)
		b = append(b, byte(kind))
		return binary.LittleEndian.AppendUint64(b, 1)
	}
	read := func(b []byte) error {
		_, _, _, err := ReadFrame(bufio.NewReader(bytes.NewReader(b)), nil)
		return err
	}
	if err := read(hdr(MaxFrame+1, KindSearch)); err == nil {
		t.Error("oversized body accepted")
	}
	if err := read(append(hdr(10, KindSearch), 1, 2, 3)); err == nil {
		t.Error("truncated body accepted")
	}
	if err := read(hdr(0, KindSearch)[:5]); err == nil {
		t.Error("truncated header accepted")
	}
	if err := read(hdr(0, Kind(200))); err == nil {
		t.Error("unknown kind accepted")
	}
	if err := read(hdr(0, Kind(0))); err == nil {
		t.Error("kind 0 accepted")
	}
	// A body whose counts exceed what it holds must fail, not panic or allocate.
	huge := binary.LittleEndian.AppendUint64(nil, 1)
	huge = binary.LittleEndian.AppendUint32(huge, math.MaxUint32)
	for _, c := range goldenCases() {
		msg, _ := NewMessage(c.kind)
		_ = msg.Decode(huge)
		_ = msg.Decode(nil)
	}
	var p MirrorPut
	if err := p.Decode(huge); err == nil {
		t.Error("MirrorPut with a huge count accepted")
	}
}

// TestFrameReusesBuffer checks that ReadFrame reuses a large enough buffer.
func TestFrameReusesBuffer(t *testing.T) {
	f := AppendFrame(nil, KindMirrorDrop, 3, &MirrorDrop{Mirror: 1})
	buf := make([]byte, 0, 64)
	_, _, body, err := ReadFrame(bufio.NewReader(bytes.NewReader(f)), buf)
	if err != nil {
		t.Fatal(err)
	}
	if &body[0] != &buf[:1][0] {
		t.Error("buffer not reused")
	}
}

// FuzzDecode feeds arbitrary bodies to every kind's Decode; none may panic and
// anything that decodes must re-encode and decode again.
func FuzzDecode(f *testing.F) {
	for _, c := range goldenCases() {
		f.Add(uint8(c.kind), c.msg.AppendTo(nil))
	}
	f.Fuzz(func(t *testing.T, kind uint8, body []byte) {
		msg, err := NewMessage(Kind(kind))
		if err != nil {
			return
		}
		if msg.Decode(body) != nil {
			return
		}
		again, _ := NewMessage(Kind(kind))
		if err := again.Decode(msg.AppendTo(nil)); err != nil {
			t.Fatalf("re-decode: %v", err)
		}
	})
}
