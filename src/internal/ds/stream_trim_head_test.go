// Tests for removing stream entries from packed nodes: trims and deletes at
// the head and elsewhere, the entries left, the memory estimate, the bound on
// deleted entries and dead node slots, and the cost.
package ds

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"
)

// plainEntry is a stream entry with its items copied out, for tests.
type plainEntry struct {
	ID     StreamID
	Fields [][]byte
}

// entriesOf returns s's entries, oldest first, through Range.
func entriesOf(s *Stream) []plainEntry {
	var out []plainEntry
	s.Range(StreamID{}, MaxStreamID, false, func(id StreamID, f Fields) bool {
		out = append(out, plainEntry{id, f.Items()})
		return true
	})
	return out
}

// rebuilt returns a fresh stream holding copies of s's entries, as a snapshot
// load or RESTORE would build it. It shares s's consumer groups, which Bytes
// also counts, so that only the entries' share can differ.
func rebuilt(s *Stream) *Stream {
	n := NewStream()
	for _, e := range entriesOf(s) {
		n.Append(e.ID, e.Fields)
	}
	n.Groups = s.Groups
	return n
}

// checkNodes fails unless s's nodes are consistent: IDs increasing, every
// node holding a live entry and no node but the head mostly deleted (TrimHead
// leaves the head node's trimmed entries in place), the counts and the
// estimate matching the entries, and the dead slots bounded.
func checkNodes(t *testing.T, s *Stream) {
	t.Helper()
	length, cost := 0, int64(0)
	prev, seen := StreamID{}, false
	for ni, nd := range s.nodes {
		live, ncost := 0, int64(0)
		for i := range nd.offs {
			id, f := nd.entryAt(i)
			if seen && id.Cmp(prev) <= 0 || id.Cmp(nd.first) < 0 {
				t.Fatalf("node %d entry %d: ID %v after %v (first %v)", ni, i, id, prev, nd.first)
			}
			prev, seen = id, true
			if !nd.deleted(i) {
				live++
				ncost += f.cost()
			}
		}
		if live == 0 || live != nd.live || ncost != nd.cost || ni > 0 && nd.sparse() {
			t.Fatalf("node %d: %d live of %d (counted %d), cost %d (counted %d)", ni, live, len(nd.offs), nd.live, ncost, nd.cost)
		}
		length += live
		cost += ncost
	}
	if length != s.length || cost != s.bytes {
		t.Fatalf("length %d bytes %d, entries add up to %d %d", s.length, s.bytes, length, cost)
	}
	if s.deadNodes > len(s.nodes) && s.deadNodes > 0 {
		t.Fatalf("%d dead node slots for %d nodes", s.deadNodes, len(s.nodes))
	}
}

// checkStream fails unless s holds exactly the entries with IDs want, each
// with the fields streamWith gives it ("f", its ms), its nodes are consistent
// and its memory estimate is that of a rebuilt stream.
func checkStream(t *testing.T, s *Stream, want []StreamID) {
	t.Helper()
	if got := streamIDs(s); !slices.Equal(got, want) {
		t.Fatalf("IDs = %v, want %v", got, want)
	}
	for _, e := range entriesOf(s) {
		if len(e.Fields) != 2 || string(e.Fields[1]) != fmt.Sprint(e.ID.Ms) {
			t.Fatalf("entry %v has fields %q", e.ID, e.Fields)
		}
	}
	checkNodes(t, s)
	if got, want := s.Bytes(), rebuilt(s).Bytes(); got != want {
		t.Fatalf("Bytes() = %d, a rebuilt stream %d", got, want)
	}
}

// TestStream_TrimHeadDropsWholeNodes checks that a trim drops the nodes it
// empties by slicing, keeps the next node in place with its trimmed entries
// marked deleted, and clears the slots of the nodes dropped.
func TestStream_TrimHeadDropsWholeNodes(t *testing.T) {
	s := streamWith(1000)
	full := s.nodes[:cap(s.nodes)]
	third := s.nodes[2]
	s.TrimHead(210)
	checkStream(t, s, streamIDs(streamWith(1000))[210:])
	if s.nodes[0] != third || &s.nodes[0] != &full[2] {
		t.Fatal("a small trim moved the nodes kept")
	}
	if full[0] != nil || full[1] != nil {
		t.Fatal("the dropped nodes' slots still hold them")
	}
	if third.live != 90 || len(third.offs) != streamNodeMaxEntries {
		t.Fatalf("head node: %d live of %d", third.live, len(third.offs))
	}
}

