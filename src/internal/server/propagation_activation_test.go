// Tests that writes racing with the moment propagation first becomes active
// (the AOF is enabled, or the first replica attaches) are neither lost nor
// applied twice. Until then the write path skips the propagator entirely.
package server_test

import (
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// incrWriters starts n clients that INCR their own counters until stop is
// closed. It returns a function that waits for them and reports how many
// INCRs each counter acknowledged.
func incrWriters(t *testing.T, addr string, n int, stop <-chan struct{}) func() []int64 {
	t.Helper()
	acked := make([]atomic.Int64, n)
	var wg sync.WaitGroup
	for i := range n {
		c := testutil.MustDial(t, addr)
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { _ = c.Close() }()
			key := "ctr:" + strconv.Itoa(i)
			for {
				select {
				case <-stop:
					return
				default:
				}
				if got := c.DoS("INCR", key); strings.HasPrefix(got, ":") {
					acked[i].Add(1)
				}
			}
		}()
	}
	return func() []int64 {
		wg.Wait()
		out := make([]int64, n)
		for i := range acked {
			out[i] = acked[i].Load()
		}
		return out
	}
}

// checkCounters compares every counter on c with the acknowledged count.
func checkCounters(t *testing.T, c *testutil.Client, where string, want []int64) {
	t.Helper()
	for i, w := range want {
		wantReply := "(nil)"
		if w > 0 {
			wantReply = fmt.Sprintf("%q", strconv.FormatInt(w, 10))
		}
		if got := c.DoS("GET", "ctr:"+strconv.Itoa(i)); got != wantReply {
			t.Errorf("%s: ctr:%d = %s, want %s", where, i, got, wantReply)
		}
	}
}

func TestPropagation_EnablingAOFUnderWritesLosesNothing(t *testing.T) {
	dir := t.TempDir()
	s, addr := testutil.StartServerOpts(t, testutil.Options{Mutate: func(c *config.Config) { c.Dir = dir }})
	stop := make(chan struct{})
	wait := incrWriters(t, addr, 8, stop)

	time.Sleep(100 * time.Millisecond) // writes before anything consumes the stream
	admin := testutil.MustDial(t, addr)
	if got := admin.DoS("CONFIG", "SET", "appendonly", "yes"); got != "+OK" {
		t.Fatalf("CONFIG SET appendonly yes = %s", got)
	}
	waitInfoField(t, admin, "persistence", "aof_rewrite_in_progress:0")
	time.Sleep(100 * time.Millisecond) // writes after the log is live
	close(stop)
	want := wait()
	checkCounters(t, admin, "before restart", want)
	if err := s.Shutdown(false); err != nil {
		t.Fatal(err)
	}

	_, addr = testutil.StartServerOpts(t, testutil.Options{Mutate: func(c *config.Config) {
		c.Dir = dir
		c.AppendOnly.Store(true)
	}})
	checkCounters(t, testutil.MustDial(t, addr), "after restart from the AOF", want)
}

func TestPropagation_FirstReplicaUnderWritesLosesNothing(t *testing.T) {
	_, masterAddr := testutil.StartServer(t, nil)
	_, replicaAddr := testutil.StartServer(t, nil)
	stop := make(chan struct{})
	wait := incrWriters(t, masterAddr, 8, stop)

	time.Sleep(100 * time.Millisecond) // writes before any replica exists
	host, port, _ := strings.Cut(masterAddr, ":")
	replica := testutil.MustDial(t, replicaAddr)
	if got := replica.DoS("REPLICAOF", host, port); got != "+OK" {
		t.Fatalf("REPLICAOF = %s", got)
	}
	waitInfoField(t, replica, "replication", "master_link_status:up")
	time.Sleep(100 * time.Millisecond) // writes streamed after the full sync
	close(stop)
	want := wait()

	master := testutil.MustDial(t, masterAddr)
	checkCounters(t, master, "master", want)
	if got := master.DoS("WAIT", "1", "5000"); got != ":1" {
		t.Fatalf("WAIT 1 5000 = %s, want :1", got)
	}
	checkCounters(t, replica, "replica", want)
}
