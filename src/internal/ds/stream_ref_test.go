// Unit tests for the consumer-group reference helpers behind the Redis 8.2
// KEEPREF / DELREF / ACKED options.

package ds

import (
	"math/rand/v2"
	"slices"
	"testing"
)

// naiveAckedTrim is the reference for an Acked TrimWithStrategy: it walks
// every entry until stop and keeps whatever EntryReferenced reports.
func naiveAckedTrim(s *Stream, stop func(StreamID, int) bool) []StreamID {
	var left []StreamID
	length := s.Len()
	done := false
	for _, e := range entriesOf(s) {
		if !done && stop(e.ID, length) {
			done = true
		}
		if done || s.EntryReferenced(e.ID) {
			left = append(left, e.ID)
			continue
		}
		length--
	}
	return left
}

// TestStream_TrimWithStrategyAckedEarlyExit checks on random streams and
// groups that the early exit past the smallest last-delivered ID gives the
// same result as checking every entry.
func TestStream_TrimWithStrategyAckedEarlyExit(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for round := range 500 {
		n := 1 + r.IntN(40)
		s := streamWith(n)
		for g := range r.IntN(4) {
			last := StreamID{Ms: uint64(r.IntN(n + 2))}
			var pending []StreamID
			for id := uint64(1); id <= last.Ms && id <= uint64(n); id++ {
				if r.IntN(3) == 0 {
					pending = append(pending, StreamID{Ms: id})
				}
			}
			groupWith(s, string(rune('a'+g)), last, pending...)
		}
		var stop func(StreamID, int) bool
		if r.IntN(2) == 0 {
			maxlen := r.IntN(n + 1)
			stop = func(_ StreamID, length int) bool { return length <= maxlen }
		} else {
			minid := StreamID{Ms: uint64(r.IntN(n + 2))}
			stop = func(id StreamID, _ int) bool { return id.Cmp(minid) >= 0 }
		}
		want := naiveAckedTrim(s, stop)
		removed := s.TrimWithStrategy(Acked, stop)
		if got := streamIDs(s); !slices.Equal(got, want) || removed != n-len(want) {
			t.Fatalf("round %d: left %v (removed %d), want %v", round, got, removed, want)
		}
	}
}

// groupWith adds group name to s with the given last-delivered ID and the
// given IDs pending for one consumer.
func groupWith(s *Stream, name string, last StreamID, pending ...StreamID) *ConsumerGroup {
	g, _ := s.CreateGroup(name, last, 0)
	c, _ := g.Consumer("c", 0, true)
	for _, id := range pending {
		g.AddPending(&PendingEntry{ID: id, Consumer: c, DeliveryCount: 1})
	}
	return g
}

// streamIDs returns the IDs of the entries of s in order.
func streamIDs(s *Stream) []StreamID {
	var out []StreamID
	for _, e := range entriesOf(s) {
		out = append(out, e.ID)
	}
	return out
}

func TestStream_EntryReferenced(t *testing.T) {
	s := streamWith(5)
	if s.EntryReferenced(StreamID{1, 0}) {
		t.Error("no groups: nothing is referenced")
	}
	groupWith(s, "a", StreamID{3, 0}, StreamID{2, 0})
	groupWith(s, "b", StreamID{5, 0})
	tests := []struct {
		id   StreamID
		want bool
	}{
		{StreamID{1, 0}, false}, // delivered to both, pending nowhere
		{StreamID{2, 0}, true},  // pending in a
		{StreamID{3, 0}, false}, // a's last-delivered ID itself
		{StreamID{4, 0}, true},  // not yet delivered to a
		{StreamID{9, 0}, true},  // beyond every group, even if absent
	}
	for _, tc := range tests {
		if got := s.EntryReferenced(tc.id); got != tc.want {
			t.Errorf("EntryReferenced(%v) = %v, want %v", tc.id, got, tc.want)
		}
	}
}