// TestStream_TrimHeadCompacts checks that once the dead node slots outnumber
// the live nodes the live ones move to an array of their own, and that a
// stream trimmed to nothing lets its array go.
func TestStream_TrimHeadCompacts(t *testing.T) {
	s := streamWith(10000)
	s.TrimHead(9990)
	checkStream(t, s, streamIDs(streamWith(10000))[9990:])
	if len(s.nodes) != 1 || cap(s.nodes) > 2 || s.deadNodes != 0 {
		t.Fatalf("after trimming to 10 entries: %d nodes, cap %d, dead %d", len(s.nodes), cap(s.nodes), s.deadNodes)
	}
	if e, _ := s.FirstEntry(); e.ID != (StreamID{9991, 0}) {
		t.Fatalf("first entry %v", e.ID)
	}
	s.TrimHead(100)
	if s.nodes != nil || s.Len() != 0 || s.Bytes() != 0 {
		t.Fatalf("trimmed to nothing: %d entries, cap %d, %d bytes", s.Len(), cap(s.nodes), s.Bytes())
	}
	s.Append(StreamID{20000, 0}, fields("f", "20000"))
	checkStream(t, s, []StreamID{{20000, 0}})
}

// TestStream_CappedStreamIsAmortized adds to a stream kept at a fixed length
// by an exact trim after every add, as XADD ... MAXLEN n does: the node array
// must stay within a small multiple of the nodes needed, and a capped add
// must allocate next to nothing on average.
func TestStream_CappedStreamIsAmortized(t *testing.T) {
	const length, adds = 1000, 100_000
	s := NewStream()
	f := fields("f", "0")
	for i := 1; i <= adds; i++ {
		s.Append(StreamID{uint64(i), 0}, f)
		if s.Len() > length {
			s.TrimHead(s.Len() - length)
		}
		if cap(s.nodes)+s.deadNodes > 4*(length/streamNodeMaxEntries+2) {
			t.Fatalf("add %d: array of %d slots for %d nodes", i, cap(s.nodes)+s.deadNodes, len(s.nodes))
		}
	}
	if s.Len() != length || s.FirstID() != (StreamID{adds - length + 1, 0}) {
		t.Fatalf("len %d, first %v", s.Len(), s.FirstID())
	}
	checkNodes(t, s)
	// A new node (four allocations: the node, its names, data and offsets,
	// and at most two more when the full one is sealed) per 100 adds, and
	// now and then a new node array.
	if n := testing.AllocsPerRun(10000, func() {
		s.Append(StreamID{s.LastID.Ms + 1, 0}, f)
		s.TrimHead(1)
	}); n > 0.08 {
		t.Errorf("%v allocations per capped add", n)
	}
}

// TestStream_DeleteMarksAndCompacts deletes from the head, the tail and the
// middle: the entries and the estimate must be those of the stream without
// them, a node must be dropped once empty and compacted once mostly deleted,
// and MaxDeletedID must be the largest deleted.
func TestStream_DeleteMarksAndCompacts(t *testing.T) {
	s := streamWith(300)
	want := streamIDs(s)
	del := func(ms uint64) {
		t.Helper()
		if !s.Delete(StreamID{ms, 0}) {
			t.Fatalf("Delete(%d) found nothing", ms)
		}
		want = slices.DeleteFunc(want, func(id StreamID) bool { return id.Ms == ms })
		checkStream(t, s, want)
	}
	for _, ms := range []uint64{1, 3, 298, 300, 150, 2, 4} {
		del(ms)
	}
	// Empty the middle node: it goes from the array.
	for ms := uint64(101); ms <= 200; ms++ {
		if ms != 150 {
			del(ms)
		}
	}
	if len(s.nodes) != 2 {
		t.Fatalf("%d nodes after emptying the middle one", len(s.nodes))
	}
	if s.MaxDeletedID != (StreamID{300, 0}) {
		t.Errorf("MaxDeletedID = %v", s.MaxDeletedID)
	}
	if s.Delete(StreamID{1, 0}) || s.Delete(StreamID{150, 0}) {
		t.Error("Delete of a deleted entry reported success")
	}
}

