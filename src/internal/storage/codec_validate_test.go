// This file tests that DecodeValue rejects values whose checksum is valid but
// whose content breaks a type's invariants (audit finding M2, spec 6.6).
package storage

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"testing"

	"github.com/rabbicse/distcache/src/internal/ds"
)

// auditStreamBody is the fuzzer reproduction from the security audit: a
// stream body that used to crash the decoder.
const auditStreamBody = "\x05\x0100\x02\x010\x010000000\x01000\xe5\xe5\xe5\xe5\xe50\x00\x00\x010000000000"

// rawStr encodes s as a length-prefixed string.
func rawStr(s string) []byte { return cat(uv(uint64(len(s))), []byte(s)) }

// rawVarint encodes v as a signed varint.
func rawVarint(v int64) []byte { return binary.AppendVarint(nil, v) }

// rawF64 encodes f as eight little-endian bytes.
func rawF64(f float64) []byte { return binary.LittleEndian.AppendUint64(nil, math.Float64bits(f)) }

// rawID encodes a stream ID.
func rawID(ms, seq uint64) []byte { return cat(uv(ms), uv(seq)) }

// rawEntry is one stream entry as written in a DUMP body.
type rawEntry struct {
	id     ds.StreamID
	fields []string
}

// rawConsumer is one consumer of a group as written in a DUMP body.
type rawConsumer struct{ name string }

// rawPending is one PEL entry of a group as written in a DUMP body.
type rawPending struct {
	id       ds.StreamID
	consumer string
}

// rawGroup is one consumer group as written in a DUMP body.
type rawGroup struct {
	name      string
	last      ds.StreamID
	consumers []rawConsumer
	pending   []rawPending
}

// rawStream describes a stream body field by field, so a test can write
// values that the ds API would never produce (duplicates, bad order).
type rawStream struct {
	entries   []rawEntry
	last, del ds.StreamID
	added     uint64
	groups    []rawGroup
}

// body encodes rs in the DUMP stream layout, without the type byte.
func (rs rawStream) body() []byte {
	out := uv(uint64(len(rs.entries)))
	for _, e := range rs.entries {
		out = cat(out, rawID(e.id.Ms, e.id.Seq), uv(uint64(len(e.fields))))
		for _, f := range e.fields {
			out = cat(out, rawStr(f))
		}
	}
	out = cat(out, rawID(rs.last.Ms, rs.last.Seq), rawID(rs.del.Ms, rs.del.Seq), uv(rs.added), uv(uint64(len(rs.groups))))
	for _, g := range rs.groups {
		out = cat(out, rawStr(g.name), rawID(g.last.Ms, g.last.Seq), rawVarint(-1), uv(uint64(len(g.consumers))))
		for _, c := range g.consumers {
			out = cat(out, rawStr(c.name), rawVarint(100), rawVarint(200))
		}
		out = cat(out, uv(uint64(len(g.pending))))
		for _, p := range g.pending {
			out = cat(out, rawID(p.id.Ms, p.id.Seq), rawStr(p.consumer), rawVarint(300), rawVarint(1))
		}
	}
	return out
}

// sid is shorthand for a stream ID.
func sid(ms, seq uint64) ds.StreamID { return ds.StreamID{Ms: ms, Seq: seq} }

// validStream returns a well-formed stream with two entries and one group
// holding one consumer and one pending entry.
func validStream() rawStream {
	return rawStream{
		entries: []rawEntry{{sid(1, 0), []string{"a", "1"}}, {sid(2, 0), []string{"b", "2"}}},
		last:    sid(2, 0),
		added:   2,
		groups: []rawGroup{{
			name:      "g",
			last:      sid(2, 0),
			consumers: []rawConsumer{{"alice"}},
			pending:   []rawPending{{sid(1, 0), "alice"}},
		}},
	}
}

