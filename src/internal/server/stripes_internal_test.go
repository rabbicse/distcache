// Tests of the striped counters (stripes.go).

package server

import (
	"sync"
	"testing"
	"unsafe"
)

// TestStripedStats_SumsExactly updates the counters from many clients at
// once and checks that every total is exact, and that reset zeroes them.
func TestStripedStats_SumsExactly(t *testing.T) {
	var st stripedStats
	const clients, each = 200, 1000
	var wg sync.WaitGroup
	for id := range int64(clients) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s := st.of(&Client{id: id})
			for range each {
				s.commands.Add(1)
				s.hits.Add(2)
				s.misses.Add(3)
				s.netIn.Add(4)
				s.netOut.Add(5)
			}
		}()
	}
	st.of(nil).commands.Add(1) // work without a client
	wg.Wait()
	n := int64(clients * each)
	if got := st.commands(); got != n+1 {
		t.Errorf("commands = %d, want %d", got, n+1)
	}
	if got := st.hits(); got != 2*n {
		t.Errorf("hits = %d, want %d", got, 2*n)
	}
	if got := st.misses(); got != 3*n {
		t.Errorf("misses = %d, want %d", got, 3*n)
	}
	if got := st.netIn(); got != 4*n {
		t.Errorf("netIn = %d, want %d", got, 4*n)
	}
	if got := st.netOut(); got != 5*n {
		t.Errorf("netOut = %d, want %d", got, 5*n)
	}
	st.reset()
	if st.commands()+st.hits()+st.misses()+st.netIn()+st.netOut() != 0 {
		t.Error("reset left counts behind")
	}
}

// TestStripedStats_Layout checks that each stripe fills its own 128 bytes
// and that the first one is kept that far from what precedes the counters.
func TestStripedStats_Layout(t *testing.T) {
	var st stripedStats
	if n := unsafe.Sizeof(st.s[0]); n != execGatePad {
		t.Fatalf("stripe size %d, want %d", n, execGatePad)
	}
	if off := unsafe.Offsetof(st.s); off < execGatePad {
		t.Fatalf("first stripe at offset %d, want at least %d", off, execGatePad)
	}
}
