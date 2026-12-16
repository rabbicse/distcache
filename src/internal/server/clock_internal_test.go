// Tests of commandTime's reuse of the previous command's end (clockEnd).

package server

import (
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/resp"
)

// TestCommandTime_ReusesEndOnlyWithoutWait checks that a command following
// the previous one starts at its end, exactly once, and that a socket read,
// a flush, an end outside the clock base's window or no socket at all make
// it read the clock instead.
func TestCommandTime_ReusesEndOnlyWithoutWait(t *testing.T) {
	c := &Client{in: &countingReader{}, writer: resp.NewWriter(nil, 2)}
	base := c.commandTime()
	if base.IsZero() || !c.clockBase.Equal(base) {
		t.Fatalf("first command: %v, clockBase %v", base, c.clockBase)
	}
	end := base.Add(100 * time.Microsecond)
	c.clockEnd, c.clockEndReads = end, c.in.reads
	if got := c.commandTime(); !got.Equal(end) {
		t.Fatalf("next command started at %v, want the previous end %v", got, end)
	}
	if !c.clockEnd.IsZero() {
		t.Fatal("clockEnd kept after use")
	}
	if got := c.commandTime(); got.Equal(end) {
		t.Fatal("clockEnd used twice")
	}

	voided := map[string]func(){
		"socket read": func() { c.in.reads++ },
		"flush":       func() { _ = c.flushAs(false) },
		"too late":    func() { c.clockEnd = c.clockBase.Add(clockMaxAge) },
		"before base": func() { c.clockEnd = c.clockBase.Add(-time.Microsecond) },
	}
	for name, void := range voided {
		c.clockBase = time.Now()
		c.clockEnd, c.clockEndReads = c.clockBase.Add(10*time.Microsecond), c.in.reads
		stale := c.clockEnd
		void()
		if name == "too late" || name == "before base" {
			stale = c.clockEnd
		}
		if got := c.commandTime(); got.Equal(stale) {
			t.Errorf("%s: the previous end %v was used", name, stale)
		}
	}

	// A wait for input clears clockBase; an end from before it is dropped.
	c.clockBase = time.Time{}
	c.clockEnd = time.Now().Add(-time.Hour)
	if got := c.commandTime(); time.Since(got) > time.Minute {
		t.Fatalf("after a wait for input: %v", got)
	}
	if !c.clockEnd.IsZero() {
		t.Fatal("an end from before the wait was kept")
	}
}
