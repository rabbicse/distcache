// Tests that FAILOVER's drain covers in-process sessions and blocking writes.
// The two race tests are regression guards: their window is microseconds wide
// and they do not fail reliably without the fix.
package server_test

import (
	"net"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// TestFailover_SessionWritersNotLost runs in-process Session writers (as the
// web console does) through a failover: every write a session got OK for must
// be on the new master.
func TestFailover_SessionWritersNotLost(t *testing.T) {
	port, mp := foFreePort(t), foFreePort(t)
	ms, maddr := testutil.StartServer(t, func(c *config.Config) { c.Port = mp })
	_, raddr := testutil.StartServer(t, func(c *config.Config) { c.Port = port })
	m, r := testutil.MustDial(t, maddr), testutil.MustDial(t, raddr)
	host, mport, _ := net.SplitHostPort(maddr)
	r.DoS("REPLICAOF", host, mport)
	foEventually(t, "replica online", func() bool { return foInfo(t, m, "connected_slaves") == "1" })
	var mu sync.Mutex
	acked := map[string]string{}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for w := 0; w < 6; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ss := ms.NewSession()
			defer ss.Close()
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
				}
				k, v := "s"+strconv.Itoa(w)+"-"+strconv.Itoa(i), strconv.Itoa(i)
				if rep, err := ss.Exec("SET", k, v); err == nil && rep.Type == '+' {
					mu.Lock()
					acked[k] = v
					mu.Unlock()
				}
			}
		}()
	}
	time.Sleep(50 * time.Millisecond)
	if got := m.DoS("FAILOVER", "TO", "127.0.0.1", strconv.Itoa(port), "TIMEOUT", "20000"); got != "+OK" {
		t.Fatalf("FAILOVER: %s", got)
	}
	foEventually(t, "failover done", func() bool {
		return foInfo(t, r, "role") == "master" && foInfo(t, m, "master_failover_state") == "no-failover"
	})
	close(stop)
	wg.Wait()
	mu.Lock()
	defer mu.Unlock()
	for k, v := range acked {
		if got := r.DoS("GET", k); got != strconv.Quote(v) {
			t.Fatalf("acknowledged session write %s=%s is %s on the new master", k, v, got)
		}
	}
}

// TestFailover_BlockingPopHeldDuringPause checks that BLPOP on a list with
// data does not run while the pause holds writes, and runs after ABORT.
func TestFailover_BlockingPopHeldDuringPause(t *testing.T) {
	_, maddr := testutil.StartServer(t, nil)
	m := testutil.MustDial(t, maddr)
	_, _ = foFakeReplica(t, maddr, "7005") // never acknowledges
	m.DoS("RPUSH", "l", "a", "b")
	if got := m.DoS("FAILOVER"); got != "+OK" {
		t.Fatalf("FAILOVER: %s", got)
	}
	before := foInfo(t, m, "master_repl_offset")
	w := testutil.MustDial(t, maddr)
	done := make(chan string, 1)
	go func() { done <- w.DoS("BLPOP", "l", "0") }()
	select {
	case got := <-done:
		t.Fatalf("BLPOP ran during the pause: %s", got)
	case <-time.After(300 * time.Millisecond):
	}
	if after := foInfo(t, m, "master_repl_offset"); after != before {
		t.Errorf("offset moved during the pause: %s -> %s", before, after)
	}
	m.DoS("FAILOVER", "ABORT")
	if got := <-done; got != `*["l", "a"]` {
		t.Errorf("BLPOP after ABORT: %s", got)
	}
}

// TestFailover_BlockedWaiterNotServedDuringPause checks that a client blocked
// before the pause is not woken into a pop while paused: the push that would
// wake it is held, and after ABORT the waiter is served.
func TestFailover_BlockedWaiterNotServedDuringPause(t *testing.T) {
	_, maddr := testutil.StartServer(t, nil)
	m := testutil.MustDial(t, maddr)
	_, _ = foFakeReplica(t, maddr, "7006")
	m.DoS("SET", "k", "v") // the replica never acknowledges it: the failover keeps waiting
	b := testutil.MustDial(t, maddr)
	done := make(chan string, 1)
	go func() { done <- b.DoS("BLPOP", "q", "0") }()
	time.Sleep(100 * time.Millisecond)
	if got := m.DoS("FAILOVER"); got != "+OK" {
		t.Fatalf("FAILOVER: %s", got)
	}
	p := testutil.MustDial(t, maddr)
	pushed := make(chan string, 1)
	go func() { pushed <- p.DoS("RPUSH", "q", "x") }()
	select {
	case got := <-done:
		t.Fatalf("waiter served during the pause: %s", got)
	case <-pushed:
		t.Fatal("RPUSH ran during the pause")
	case <-time.After(300 * time.Millisecond):
	}
	m.DoS("FAILOVER", "ABORT")
	if got := <-done; got != `*["q", "x"]` {
		t.Errorf("waiter after ABORT: %s", got)
	}
	<-pushed
}

// TestFailover_BlockingPopsNotLost pops from a list with BLPOP from several
// clients during a failover: an element a client got must not be on the new
// master, and every other element must be.
func TestFailover_BlockingPopsNotLost(t *testing.T) {
	m, r, rport := foPair(t)
	maddr := m.Conn.RemoteAddr().String()
	const n = 20000
	args := []string{"RPUSH", "l"}
	for i := 0; i < n; i++ {
		args = append(args, strconv.Itoa(i))
	}
	m.DoS(args...)
	foEventually(t, "list replicated", func() bool { return r.DoS("LLEN", "l") == ":"+strconv.Itoa(n) })
	var mu sync.Mutex
	popped := map[string]bool{}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for w := 0; w < 6; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, err := testutil.Dial(maddr)
			if err != nil {
				return
			}
			defer func() { _ = c.Close() }()
			for {
				select {
				case <-stop:
					return
				default:
				}
				v, err := c.Do("BLPOP", "l", "1")
				if err != nil {
					return
				}
				if v.Type == '*' && len(v.Elems) == 2 {
					mu.Lock()
					popped[string(v.Elems[1].Str)] = true
					mu.Unlock()
				}
			}
		}()
	}
	time.Sleep(30 * time.Millisecond)
	if got := m.DoS("FAILOVER", "TO", "127.0.0.1", rport, "TIMEOUT", "20000"); got != "+OK" {
		t.Fatalf("FAILOVER: %s", got)
	}
	foEventually(t, "failover done", func() bool {
		return foInfo(t, r, "role") == "master" && foInfo(t, m, "master_failover_state") == "no-failover"
	})
	close(stop)
	wg.Wait()
	mu.Lock()
	defer mu.Unlock()
	if len(popped) == 0 {
		t.Fatal("no element was popped before the failover; the test checks nothing")
	}
	if got, want := r.DoS("LLEN", "l"), ":"+strconv.Itoa(n-len(popped)); got != want {
		t.Fatalf("new master has %s elements, want %s (%d popped on the old master)", got, want, len(popped))
	}
	for v := range popped {
		if r.DoS("LPOS", "l", v) != "(nil)" {
			t.Fatalf("element %s was popped on the old master but is on the new one", v)
		}
	}
}
