// Unit tests for the LATENCY event store.

package server

import (
	"testing"
	"time"
)

// TestLatencyEvents checks that samples in one second merge keeping the
// largest, that the history keeps the last latencyHistoryLen seconds and the
// all-time maximum, that LATEST lists events by name, and that RESET forgets
// named events or all of them and counts what it forgot.
func TestLatencyEvents(t *testing.T) {
	var l latencyEvents
	if got := l.latest(); len(got) != 0 {
		t.Fatalf("latest of nothing = %v", got)
	}
	t0 := time.Unix(1_000_000, 0)
	l.add("loop-stall", t0, 3*time.Millisecond)
	l.add("loop-stall", t0.Add(500*time.Millisecond), 9*time.Millisecond)
	l.add("loop-stall", t0.Add(900*time.Millisecond), 2*time.Millisecond)
	h := l.history("loop-stall")
	if len(h) != 1 || h[0] != (latencySample{time: 1_000_000, ms: 9}) {
		t.Fatalf("one second's samples = %v, want one of 9 ms", h)
	}
	for i := 1; i <= latencyHistoryLen+5; i++ {
		l.add("loop-stall", t0.Add(time.Duration(i)*time.Second), time.Duration(i%7)*time.Millisecond)
	}
	h = l.history("loop-stall")
	if len(h) != latencyHistoryLen || h[0].time != 1_000_006 || h[len(h)-1].time != 1_000_000+latencyHistoryLen+5 {
		t.Fatalf("history: %d samples from %d to %d", len(h), h[0].time, h[len(h)-1].time)
	}
	l.add("another", t0, time.Millisecond)
	rows := l.latest()
	if len(rows) != 2 || rows[0].event != "another" || rows[1].event != "loop-stall" || rows[1].max != 9 {
		t.Fatalf("latest = %+v", rows)
	}
	if n := l.reset("nosuch", "another"); n != 1 {
		t.Fatalf("reset of one named event = %d", n)
	}
	if n := l.reset(); n != 1 || len(l.latest()) != 0 || l.history("loop-stall") != nil {
		t.Fatalf("reset of all = %d, then %v", n, l.latest())
	}
}
