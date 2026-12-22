//go:build linux

// Routing VSIM to the distcache-gpu helper from a client of an event loop
// (net-mode epoll): for VSIM ... TRUTH the loop hands the client to a
// goroutine, whose prepareVSim then sends the search; a search without
// TRUTH stays on the loop and on the CPU, however busy (gpu_route.go).

package server_test

import (
	"math/rand"
	"testing"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// TestRouteEpollTruth checks, in net-mode epoll, that a VSIM without TRUTH
// stays on the loop and on the CPU, and that a VSIM ... TRUTH leaves the
// loop (loopLeaveWait, counted in loop_handoffs_other), reaches the helper
// once and gets the CPU's reply. loop-slow-handoff-us is 0: a CPU search
// under -race can run past the 1 ms default and move the client off its
// loop (loop_handoffs_slow) before it sends the TRUTH search.
func TestRouteEpollTruth(t *testing.T) {
	f, s, c := startRouteServer(t, "net-mode", "epoll", "loop-slow-handoff-us", "0")
	admin := testutil.MustDial(t, s.Addr())
	e := testutil.MustDial(t, s.Addr())
	if got := e.DoS("PING"); got != "+PONG" {
		t.Fatalf("PING: %s", got)
	}
	handoffs := infoInt(t, admin, "stats", "loop_handoffs_other")
	onLoop := infoInt(t, admin, "stats", "loop_clients")
	if onLoop < 2 {
		t.Fatalf("loop_clients %d, want admin and e on loops", onLoop)
	}
	before := routeSearches(f)

	plain := append([]string{"VSIM", routeKey}, mirrorVec(rand.New(rand.NewSource(50)))...)
	routeDo(t, e, append(plain, "COUNT", "10"))
	if n := routeSearches(f) - before; n != 0 {
		t.Fatalf("%d searches without TRUTH reached the helper", n)
	}
	if got := infoInt(t, admin, "stats", "loop_handoffs_other"); got != handoffs {
		t.Fatalf("loop_handoffs_other %d after a VSIM without TRUTH, want %d", got, handoffs)
	}
	if got := infoInt(t, admin, "stats", "loop_clients"); got != onLoop {
		t.Fatalf("loop_clients %d after a VSIM without TRUTH, want %d (e still on its loop)", got, onLoop)
	}

	q := routeQuery(routeKey, 51, "COUNT", "10", "WITHSCORES")
	got := routeDo(t, e, q)
	if n := routeSearches(f) - before; n != 1 {
		t.Fatalf("%d searches reached the helper, want 1", n)
	}
	if h := infoInt(t, admin, "stats", "loop_handoffs_other"); h != handoffs+1 {
		t.Fatalf("loop_handoffs_other %d after VSIM TRUTH, want %d", h, handoffs+1)
	}
	if got := infoInt(t, admin, "stats", "loop_clients"); got != onLoop-1 {
		t.Fatalf("loop_clients %d after VSIM TRUTH, want %d (e left its loop)", got, onLoop-1)
	}
	if st := s.GPU().Stats(); st.RoutedTruth != 1 {
		t.Fatalf("routed truth %d, want 1", st.RoutedTruth)
	}
	for reason, n := range s.GPU().Stats().Fallback {
		if n != 0 {
			t.Fatalf("fallback %s counted %d", reason, n)
		}
	}
	routeCPUOff(t, s, c)
	routeSame(t, "epoll", got, routeDo(t, e, q))
}

// TestBusyEpollStays checks, in net-mode epoll with vset-gpu-busy 1, that
// eight loop clients searching at once without TRUTH never reach the
// helper: a client on an event loop is not routed for a busy CPU, the loop
// must not wait. The clients stay on their loops throughout.
func TestBusyEpollStays(t *testing.T) {
	f, s, _ := startRouteServer(t, "net-mode", "epoll", "loop-slow-handoff-us", "0", "vset-gpu", "auto", "vset-gpu-busy", "1")
	setBusy(t, s, 1000)
	admin := testutil.MustDial(t, s.Addr())
	handoffs := infoInt(t, admin, "stats", "loop_handoffs_other")
	before := routeSearches(f)
	busyRun(t, busySeeds, func() *testutil.Client {
		e := testutil.MustDial(t, s.Addr())
		if got := e.DoS("PING"); got != "+PONG" {
			t.Fatalf("PING: %s", got)
		}
		return e
	})
	if n := routeSearches(f) - before; n != 0 {
		t.Fatalf("%d searches from loop clients reached the helper", n)
	}
	if st := s.GPU().Stats(); st.RoutedBusy != 0 {
		t.Fatalf("routed busy %d from loop clients", st.RoutedBusy)
	}
	if got := infoInt(t, admin, "stats", "loop_handoffs_other"); got != handoffs {
		t.Fatalf("loop_handoffs_other %d after the searches, want %d", got, handoffs)
	}
	busyNoFallback(t, s)
}
