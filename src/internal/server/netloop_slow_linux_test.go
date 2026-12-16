//go:build linux

// End-to-end tests that a slow command does not hold up the other clients
// on its event loop (net-mode epoll): a command predicted slow leaves the
// loop before it runs, and a client whose command ran long on the loop
// leaves it afterwards, so it can stall its loop at most once.

package server_test

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/resp"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// startOneLoop starts a server in net-mode epoll with a single event loop,
// so every client shares it and a stuck loop shows.
func startOneLoop(t *testing.T) string {
	t.Helper()
	return startEpoll(t, func(c *config.Config) {
		if err := c.Set("threads", "1", true); err != nil {
			t.Fatal(err)
		}
	})
}

// fillList pushes n numeric elements onto key, pipelined in chunks.
func fillList(t *testing.T, c *testutil.Client, key string, n int) {
	t.Helper()
	const chunk = 1000
	var buf []byte
	cmds := 0
	for i := 0; i < n; i += chunk {
		args := []string{"RPUSH", key}
		for j := i; j < min(i+chunk, n); j++ {
			args = append(args, strconv.Itoa((j*7919)%n))
		}
		buf = resp.AppendCommandStrings(buf, args...)
		cmds++
	}
	if _, err := c.Conn.Write(buf); err != nil {
		t.Fatal(err)
	}
	for range cmds {
		if v, err := c.Read(); err != nil || v.Type == '-' {
			t.Fatalf("RPUSH: %+v, %v", v, err)
		}
	}
}

// stallDuring sends args on a and, until its reply arrives, sends PINGs on
// b one at a time. It returns how long a's command took from send to reply,
// the longest PING round trip and how many PINGs completed meanwhile.
func stallDuring(t *testing.T, a, b *testutil.Client, args ...string) (took, worst time.Duration, pings int) {
	t.Helper()
	done := make(chan time.Duration, 1)
	start := time.Now()
	if err := a.Send(args...); err != nil {
		t.Fatal(err)
	}
	go func() {
		if v, err := a.Read(); err != nil || v.Type == '-' {
			t.Errorf("%v: %+v, %v", args, v, err)
		}
		done <- time.Since(start)
	}()
	for {
		t0 := time.Now()
		if got := b.DoS("PING"); got != "+PONG" {
			t.Fatalf("PING = %s", got)
		}
		worst = max(worst, time.Since(t0))
		pings++
		select {
		case took = <-done:
			return took, worst, pings
		default:
		}
	}
}

// TestEpoll_PredictedSlowCommandLeavesLoop checks that SORT over a large
// list, which leaves the loop before it runs, does not hold up another
// client on the same loop, and that INFO counts the hand-off. The measured
// hand-off is off: under -race a PING on b can pass the 1 ms default while
// SORT allocates, and b leaving the loop too would break the count.
func TestEpoll_PredictedSlowCommandLeavesLoop(t *testing.T) {
	addr := startEpoll(t, func(c *config.Config) {
		for name, v := range map[string]string{"threads": "1", "loop-slow-handoff-us": "0"} {
			if err := c.Set(name, v, true); err != nil {
				t.Fatal(err)
			}
		}
	})
	admin := testutil.MustDial(t, addr)
	fillList(t, admin, "big", 500_000)
	a, b := testutil.MustDial(t, addr), testutil.MustDial(t, addr)
	for _, c := range []*testutil.Client{a, b} {
		if got := c.DoS("PING"); got != "+PONG" { // registered on the loop
			t.Fatalf("PING = %s", got)
		}
	}
	before := infoInt(t, admin, "stats", "loop_handoffs_predicted")
	onLoop := infoInt(t, admin, "stats", "loop_clients")
	took, worst, pings := stallDuring(t, a, b, "SORT", "big")
	if took < 40*time.Millisecond {
		t.Skipf("SORT took %v, too fast to show a stall", took)
	}
	if worst > took/4 {
		t.Fatalf("a PING took %v while SORT ran %v (%d PINGs): the loop was held up", worst, took, pings)
	}
	if got := infoInt(t, admin, "stats", "loop_handoffs_predicted"); got != before+1 {
		t.Fatalf("loop_handoffs_predicted %d, want %d", got, before+1)
	}
	if got := a.DoS("LLEN", "big"); got != ":500000" {
		t.Fatalf("LLEN after the hand-off = %s", got)
	}
	if got := infoInt(t, admin, "stats", "loop_clients"); got != onLoop-1 {
		t.Fatalf("loop_clients %d, want %d (a left the loop)", got, onLoop-1)
	}
}

