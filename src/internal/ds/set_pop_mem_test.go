package ds

import (
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// liveHeap returns the bytes of reachable heap objects.
func liveHeap() int64 {
	runtime.GC()
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return int64(m.HeapAlloc)
}

// bigMember returns a 64 KiB member with memory of its own.
func bigMember(i int) string { return strconv.Itoa(i) + strings.Repeat("x", 64<<10) }

// A set that has been popped from must let go of a member's bytes as soon as
// the member is removed: Bytes no longer counts them, so maxmemory would
// never learn that they are still held.
func TestSet_RemAfterPopReleasesMembers(t *testing.T) {
	const small, big = 1000, 200
	before := liveHeap()
	s := filledSet(small)
	for i := range big {
		s.Add(bigMember(i))
	}
	m, _ := s.Pop()
	s.Add(m)
	for i := range big {
		s.Rem(bigMember(i))
	}
	// 12.8 MB of members are gone; what stays is the small ones.
	if held := liveHeap() - before; held > 2<<20 {
		t.Errorf("the set holds %d bytes of heap after its large members were removed (Bytes says %d)", held, s.Bytes())
	}
	runtime.KeepAlive(s)
}

// Removing a member of a popped set and adding it again must not leave two
// copies of it.
func TestSet_ReAddAfterPopKeepsOneCopy(t *testing.T) {
	const big = 200
	before := liveHeap()
	s := filledSet(1000)
	for i := range big {
		s.Add(bigMember(i))
	}
	m, _ := s.Pop()
	s.Add(m)
	for i := range big {
		if s.Rem(bigMember(i)) {
			s.Add(bigMember(i)) // a new copy, as a new request would bring
		}
	}
	// One copy is 13 MB, two are 26 MB.
	if held := liveHeap() - before; held > 18<<20 {
		t.Errorf("the set holds %d bytes of heap for %d bytes of members", held, s.Bytes())
	}
	runtime.KeepAlive(s)
}

// plainBytes is what Bytes reports for a set with these members that was
// never popped from.
func plainBytes(s *Set) int64 {
	var n int64
	s.ForEach(func(m string) bool { n += int64(len(m)) + SetMemberOverhead; return true })
	return n
}

// What popping makes a set allocate is part of its size, and stays in
// proportion to the members it has left, however they were removed.
func TestSet_BytesCountsPopOverhead(t *testing.T) {
	const n = 100_000
	// The slice has one string header a member, and at most as much again
	// to spare.
	const header, most = 16, 32
	check := func(t *testing.T, s *Set) {
		t.Helper()
		extra, live := s.Bytes()-plainBytes(s), int64(s.Len())
		if extra < header*live || extra > most*live+256 {
			t.Fatalf("with %d members Bytes counts %d extra, want between %d and %d", live, extra, header*live, most*live+256)
		}
	}
	for name, shrink := range map[string]func(*Set, int){
		"pop": func(s *Set, _ int) { s.Pop() },
		"rem": func(s *Set, i int) { s.Rem(strconv.Itoa(i)) },
	} {
		t.Run(name, func(t *testing.T) {
			s := filledSet(n)
			if s.Bytes() != plainBytes(s) {
				t.Fatalf("Bytes before any pop got %d, want %d", s.Bytes(), plainBytes(s))
			}
			m, _ := s.Pop()
			s.Add(m)
			check(t, s)
			for i := range n {
				shrink(s, i)
				if s.Len()%997 == 0 {
					check(t, s)
				}
			}
			if s.Len() != 0 || s.Bytes() != 0 {
				t.Fatalf("emptied set: Len %d, Bytes %d, want 0 and 0", s.Len(), s.Bytes())
			}
		})
	}
}
