// Tests of what a blocking write does while FAILOVER holds it: shutdown must
// not hang, a disconnect must abandon it, and ABORT must free a stuck drain.
package server_test

import (
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// TestFailover_ShutdownWithWokenWaiterDuringPause: blocked BLPOP clients are
// woken while the pause is up (as a replica's load would); Shutdown must
// still finish.
func TestFailover_ShutdownWithWokenWaiterDuringPause(t *testing.T) {
	s, maddr := testutil.StartServer(t, nil)
	m := testutil.MustDial(t, maddr)
	_, _ = foFakeReplica(t, maddr, "7007") // never acknowledges
	m.DoS("SET", "k", "v")
	for i := 0; i < 3; i++ {
		b := testutil.MustDial(t, maddr)
		if err := b.Send("BLPOP", "q", "0"); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(150 * time.Millisecond)
	if got := m.DoS("FAILOVER"); got != "+OK" {
		t.Fatalf("FAILOVER: %s", got)
	}
	s.SignalBlockedForTest()
	time.Sleep(200 * time.Millisecond)
	done := make(chan error, 1)
	go func() { done <- s.Shutdown(false) }()
	select {
	case err := <-done:
		if err != nil {
			t.Logf("Shutdown: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Shutdown did not finish while woken BLPOP waiters were held by the failover pause")
	}
}

// TestFailover_HeldBlockingPopAbandonedOnDisconnect: a BLPOP on a list with
// data that is held by the pause must not pop for a client that went away.
func TestFailover_HeldBlockingPopAbandonedOnDisconnect(t *testing.T) {
	_, maddr := testutil.StartServer(t, nil)
	m := testutil.MustDial(t, maddr)
	_, _ = foFakeReplica(t, maddr, "7008")
	m.DoS("RPUSH", "l", "a", "b")
	if got := m.DoS("FAILOVER"); got != "+OK" {
		t.Fatalf("FAILOVER: %s", got)
	}
	w := testutil.MustDial(t, maddr)
	if err := w.Send("BLPOP", "l", "0"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	_ = w.Close()
	time.Sleep(200 * time.Millisecond)
	m.DoS("FAILOVER", "ABORT")
	time.Sleep(300 * time.Millisecond)
	if got := m.DoS("LLEN", "l"); got != ":2" {
		t.Errorf("LLEN after the held BLPOP's client left: %s, want :2 (an element was popped for a dead socket)", got)
	}
}

// TestFailover_AbortWhileDrainStuck: FAILOVER ABORT gets out while a write
// that began before the pause has not finished.
func TestFailover_AbortWhileDrainStuck(t *testing.T) {
	s, maddr := testutil.StartServer(t, nil)
	m := testutil.MustDial(t, maddr)
	ss := s.NewSession()
	defer ss.Close()
	_, _ = foFakeReplica(t, maddr, "7009")
	m.DoS("SET", "k", "v")
	ss.SetInflightForTest(true) // a write that never finishes
	if got := m.DoS("FAILOVER"); got != "+OK" {
		t.Fatalf("FAILOVER: %s", got)
	}
	time.Sleep(300 * time.Millisecond)
	if got := foInfo(t, m, "master_failover_state"); got != "waiting-for-sync" {
		t.Errorf("state during the stuck drain: %s", got)
	}
	if got := m.DoS("FAILOVER", "ABORT"); got != "+OK" {
		t.Fatalf("ABORT: %s", got)
	}
	if got := m.DoS("SET", "k2", "v"); got != "+OK" {
		t.Errorf("write after ABORT: %s", got)
	}
	ss.SetInflightForTest(false)
	// A new failover is not held up by the old loop.
	if got := m.DoS("FAILOVER", "TIMEOUT", "300"); got != "+OK" {
		t.Fatalf("second FAILOVER: %s", got)
	}
	foEventually(t, "second failover times out", func() bool { return foInfo(t, m, "master_failover_state") == "no-failover" })
}
