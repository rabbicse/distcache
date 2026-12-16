// This file checks that streams in packed nodes encode and decode exactly as
// the flat streams before them did (commit 49b6fb4), in DUMP payloads and in
// snapshot files: the stream layout of the format did not change.
package storage

import (
	"bufio"
	"bytes"
	"fmt"
	"slices"
	"strconv"
	"testing"

	"github.com/rabbicse/distcache/src/internal/ds"
)

// compatStream describes, in the pre-node layout (rawStream.body), a stream
// that spans several packed nodes: 260 IDs of which some were deleted, a few
// entries whose field names differ from their node's first entry, a deleted
// newest entry (LastID above the last entry) and a group with a pending
// entry. deleted lists the IDs that were added and then deleted.
func compatStream() (rs rawStream, deleted []ds.StreamID) {
	for i := uint64(1); i <= 260; i++ {
		id := sid(1_700_000_000_000+i/3, i%3)
		fields := []string{"f", strconv.FormatUint(i, 10)}
		switch {
		case i%50 == 7:
			fields = []string{"other", "x", "f", strconv.FormatUint(i, 10)}
		case i%61 == 0:
			fields = []string{"f", ""}
		}
		if i%9 == 4 || i == 260 || (i > 100 && i <= 140) {
			deleted = append(deleted, id)
			continue
		}
		rs.entries = append(rs.entries, rawEntry{id, fields})
	}
	rs.last = deleted[len(deleted)-1]
	rs.del = rs.last
	rs.added = 260
	rs.groups = []rawGroup{{
		name:      "g",
		last:      rs.entries[150].id,
		consumers: []rawConsumer{{"alice"}},
		pending:   []rawPending{{rs.entries[3].id, "alice"}, {rs.entries[90].id, "alice"}},
	}}
	return rs, deleted
}

// buildCompat builds the stream of compatStream through the ds API, as a
// server would have: every ID added, then the deleted ones deleted, and the
// group's state set as the encoder writes it.
func buildCompat(rs rawStream, deleted []ds.StreamID) *ds.Stream {
	s := ds.NewStream()
	byID := map[ds.StreamID][]string{}
	for _, e := range rs.entries {
		byID[e.id] = e.fields
	}
	all := slices.Clone(deleted)
	for _, e := range rs.entries {
		all = append(all, e.id)
	}
	slices.SortFunc(all, ds.StreamID.Cmp)
	for _, id := range all {
		f := byID[id]
		if f == nil {
			f = []string{"f", "gone"}
		}
		var items [][]byte
		for _, x := range f {
			items = append(items, []byte(x))
		}
		s.Append(id, items)
	}
	for _, id := range deleted {
		s.Delete(id)
	}
	g := rs.groups[0]
	cg, _ := s.CreateGroup(g.name, g.last, -1)
	c, _ := cg.Consumer("alice", 100, true)
	c.ActiveTime = 200
	for _, p := range g.pending {
		cg.AddPending(&ds.PendingEntry{ID: p.id, Consumer: c, DeliveryTime: 300, DeliveryCount: 1})
	}
	return s
}

// streamItems lists a stream's entries as "id field value ...".
func streamItems(s *ds.Stream) []string {
	var out []string
	s.Range(ds.StreamID{}, ds.MaxStreamID, false, func(id ds.StreamID, f ds.Fields) bool {
		line := id.String()
		for _, b := range f.Items() {
			line += " " + string(b)
		}
		out = append(out, line)
		return true
	})
	return out
}

// rawItems lists rs's entries as streamItems does.
func rawItems(rs rawStream) []string {
	var out []string
	for _, e := range rs.entries {
		line := e.id.String()
		for _, f := range e.fields {
			line += " " + f
		}
		out = append(out, line)
	}
	return out
}

// TestStreamDumpCompat checks that a DUMP payload in the pre-node layout
// decodes into the same entries and counters, that re-encoding it gives the
// same bytes, and that a stream built with XADD and XDEL in nodes encodes
// to those bytes too.
func TestStreamDumpCompat(t *testing.T) {
	rs, deleted := compatStream()
	old := forgeDump(cat([]byte{tStream}, rs.body()))

	v, err := DecodeValue(old)
	if err != nil {
		t.Fatalf("decoding the old payload: %v", err)
	}
	s := v.(*ds.Stream)
	if got, want := streamItems(s), rawItems(rs); !slices.Equal(got, want) {
		t.Fatalf("entries differ:\n got %q\nwant %q", got, want)
	}
	if s.LastID != rs.last || s.MaxDeletedID != rs.del || s.EntriesAdded != rs.added || s.Len() != len(rs.entries) {
		t.Fatalf("counters: last %v del %v added %d len %d", s.LastID, s.MaxDeletedID, s.EntriesAdded, s.Len())
	}
	if g := s.Groups["g"]; g == nil || len(g.PEL) != 2 || g.Consumers["alice"] == nil {
		t.Fatalf("group: %+v", g)
	}
	if got := EncodeValue(s); !bytes.Equal(got, old) {
		t.Fatalf("re-encoding the decoded stream changed its bytes (%d vs %d)", len(got), len(old))
	}

	built := buildCompat(rs, deleted)
	if got := EncodeValue(built); !bytes.Equal(got, old) {
		t.Fatalf("a stream built in nodes encodes differently (%d vs %d bytes)", len(got), len(old))
	}
	if built.Bytes() != s.Bytes() {
		t.Fatalf("memory estimate: built %d, decoded %d", built.Bytes(), s.Bytes())
	}
}

// TestStreamSnapshotCompat checks the same for a snapshot file: the record
// of a stream built in nodes holds the pre-node bytes, and the file loads
// back into the same stream.
func TestStreamSnapshotCompat(t *testing.T) {
	rs, deleted := compatStream()
	built := buildCompat(rs, deleted)
	var buf bytes.Buffer
	enc := NewEncoder(&buf)
	enc.WriteEntry(0, "s", &Entry{Value: built})
	if err := enc.Close(); err != nil {
		t.Fatal(err)
	}
	record := cat([]byte{tStream}, rawStr("s"), rs.body())
	if !bytes.Contains(buf.Bytes(), record) {
		t.Fatal("the snapshot does not hold the pre-node stream record")
	}
	var loaded *ds.Stream
	err := Decode(bufio.NewReader(bytes.NewReader(buf.Bytes())), func(_ int, key string, v any, _ int64) error {
		if key != "s" {
			return fmt.Errorf("unexpected key %q", key)
		}
		loaded = v.(*ds.Stream)
		return nil
	})
	if err != nil || loaded == nil {
		t.Fatalf("loading: %v", err)
	}
	if got, want := streamItems(loaded), rawItems(rs); !slices.Equal(got, want) {
		t.Fatalf("entries differ after a load")
	}
	if !bytes.Equal(EncodeValue(loaded), EncodeValue(built)) {
		t.Fatal("the loaded stream encodes differently")
	}
}
