// Unit tests for the output meter's hard and soft limit state machine, and
// for the byte limit on an in-process session's pushes.

package server

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
)

// TestOutputMeter checks the hard limit, the soft limit's timer and its reset
// once the queued bytes drop to or below the soft limit.
func TestOutputMeter(t *testing.T) {
	lim := config.OutputLimit{Hard: 100, Soft: 50, SoftSeconds: 2}
	t0 := time.Unix(1000, 0)
	var m outputMeter
	if m.add(40, lim, t0) {
		t.Fatal("40 bytes closed the client")
	}
	if m.add(20, lim, t0) { // 60 > soft: timer starts
		t.Fatal("soft limit closed at once")
	}
	if m.add(1, lim, t0.Add(time.Second)) {
		t.Fatal("closed before soft-seconds")
	}
	if !m.add(1, lim, t0.Add(3*time.Second)) {
		t.Fatal("not closed after soft-seconds above soft")
	}
	var r outputMeter
	r.add(60, lim, t0)
	r.done(30) // back to 30, at or below soft
	if r.add(1, lim, t0.Add(10*time.Second)) {
		t.Fatal("timer was not reset after draining below soft")
	}
	var h outputMeter
	if !h.add(101, lim, t0) {
		t.Fatal("hard limit not enforced")
	}
}

// TestOutputMeterCounts checks that add and done keep bytes and messages in
// step, and that a zero limit never closes.
func TestOutputMeterCounts(t *testing.T) {
	var m outputMeter
	t0 := time.Unix(1000, 0)
	for range 3 {
		if m.add(1<<30, config.OutputLimit{}, t0) {
			t.Fatal("a zero limit closed the client")
		}
	}
	m.done(1 << 30)
	if b, n := m.bytes.Load(), m.msgs.Load(); b != 2<<30 || n != 2 {
		t.Fatalf("got bytes %d msgs %d, want %d and 2", b, n, int64(2<<30))
	}
}

// TestSessionByteLimitCountedOnce checks that an in-process session closed by
// the pubsub byte limit counts once, in client_output_buffer_limit_
// disconnections, and not also in evicted_clients, and that its queued bytes
// are released.
func TestSessionByteLimitCountedOnce(t *testing.T) {
	s := newExecServer(t)
	if _, err := s.Exec("CONFIG", "SET", "client-output-buffer-limit", "pubsub 4kb 0 0"); err != nil {
		t.Fatal(err)
	}
	ss := s.NewSession()
	t.Cleanup(ss.Close)
	ss.SetPushLimit(1 << 20)
	mustExec(t, ss, "SUBSCRIBE", "ch")
	payload := strings.Repeat("x", 1024)
	ss.c.writeMu.Lock() // stall the push goroutine, as a full socket would
	for range 50 {
		if _, err := s.Exec("PUBLISH", "ch", payload); err != nil {
			ss.c.writeMu.Unlock()
			t.Fatal(err)
		}
	}
	ss.c.writeMu.Unlock()
	waitOverflow(t, ss)
	if _, err := ss.Exec("PING"); !errors.Is(err, ErrSessionOverflow) {
		t.Fatalf("Exec after the limit: got %v, want ErrSessionOverflow", err)
	}
	if got := s.stats.obufDisconnections.Load(); got != 1 {
		t.Fatalf("got client_output_buffer_limit_disconnections %d, want 1", got)
	}
	if got := s.stats.evictedClients.Load(); got != 0 {
		t.Fatalf("got evicted_clients %d, want 0", got)
	}
	deadline := time.Now().Add(2 * time.Second)
	for s.outputBytes.normal.Load() != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("mem_clients_normal stayed at %d", s.outputBytes.normal.Load())
		}
		time.Sleep(5 * time.Millisecond)
	}
}
