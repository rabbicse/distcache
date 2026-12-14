//go:build linux

// End-to-end tests that a slow command does not hold up the other clients
// on its event loop (net-mode epoll): a command predicted slow leaves the
// loop before it runs, and a client whose command ran long on the loop
// leaves it afterwards, so it can stall its loop at most once.

package server_test

import (
	"strconv"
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
// client on the same loop, and that INFO counts the hand-off.
func TestEpoll_PredictedSlowCommandLeavesLoop(t *testing.T) {
	addr := startOneLoop(t)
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
