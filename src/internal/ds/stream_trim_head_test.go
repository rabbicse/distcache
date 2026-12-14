// Tests for removing stream entries at the head by slicing (dropHead): the
// entries left, the memory estimate, the bound on dead slots and the cost.
package ds

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"
)

// rebuilt returns a fresh stream holding copies of s's entries, as a snapshot
// load or RESTORE would build it. It shares s's consumer groups, which Bytes
// also counts, so that only the entries' share can differ.
func rebuilt(s *Stream) *Stream {
	n := NewStream()
	for _, e := range s.Entries {
		n.Append(e.ID, slices.Clone(e.Fields))
	}
	n.Groups = s.Groups
	return n
}

// checkStream fails unless s holds exactly the entries with IDs want, each
// with the fields streamWith gives it ("f", its ms), and its memory estimate
// is that of a rebuilt stream.
func checkStream(t *testing.T, s *Stream, want []StreamID) {
	t.Helper()
	if got := streamIDs(s); !slices.Equal(got, want) {
		t.Fatalf("IDs = %v, want %v", got, want)
	}
	for _, e := range s.Entries {
		if string(e.Fields[1]) != fmt.Sprint(e.ID.Ms) {
			t.Fatalf("entry %v has fields %q", e.ID, e.Fields)
		}
	}
	if got, want := s.Bytes(), rebuilt(s).Bytes(); got != want {
		t.Fatalf("Bytes() = %d, a rebuilt stream %d", got, want)
	}
	if s.dead > cap(s.Entries) {
		t.Fatalf("dead = %d past the array's capacity %d", s.dead, cap(s.Entries))
	}
}

// TestStream_TrimHeadClearsAndSlices checks that a small trim slices the
// entries off in place and clears their slots, so they keep no field data
// alive.
func TestStream_TrimHeadClearsAndSlices(t *testing.T) {
	s := streamWith(100)
	full := s.Entries[:cap(s.Entries)]
	s.TrimHead(10)
	checkStream(t, s, streamIDs(streamWith(100))[10:])
	if &s.Entries[0] != &full[10] {
		t.Fatal("a small trim moved the entries kept")
	}
	for i := range 10 {
		if full[i].Fields != nil {
			t.Fatalf("trimmed slot %d still holds %q", i, full[i].Fields)
		}
	}
}

// TestStream_TrimHeadCompacts checks that once the dead slots outnumber the
// live entries the live ones move to an array of their own, and that a stream
// trimmed to nothing lets its array go.
func TestStream_TrimHeadCompacts(t *testing.T) {
	s := streamWith(10000)
	s.TrimHead(9990)
	checkStream(t, s, streamIDs(streamWith(10000))[9990:])
	if cap(s.Entries) > 20 || s.dead != 0 {
		t.Fatalf("after trimming to 10 entries: cap %d, dead %d", cap(s.Entries), s.dead)
	}
	s.TrimHead(100)
	if s.Entries != nil || s.Len() != 0 || s.Bytes() != 0 {
		t.Fatalf("trimmed to nothing: %d entries, cap %d, %d bytes", s.Len(), cap(s.Entries), s.Bytes())
	}
	s.Append(StreamID{20000, 0}, fields("f", "20000"))
	checkStream(t, s, []StreamID{{20000, 0}})
}

// TestStream_CappedStreamIsAmortized adds to a stream kept at a fixed length
// by an exact trim after every add, as XADD ... MAXLEN n does: the array must
// stay within a small multiple of the length, and the entries must be moved
// O(1) times each, not once per add.
func TestStream_CappedStreamIsAmortized(t *testing.T) {
	const length, adds = 1000, 100_000
	s := NewStream()
	f := fields("f", "0")
	var arrays int // distinct backing arrays, so the moves of entries
	var first *StreamEntry
	for i := 1; i <= adds; i++ {
		s.Append(StreamID{uint64(i), 0}, f)
		if s.Len() > length {
			s.TrimHead(s.Len() - length)
		}
		if p := &s.Entries[:cap(s.Entries)][cap(s.Entries)-1]; p != first {
			first = p
			arrays++
		}
		if cap(s.Entries)+s.dead > 4*length {
			t.Fatalf("add %d: array of %d slots for %d entries", i, cap(s.Entries)+s.dead, s.Len())
		}
	}
	if s.Len() != length || s.FirstID() != (StreamID{adds - length + 1, 0}) {
		t.Fatalf("len %d, first %v", s.Len(), s.FirstID())
	}
	// Moving all the live entries every length/4 adds or so is fine; once
	// per add (the old copy) would be 100,000.
	if arrays > adds/(length/8) {
		t.Errorf("%d arrays over %d adds", arrays, adds)
	}
	if n := testing.AllocsPerRun(1000, func() {
		s.Append(StreamID{s.LastID.Ms + 1, 0}, f)
		s.TrimHead(1)
	}); n > 0.05 {
		t.Errorf("%v allocations per capped add", n)
	}
}

// TestStream_DeleteShiftsShorterSide deletes from the front half, the back
// half and both ends: the entries and the estimate must be those of the
// stream without them, and MaxDeletedID the largest deleted.
func TestStream_DeleteShiftsShorterSide(t *testing.T) {
	s := streamWith(20)
	want := streamIDs(s)
	for _, ms := range []uint64{1, 3, 18, 20, 10, 2, 4} {
		if !s.Delete(StreamID{ms, 0}) {
			t.Fatalf("Delete(%d) found nothing", ms)
		}
		want = slices.DeleteFunc(want, func(id StreamID) bool { return id.Ms == ms })
		checkStream(t, s, want)
	}
	if s.MaxDeletedID != (StreamID{20, 0}) {
		t.Errorf("MaxDeletedID = %v", s.MaxDeletedID)
	}
	if s.Delete(StreamID{1, 0}) {
		t.Error("Delete of a deleted entry reported success")
	}
}

// TestStream_HeadRemovalMatchesModel runs random appends, trims, deletes and
// DELREF/ACKED trims against a plain slice model: every step must leave the
// same entries, a correct estimate and a bounded array.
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
			for range 1 + r.IntN(8) {
				id := StreamID{next, 0}
				s.Append(id, fields("f", fmt.Sprint(next)))
				model = append(model, id)
				next++
			}
		case op < 7:
			n := r.IntN(len(model) + 1)
			if r.IntN(4) == 0 {
				n = len(model) / 2
			}
			s.TrimHead(n)
			model = model[n:]
		case op < 8 && len(model) > 0:
			id := model[r.IntN(len(model))]
			s.Delete(id)
			model = slices.DeleteFunc(model, func(m StreamID) bool { return m == id })
		case op < 9 && len(model) > 0:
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
		if s.dead > len(s.Entries) && s.dead > 0 {
			t.Fatalf("step %d: %d dead slots for %d entries", step, s.dead, len(s.Entries))
		}
	}
}