// streamWith returns validStream changed by edit, encoded with its type byte.
func streamWith(edit func(rs *rawStream)) []byte {
	rs := validStream()
	edit(&rs)
	return cat([]byte{tStream}, rs.body())
}

// rejectCases lists one typed DUMP body per rule of spec 6.6.
func rejectCases() []struct {
	name string
	body []byte
} {
	nan := math.Float64frombits(0x7ff8000000000001)
	return []struct {
		name string
		body []byte
	}{
		{"zset NaN score", cat([]byte{tZSet}, uv(1), rawStr("m"), rawF64(nan))},
		{"zset duplicate member", cat([]byte{tZSet}, uv(2), rawStr("m"), rawF64(1), rawStr("m"), rawF64(2))},
		{"set duplicate member", cat([]byte{tSet}, uv(2), rawStr("x"), rawStr("x"))},
		{"hash duplicate field", cat([]byte{tHash}, uv(2), rawStr("f"), rawStr("1"), rawVarint(0), rawStr("f"), rawStr("2"), rawVarint(0))},
		{"hash negative field expiry", cat([]byte{tHash}, uv(1), rawStr("f"), rawStr("1"), rawVarint(-5))},
		{"stream IDs decreasing", streamWith(func(rs *rawStream) {
			rs.entries = []rawEntry{{sid(10, 0), []string{"a", "1"}}, {sid(5, 0), []string{"b", "2"}}}
			rs.last = sid(10, 0)
			rs.groups = nil
		})},
		{"stream duplicate ID", streamWith(func(rs *rawStream) { rs.entries[1].id = rs.entries[0].id })},
		{"stream 0-0 entry", streamWith(func(rs *rawStream) { rs.entries[0].id = sid(0, 0) })},
		{"stream odd field count", streamWith(func(rs *rawStream) { rs.entries[0].fields = []string{"a", "1", "b"} })},
		{"stream zero field count", streamWith(func(rs *rawStream) { rs.entries[0].fields = nil })},
		{"stream LastID below last entry", streamWith(func(rs *rawStream) { rs.last = sid(1, 5) })},
		{"stream MaxDeletedID above LastID", streamWith(func(rs *rawStream) { rs.del = sid(3, 0) })},
		{"stream EntriesAdded below count", streamWith(func(rs *rawStream) { rs.added = 1 })},
		{"stream duplicate group", streamWith(func(rs *rawStream) { rs.groups = append(rs.groups, rs.groups[0]) })},
		{"stream duplicate consumer", streamWith(func(rs *rawStream) {
			rs.groups[0].consumers = append(rs.groups[0].consumers, rawConsumer{"alice"})
		})},
		{"stream PEL undeclared consumer", streamWith(func(rs *rawStream) { rs.groups[0].pending[0].consumer = "bob" })},
		{"stream duplicate PEL ID", streamWith(func(rs *rawStream) {
			rs.groups[0].pending = append(rs.groups[0].pending, rs.groups[0].pending[0])
		})},
		{"stream PEL ID above last-delivered", streamWith(func(rs *rawStream) { rs.groups[0].last = sid(0, 5) })},
		{"unknown type code", cat([]byte{tStream + 1}, rawStr("x"))},
		{"empty list", cat([]byte{tList}, uv(0))},
		{"empty set", cat([]byte{tSet}, uv(0))},
		{"empty zset", cat([]byte{tZSet}, uv(0))},
		{"empty hash", cat([]byte{tHash}, uv(0))},
	}
}