// TestStream_RangeAcrossNodes checks Range forward and backward from every
// bound against a plain list, with deleted entries spread over the nodes,
// and that fn returning false stops it.
func TestStream_RangeAcrossNodes(t *testing.T) {
	s := streamWith(450)
	for ms := uint64(5); ms <= 450; ms += 7 {
		s.Delete(StreamID{ms, 0})
	}
	all := streamIDs(s)
	ids := func(start, end StreamID, rev bool, limit int) []StreamID {
		var out []StreamID
		s.Range(start, end, rev, func(id StreamID, _ Fields) bool {
			out = append(out, id)
			return len(out) < limit
		})
		return out
	}
	for lo := uint64(0); lo <= 452; lo += 13 {
		for hi := lo; hi <= 452; hi += 29 {
			start, end := StreamID{lo, 0}, StreamID{hi, 0}
			var want []StreamID
			for _, id := range all {
				if id.Cmp(start) >= 0 && id.Cmp(end) <= 0 {
					want = append(want, id)
				}
			}
			if got := ids(start, end, false, 1<<30); !slices.Equal(got, want) {
				t.Fatalf("[%v, %v]: %v, want %v", start, end, got, want)
			}
			slices.Reverse(want)
			if got := ids(start, end, true, 1<<30); !slices.Equal(got, want) {
				t.Fatalf("rev [%v, %v]: %v, want %v", start, end, got, want)
			}
			if got := ids(start, end, true, 3); !slices.Equal(got, want[:min(3, len(want))]) {
				t.Fatalf("rev [%v, %v] count 3: %v", start, end, got)
			}
		}
	}
	for _, id := range all {
		if e, ok := s.Get(id); !ok || e.ID != id || string(e.Fields.Items()[1]) != fmt.Sprint(id.Ms) {
			t.Fatalf("Get(%v) = %v %v", id, e.ID, ok)
		}
	}
	if s.Has(StreamID{5, 0}) || s.Has(StreamID{451, 0}) || !s.Has(StreamID{6, 0}) {
		t.Fatal("Has wrong")
	}
	if id, ok := s.LastEntryID(); !ok || id != all[len(all)-1] {
		t.Fatalf("LastEntryID = %v", id)
	}
}

// TestStream_HeadRemovalMatchesModel runs random appends, trims, deletes and
// DELREF/ACKED trims against a plain slice model: every step must leave the
// same entries, a correct estimate and consistent nodes.
func TestStream_HeadRemovalMatchesModel(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	s := NewStream()
	g, _ := s.CreateGroup("g", StreamID{}, 0)
	c, _ := g.Consumer("c", 0, true)
	var model []StreamID
	next := uint64(1)
	for step := range 20000 {
		switch op := r.IntN(10); {
		case op < 5:
			for range 1 + r.IntN(40) {
				id := StreamID{next, 0}
				s.Append(id, fields("f", fmt.Sprint(next)))
				model = append(model, id)
				next++
			}
		case op < 6:
			n := r.IntN(len(model) + 1)
			if r.IntN(4) == 0 {
				n = len(model) / 2
			}
			s.TrimHead(n)
			model = model[n:]
		case op < 8 && len(model) > 0:
			for range 1 + r.IntN(10) {
				if len(model) == 0 {
					break
				}
				id := model[r.IntN(len(model))]
				s.Delete(id)
				model = slices.DeleteFunc(model, func(m StreamID) bool { return m == id })
			}
		case op < 9 && len(model) > 0:
			if s.Seek(model[len(model)/2]) != len(model)/2 {
				t.Fatalf("step %d: Seek(%v) = %d, want %d", step, model[len(model)/2], s.Seek(model[len(model)/2]), len(model)/2)
			}
			// Deliver some entries to the group and leave some pending, then
			// trim ACKED or DELREF to a random length.
			for _, id := range model[:r.IntN(len(model))] {
				if r.IntN(3) == 0 {
					g.AddPending(&PendingEntry{ID: id, Consumer: c})
				}
				g.LastID = id
			}
			keep := r.IntN(len(model) + 1)
			strategy := []DeleteStrategy{DelRef, Acked}[r.IntN(2)]
			stopAt := func(_ StreamID, length int) bool { return length <= keep }
			// The model: walk like TrimWithStrategy does.
			var kept []StreamID
			removed, i := 0, 0
			for ; i < len(model); i++ {
				id := model[i]
				if stopAt(id, len(model)-removed) {
					break
				}
				if strategy == Acked && id.Cmp(g.LastID) > 0 {
					break
				}
				if strategy == Acked && s.pendingInAnyGroup(id) {
					kept = append(kept, id)
					continue
				}
				removed++
			}
			model = append(kept, model[i:]...)
			if got := s.TrimWithStrategy(strategy, stopAt); got != removed {
				t.Fatalf("step %d: TrimWithStrategy removed %d, model %d", step, got, removed)
			}
		}
		checkStream(t, s, model)
		if cl := s.Clone(); !slices.Equal(streamIDs(cl), model) || cl.Bytes() != s.Bytes() {
			t.Fatalf("step %d: the clone differs", step)
		}
	}
}
