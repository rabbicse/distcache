// Tests for the heap floor: the GOGC arithmetic and its effect on the runtime.
package gcfloor

import (
	"runtime"
	"runtime/metrics"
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
	}{
		{"off", 0, 10 * mb, 100},
		{"negative", -1, 10 * mb, 100},
		{"empty heap", 64 * mb, 0, 1500},
		{"below the runtime minimum", 64 * mb, 1 * mb, 1500},
		{"small heap", 64 * mb, 16 * mb, 300},
		{"half the floor", 64 * mb, 32 * mb, 100},
		{"large heap", 64 * mb, 4096 * mb, 100},
		{"floor under the default goal", 4 * mb, 0, 100},
		{"huge floor is capped", 1 << 50, 0, maxPercent},
	}
	for _, tc := range cases {
		if got := Percent(tc.floor, tc.live); got != tc.want {
			t.Errorf("%s: Percent(%d, %d) = %d, want %d", tc.name, tc.floor, tc.live, got, tc.want)
		}
	}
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
