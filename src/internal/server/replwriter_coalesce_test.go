// Tests for repl-write-coalesce: the writer's linger after draining the
// stream, and the switch that turns holding and lingering off.

package server

import (
	"bytes"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
)

// TestShouldLinger checks the linger decision around lingerWindow.
func TestShouldLinger(t *testing.T) {
	cases := []struct {
		lingered bool
		since    time.Duration
		want     bool
	}{
		{false, 0, true},
		{false, lingerWindow - 1, true},
		{false, lingerWindow, false},
		{false, time.Hour, false}, // idle: park at once
		{true, 0, false},          // lingered with nothing arriving: park
	}
	for _, c := range cases {
		if got := shouldLinger(c.lingered, c.since); got != c.want {
			t.Errorf("shouldLinger(%v, %v) = %v, want %v", c.lingered, c.since, got, c.want)
		}
	}
}

// coalesceServer returns a server with repl-write-coalesce set to v.
func coalesceServer(t *testing.T, v string) *Server {
	t.Helper()
	cfg := config.Default()
	cfg.Dir = t.TempDir()
	if err := cfg.Set("repl-write-coalesce", v, false); err != nil {
		t.Fatal(err)
	}
	return New(cfg, nil)
}

// pacedAppends appends frames small frames to f's stream spaced by gap and
// returns what the replica must receive.
func pacedAppends(f *writerFixture, frames int, gap time.Duration) []byte {
	var want bytes.Buffer
	frame := []byte("*3\r\n$3\r\nSET\r\n$1\r\nk\r\n$1\r\nv\r\n")
	for i := 0; i < frames; i++ {
		fr := append([]byte(nil), frame...)
		fr[len(fr)-3] = byte('a' + i%26)
		want.Write(fr)
		f.stream.append(fr, 1<<30)
		f.stream.wake()
		spin(gap)
	}
	return want.Bytes()
}

// checkReceived waits for want and fails unless exactly it arrived.
func checkReceived(t *testing.T, f *writerFixture, want []byte) {
	t.Helper()
	if got := f.waitReceived(len(want), 10*time.Second); got != len(want) {
		t.Fatalf("received %d bytes, want %d", got, len(want))
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !bytes.Equal(f.got.Bytes(), want) {
		t.Fatal("received bytes differ from the appended frames")
	}
}

// TestReplicaWriter_LingerAvoidsWakeups checks that under paced appends a
// coalescing writer lingers instead of parking, so the appenders broadcast
// to a parked writer far less often than once per append, and every byte
// still arrives in order.
func TestReplicaWriter_LingerAvoidsWakeups(t *testing.T) {
	f := newWriterFixtureOn(t, coalesceServer(t, "yes"))
	const frames = 10_000
	wakes0 := f.stream.wakes.Load()
	want := pacedAppends(f, frames, 7*time.Microsecond)
	checkReceived(t, f, want)
	wakes := f.stream.wakes.Load() - wakes0
	t.Logf("%d wake-ups and %d writes for %d paced appends", wakes, f.rc.writes.Load(), frames)
	if wakes >= frames/10 {
		t.Fatalf("%d wake-ups for %d paced appends, want < %d", wakes, frames, frames/10)
	}
}

// TestReplicaWriter_CoalesceOff checks that with repl-write-coalesce no the
// writer still delivers everything in order, and that an append after an
// idle period goes out at once.
func TestReplicaWriter_CoalesceOff(t *testing.T) {
	f := newWriterFixtureOn(t, coalesceServer(t, "no"))
	want := pacedAppends(f, 2000, 7*time.Microsecond)
	checkReceived(t, f, want)
	time.Sleep(50 * time.Millisecond)
	start := time.Now()
	more := pacedAppends(f, 1, 0)
	checkReceived(t, f, append(want, more...))
	f.mu.Lock()
	arrived := f.gotAt[len(f.gotAt)-1]
	f.mu.Unlock()
	if d := arrived.Sub(start); d > 50*time.Millisecond {
		t.Fatalf("idle append arrived after %v, want within 50ms", d)
	}
}

// TestReplicaWriter_NoCoalesceDuringWait checks that a pending WAIT turns
// holding and lingering off, so its GETACK is not delayed by a timer.
func TestReplicaWriter_NoCoalesceDuringWait(t *testing.T) {
	s := coalesceServer(t, "yes")
	rc := newReplicaConn(&Client{s: s}, newTestStream(0))
	if !rc.coalesceOn() {
		t.Fatal("coalesceOn = false with repl-write-coalesce yes and no WAIT")
	}
	s.replication.ackWaiters.Add(1)
	if rc.coalesceOn() {
		t.Error("coalesceOn = true while a WAIT is pending")
	}
	s.replication.ackWaiters.Add(-1)
	if err := s.cfg.Set("repl-write-coalesce", "no", false); err != nil {
		t.Fatal(err)
	}
	if rc.coalesceOn() {
		t.Error("coalesceOn = true with repl-write-coalesce no")
	}
}
