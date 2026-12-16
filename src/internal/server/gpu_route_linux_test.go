//go:build linux

// Routing VSIM ... TRUTH to the distcache-gpu helper from a client of an
// event loop (net-mode epoll): the loop hands the client to a goroutine,
// whose prepareVSim then sends the search (gpu_route.go).

package server_test

import (
	"math/rand"
	"testing"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// TestRouteEpollTruth checks, in net-mode epoll, that a VSIM without TRUTH
// stays on the loop and on the CPU, and that a VSIM ... TRUTH leaves the
// loop, reaches the helper once and gets the CPU's reply.
func TestRouteEpollTruth(t *testing.T) {
	f, s, c := startRouteServer(t, "net-mode", "epoll")
	admin := testutil.MustDial(t, s.Addr())
	e := testutil.MustDial(t, s.Addr())
	if got := e.DoS("PING"); got != "+PONG" {
		t.Fatalf("PING: %s", got)
	}
	handoffs := infoInt(t, admin, "stats", "loop_handoffs_other")
	before := routeSearches(f)

	plain := append([]string{"VSIM", routeKey}, mirrorVec(rand.New(rand.NewSource(50)))...)
	routeDo(t, e, append(plain, "COUNT", "10"))
	if n := routeSearches(f) - before; n != 0 {
		t.Fatalf("%d searches without TRUTH reached the helper", n)
	}
	if got := infoInt(t, admin, "stats", "loop_handoffs_other"); got != handoffs {
		t.Fatalf("loop_handoffs_other %d after a VSIM without TRUTH, want %d", got, handoffs)
	}

	q := routeQuery(routeKey, 51, "COUNT", "10", "WITHSCORES")
	got := routeDo(t, e, q)
	if n := routeSearches(f) - before; n != 1 {
		t.Fatalf("%d searches reached the helper, want 1", n)
	}
	if h := infoInt(t, admin, "stats", "loop_handoffs_other"); h != handoffs+1 {
		t.Fatalf("loop_handoffs_other %d after VSIM TRUTH, want %d", h, handoffs+1)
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