func TestStream_DropReferences(t *testing.T) {
	s := streamWith(3)
	a := groupWith(s, "a", StreamID{3, 0}, StreamID{1, 0}, StreamID{2, 0})
	b := groupWith(s, "b", StreamID{3, 0}, StreamID{2, 0})
	s.DropReferences(StreamID{2, 0})
	if !slices.Equal(a.PendingIDs(), []StreamID{{1, 0}}) || len(b.PEL) != 0 {
		t.Errorf("after DropReferences a=%v b=%v", a.PendingIDs(), b.PendingIDs())
	}
	if len(a.Consumers["c"].PEL) != 1 || len(b.Consumers["c"].PEL) != 0 {
		t.Error("consumer PELs not updated")
	}
	if s.Len() != 3 {
		t.Error("DropReferences must not delete entries")
	}
}

func TestStream_TrimWithStrategy(t *testing.T) {
	maxlen := func(n int) func(StreamID, int) bool {
		return func(_ StreamID, length int) bool { return length <= n }
	}
	t.Run("acked keeps referenced entries and leaves holes", func(t *testing.T) {
		s := streamWith(6)
		groupWith(s, "g", StreamID{4, 0}, StreamID{2, 0})
		before := s.Bytes() // after the group, whose PEL and consumer count too
		// 1 deleted, 2 pending, 3 and 4 deleted, 5 and 6 undelivered.
		if n := s.TrimWithStrategy(Acked, maxlen(0)); n != 3 {
			t.Fatalf("removed %d, want 3", n)
		}
		if got := streamIDs(s); !slices.Equal(got, []StreamID{{2, 0}, {5, 0}, {6, 0}}) {
			t.Errorf("left %v", got)
		}
		if !s.MaxDeletedID.IsZero() {
			t.Errorf("MaxDeletedID changed to %v; trimming leaves it alone", s.MaxDeletedID)
		}
		if s.Bytes() >= before {
			t.Error("Bytes not reduced")
		}
	})
	t.Run("acked maxlen stops once short enough", func(t *testing.T) {
		s := streamWith(6)
		groupWith(s, "g", StreamID{6, 0}, StreamID{1, 0})
		if n := s.TrimWithStrategy(Acked, maxlen(4)); n != 2 {
			t.Fatalf("removed %d, want 2", n)
		}
		if got := streamIDs(s); !slices.Equal(got, []StreamID{{1, 0}, {4, 0}, {5, 0}, {6, 0}}) {
			t.Errorf("left %v", got)
		}
	})
	t.Run("delref deletes and drops references", func(t *testing.T) {
		s := streamWith(4)
		g := groupWith(s, "g", StreamID{4, 0}, StreamID{1, 0}, StreamID{3, 0})
		minid := func(id StreamID, _ int) bool { return id.Cmp(StreamID{3, 0}) >= 0 }
		if n := s.TrimWithStrategy(DelRef, minid); n != 2 {
			t.Fatalf("removed %d, want 2", n)
		}
		if got := streamIDs(s); !slices.Equal(got, []StreamID{{3, 0}, {4, 0}}) {
			t.Errorf("left %v", got)
		}
		if !slices.Equal(g.PendingIDs(), []StreamID{{3, 0}}) {
			t.Errorf("PEL %v, want only 3-0", g.PendingIDs())
		}
	})
	t.Run("nothing to remove", func(t *testing.T) {
		s := streamWith(2)
		groupWith(s, "g", StreamID{})
		if n := s.TrimWithStrategy(Acked, maxlen(0)); n != 0 || s.Len() != 2 {
			t.Errorf("removed %d, len %d", n, s.Len())
		}
	})
}

func TestDeleteStrategy_String(t *testing.T) {
	for d, want := range map[DeleteStrategy]string{KeepRef: "KEEPREF", DelRef: "DELREF", Acked: "ACKED"} {
		if got := d.String(); got != want {
			t.Errorf("%d.String() = %q, want %q", d, got, want)
		}
	}
}