// TestEpoll_MeasuredSlowCommandLeavesLoop checks loop-slow-handoff-us: LPOS
// scanning a large list runs on the loop, so the first one may hold up
// another client on it, but its client then moves to a goroutine, so a
// second one does not; INFO counts the hand-off once and LATENCY LATEST
// shows a loop-stall. With the setting at 0 a client stays on the loop.
func TestEpoll_MeasuredSlowCommandLeavesLoop(t *testing.T) {
	addr := startOneLoop(t)
	admin := testutil.MustDial(t, addr)
	if got := admin.DoS("CONFIG", "GET", "loop-slow-handoff-us"); !strings.Contains(got, `"1000"`) {
		t.Fatalf("CONFIG GET loop-slow-handoff-us = %s", got)
	}
	if got := admin.DoS("CONFIG", "SET", "loop-slow-handoff-us", "-1"); !strings.HasPrefix(got, "-ERR") {
		t.Fatalf("CONFIG SET loop-slow-handoff-us -1 = %s", got)
	}
	fillList(t, admin, "big", 2_000_000)
	a, b := testutil.MustDial(t, addr), testutil.MustDial(t, addr)
	for _, c := range []*testutil.Client{a, b} {
		if got := c.DoS("PING"); got != "+PONG" { // registered on the loop
			t.Fatalf("PING = %s", got)
		}
	}
	admin.DoS("LATENCY", "RESET")
	before := infoInt(t, admin, "stats", "loop_handoffs_slow")
	first, _, _ := stallDuring(t, a, b, "LPOS", "big", "nomatch")
	if first < 10*time.Millisecond {
		t.Skipf("LPOS took %v, too fast to show a stall", first)
	}
	if got := infoInt(t, admin, "stats", "loop_handoffs_slow"); got != before+1 {
		t.Fatalf("loop_handoffs_slow %d after the first LPOS, want %d", got, before+1)
	}
	v, err := admin.Do("LATENCY", "LATEST")
	if err != nil || len(v.Elems) != 1 || len(v.Elems[0].Elems) != 4 ||
		string(v.Elems[0].Elems[0].Str) != "loop-stall" || v.Elems[0].Elems[3].Int < 1 {
		t.Fatalf("LATENCY LATEST = %+v, %v", v, err)
	}
	took, worst, pings := stallDuring(t, a, b, "LPOS", "big", "nomatch")
	if worst > took/4 {
		t.Fatalf("a PING took %v while the second LPOS ran %v (%d PINGs): the loop was held up again", worst, took, pings)
	}
	if got := infoInt(t, admin, "stats", "loop_handoffs_slow"); got != before+1 {
		t.Fatalf("loop_handoffs_slow %d after the second LPOS, want %d", got, before+1)
	}

	if got := admin.DoS("CONFIG", "SET", "loop-slow-handoff-us", "0"); got != "+OK" {
		t.Fatalf("CONFIG SET loop-slow-handoff-us 0 = %s", got)
	}
	c := testutil.MustDial(t, addr)
	if got := c.DoS("LPOS", "big", "nomatch"); got != "(nil)" {
		t.Fatalf("LPOS = %s", got)
	}
	if got := infoInt(t, admin, "stats", "loop_handoffs_slow"); got != before+1 {
		t.Fatalf("loop_handoffs_slow %d with the setting at 0, want %d", got, before+1)
	}
}

// TestEpoll_DebugSleepDoesNotStallLoop checks the plainest slow command:
// DEBUG SLEEP leaves the loop before it runs, so another client on the
// same loop is served while it sleeps.
func TestEpoll_DebugSleepDoesNotStallLoop(t *testing.T) {
	addr := startOneLoop(t)
	a, b := testutil.MustDial(t, addr), testutil.MustDial(t, addr)
	for _, c := range []*testutil.Client{a, b} {
		if got := c.DoS("PING"); got != "+PONG" {
			t.Fatalf("PING = %s", got)
		}
	}
	took, worst, pings := stallDuring(t, a, b, "DEBUG", "SLEEP", "0.5")
	if took < 500*time.Millisecond {
		t.Fatalf("DEBUG SLEEP 0.5 answered after %v", took)
	}
	if worst > 100*time.Millisecond || pings < 10 {
		t.Fatalf("while DEBUG SLEEP ran, %d PINGs, the slowest %v: the loop was held up", pings, worst)
	}
}