func TestDecodeValueRejects(t *testing.T) {
	for _, tc := range rejectCases() {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := DecodeValue(forgeDump(tc.body)); !errors.Is(err, ErrInvalidValue) {
				t.Fatalf("got %v, want ErrInvalidValue", err)
			}
		})
	}
	t.Run("audit fuzzer body", func(t *testing.T) {
		_, err := DecodeValue(forgeDump([]byte(auditStreamBody)))
		if !errors.Is(err, ErrInvalidValue) && !errors.Is(err, ErrBadSnapshot) {
			t.Fatalf("got %v, want ErrInvalidValue or ErrBadSnapshot", err)
		}
	})
	t.Run("truncated body", func(t *testing.T) {
		full := cat([]byte{tSet}, uv(2), rawStr("x"), rawStr("y"))
		if _, err := DecodeValue(forgeDump(full[:len(full)-1])); !errors.Is(err, ErrInvalidValue) {
			t.Fatalf("got %v, want ErrInvalidValue", err)
		}
	})
}

// TestDecodeValueAcceptsValidStream checks that the base stream of the
// rejection table decodes, so each rejection is caused by its one change.
func TestDecodeValueAcceptsValidStream(t *testing.T) {
	v, err := DecodeValue(forgeDump(cat([]byte{tStream}, validStream().body())))
	if err != nil {
		t.Fatalf("got %v, want nil", err)
	}
	s := v.(*ds.Stream)
	if s.Len() != 2 || len(s.Groups) != 1 || len(s.Groups["g"].PEL) != 1 {
		t.Fatalf("got %d entries, %d groups, want 2 entries and 1 group with 1 pending", s.Len(), len(s.Groups))
	}
}

// TestDecodeValueAcceptsEmptyStream checks that a stream with no entries and
// no groups still decodes: XADD then XDEL leaves such a key in Redis.
func TestDecodeValueAcceptsEmptyStream(t *testing.T) {
	body := streamWith(func(rs *rawStream) {
		rs.entries = nil
		rs.del = sid(2, 0)
		rs.groups = nil
	})
	v, err := DecodeValue(forgeDump(body))
	if err != nil {
		t.Fatalf("got %v, want nil", err)
	}
	if s := v.(*ds.Stream); s.Len() != 0 || s.LastID != sid(2, 0) || s.EntriesAdded != 2 {
		t.Fatalf("got %d entries, last %v, added %d; want 0, 2-0, 2", s.Len(), s.LastID, s.EntriesAdded)
	}
}

// TestDecodeSkipsEmptyCollection checks that a snapshot holding an empty
// collection loads without that key, as Redis skips empty keys in an RDB.
func TestDecodeSkipsEmptyCollection(t *testing.T) {
	snap := snapshotOf(cat([]byte{tSet}, rawStr("empty"), uv(0), []byte{tString}, rawStr("k"), rawStr("v")))
	var keys []string
	err := Decode(bufio.NewReader(bytes.NewReader(snap)), func(_ int, key string, _ any, _ int64) error {
		keys = append(keys, key)
		return nil
	})
	if err != nil || len(keys) != 1 || keys[0] != "k" {
		t.Fatalf("got keys %v, err %v; want [k], nil", keys, err)
	}
}

// TestDecodeValueAcceptsDeletedPEL checks that a PEL entry whose stream entry
// was deleted (its ID is absent but not above last-delivered) still loads.
func TestDecodeValueAcceptsDeletedPEL(t *testing.T) {
	body := streamWith(func(rs *rawStream) {
		rs.entries = []rawEntry{{sid(1, 0), []string{"a", "1"}}, {sid(3, 0), []string{"c", "3"}}}
		rs.last = sid(3, 0)
		rs.del = sid(2, 0)
		rs.added = 3
		rs.groups[0].last = sid(3, 0)
		rs.groups[0].pending = []rawPending{{sid(2, 0), "alice"}}
	})
	v, err := DecodeValue(forgeDump(body))
	if err != nil {
		t.Fatalf("got %v, want nil", err)
	}
	g := v.(*ds.Stream).Groups["g"]
	pe, ok := g.PEL[sid(2, 0)]
	if !ok || pe.Consumer == nil || pe.Consumer.Name != "alice" || pe.Consumer.PEL[sid(2, 0)] != pe {
		t.Fatalf("PEL entry 2-0: got %+v, want one owned by alice", pe)
	}
}
