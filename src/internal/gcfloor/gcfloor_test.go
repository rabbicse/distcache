// Tests for the heap floor: the GOGC arithmetic and its effect on the runtime.
package gcfloor

import (
	"runtime"
	"runtime/metrics"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestPercent(t *testing.T) {
	const mb = 1 << 20
	cases := []struct {
		name        string
		floor, live int64
		want        int
		roots       int64 // stacks and globals
	}{
		{"off", 0, 10 * mb, 100, 0},
		{"negative", -1, 10 * mb, 100, 0},
		{"empty heap", 64 * mb, 0, 1500, 0},
		{"below the runtime minimum", 64 * mb, 1 * mb, 1500, 0},
		{"small heap", 64 * mb, 16 * mb, 300, 0},
		{"half the floor", 64 * mb, 32 * mb, 100, 0},
		{"large heap", 64 * mb, 4096 * mb, 100, 0},
		{"floor under the default goal", 4 * mb, 0, 100, 0},
		{"huge floor is capped", 1 << 50, 0, maxPercent, 0},
		// The runtime multiplies stacks and globals by GOGC too.
		{"some stacks", 64 * mb, 8 * mb, 350, 8 * mb},
		{"thousands of connections", 64 * mb, 5 * mb, 100, 133 * mb},
	}
	for _, tc := range cases {
		if got := Percent(tc.floor, tc.live, tc.roots); got != tc.want {
			t.Errorf("%s: Percent(%d, %d, %d) = %d, want %d", tc.name, tc.floor, tc.live, tc.roots, got, tc.want)
		}
	}
}

func TestRaisedForGoroutines(t *testing.T) {
	const mb = 1 << 20
	cases := []struct {
		name                    string
		floor, live, goroutines int64
		want                    int64
	}{
		{"off stays off", 0, 10 * mb, 10_000, 0},
		{"few connections", 64 * mb, 10 * mb, 500, 64 * mb},
		{"many connections", 64 * mb, 80 * mb, 10_000, 80*mb + 10_000*headroomPerGoroutine},
		{"already above", 1024 * mb, 80 * mb, 10_000, 1024 * mb},
	}
	for _, tc := range cases {
		if got := raisedFor(tc.floor, tc.live, tc.goroutines); got != tc.want {
			t.Errorf("%s: raisedFor(%d, %d, %d) = %d, want %d", tc.name, tc.floor, tc.live, tc.goroutines, got, tc.want)
		}
	}
}

// TestGoalLeavesRoomPerGoroutine checks that with thousands of connections the
// collector gets headroom in proportion to them, although their stacks alone
// would otherwise leave the floor without effect.
func TestGoalLeavesRoomPerGoroutine(t *testing.T) {
	const n = 10_000
	release := make(chan struct{})
	var ready sync.WaitGroup
	for range n {
		ready.Add(1)
		go func() {
			ready.Done()
			<-release
		}()
	}
	ready.Wait()
	defer close(release)

	stop := Start(func() int64 { return 64 << 20 })
	defer stop()
	waitFor(t, "a heap goal with room per goroutine", func() bool {
		s := []metrics.Sample{{Name: "/gc/heap/goal:bytes"}}
		metrics.Read(s)
		// The integer GOGC setting rounds the goal down a little.
		return s[0].Value.Uint64() >= n*headroomPerGoroutine*9/10
	})
}

// gogc returns the runtime's current GOGC setting.
func gogc() uint64 {
	s := []metrics.Sample{{Name: "/gc/gogc:percent"}}
	metrics.Read(s)
	return s[0].Value.Uint64()
}

// waitFor runs collections until ok holds.
func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s (GOGC %d)", what, gogc())
		}
		runtime.GC()
		time.Sleep(5 * time.Millisecond)
	}
}

// TestGoalStaysNearTheFloorWithManyGoroutines checks the memory bound with a
// large amount of stack, which the runtime's heap goal grows with as well.
func TestGoalStaysNearTheFloorWithManyGoroutines(t *testing.T) {
	release := make(chan struct{})
	var ready sync.WaitGroup
	for range 2000 {
		ready.Add(1)
		go func() {
			deepen(40, &ready, release)
		}()
	}
	ready.Wait()
	defer close(release)

	const floor = 64 << 20
	stop := Start(func() int64 { return floor })
	defer stop()
	runtime.GC()
	time.Sleep(20 * time.Millisecond)
	runtime.GC()
	time.Sleep(20 * time.Millisecond)
	s := []metrics.Sample{{Name: "/gc/heap/goal:bytes"}, {Name: "/gc/scan/stack:bytes"}}
	metrics.Read(s)
	goal, stack := s[0].Value.Uint64(), s[1].Value.Uint64()
	if stack < 4<<20 {
		t.Skipf("only %d bytes of stack; not enough to show the effect", stack)
	}
	// At the default GOGC the goal may exceed the floor by the stacks alone.
	if limit := uint64(floor) + stack + 16<<20; goal > limit {
		t.Fatalf("heap goal %d MB with %d MB of stack, want at most %d MB", goal>>20, stack>>20, limit>>20)
	}
}

// deepen grows the goroutine's stack by n frames, then waits for release.
//
//go:noinline
func deepen(n int, ready *sync.WaitGroup, release <-chan struct{}) byte {
	var pad [512]byte
	pad[n%len(pad)] = byte(n)
	if n > 0 {
		return deepen(n-1, ready, release) + pad[0]
	}
	ready.Done()
	<-release
	return pad[0]
}

// TestStartFollowsTheHeap checks that the setting is raised while the heap is
// small, returns to the default once it is large or the floor is turned off,
// and is restored by stop.
func TestStartFollowsTheHeap(t *testing.T) {
	before := gogc()
	var floor atomic.Int64
	floor.Store(256 << 20)
	stop := Start(floor.Load)
	defer stop()
	if gogc() <= 100 {
		t.Fatalf("GOGC = %d after Start on a small heap, want above 100", gogc())
	}

	big := make([]byte, 200<<20)
	waitFor(t, "default GOGC on a large heap", func() bool { return gogc() == 100 })
	runtime.KeepAlive(big)
	big = nil

	waitFor(t, "raised GOGC once the heap shrank", func() bool { return gogc() > 100 })
	floor.Store(0)
	waitFor(t, "default GOGC with the floor off", func() bool { return gogc() == 100 })

	floor.Store(256 << 20)
	waitFor(t, "raised GOGC with the floor back", func() bool { return gogc() > 100 })
	stop()
	if got := gogc(); got != before {
		t.Fatalf("GOGC = %d after stop, want %d", got, before)
	}
}
