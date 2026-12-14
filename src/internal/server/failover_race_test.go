// Tests of FAILOVER's pause boundary, offset stability, target matching and
// blocked-client handling.
package server_test

import (
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// foSnapshotReplica sends PSYNC ? -1 on f and reads the snapshot.
func foSnapshotReplica(t *testing.T, f *testutil.Client) {
	t.Helper()
	if err := f.Send("PSYNC", "?", "-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Read(); err != nil {
		t.Fatal(err)
	}
	if _, err := f.ReadSnapshot(); err != nil {
		t.Fatal(err)
	}
}

// foStat returns a field of INFO stats.
func foStat(t *testing.T, c *testutil.Client, field string) string {
	t.Helper()
	v, err := c.Do("INFO", "stats")
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range strings.Split(string(v.Str), "\r\n") {
		if k, val, ok := strings.Cut(l, ":"); ok && k == field {
			return val
		}
	}
	return ""
}

// TestFailover_NoAcknowledgedWriteLost fires writes from several clients while
// a failover runs: every write the old master acknowledged with +OK must be
// on the new master.
func TestFailover_NoAcknowledgedWriteLost(t *testing.T) {
	for round := 0; round < 5; round++ {
		m, r, rport := foPair(t)
		maddr := m.Conn.RemoteAddr().String()
		var mu sync.Mutex
		acked := map[string]string{}
		stop := make(chan struct{})
		var wg sync.WaitGroup
		for w := 0; w < 8; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				c, err := testutil.Dial(maddr)
				if err != nil {
					return
				}
				defer func() { _ = c.Close() }()
				for i := 0; ; i++ {
					select {
					case <-stop:
						return
					default:
					}
					k, v := "w"+strconv.Itoa(w)+"-"+strconv.Itoa(i), strconv.Itoa(i)
					if c.DoS("SET", k, v) == "+OK" {
						mu.Lock()
						acked[k] = v
						mu.Unlock()
					}
				}
			}()
		}
		time.Sleep(50 * time.Millisecond)
		if got := m.DoS("FAILOVER", "TO", "127.0.0.1", rport, "TIMEOUT", "20000"); got != "+OK" {
			t.Fatalf("FAILOVER: %s", got)
		}
		foEventually(t, "failover done", func() bool {
			return foInfo(t, r, "role") == "master" && foInfo(t, m, "master_failover_state") == "no-failover"
		})
		close(stop)
		wg.Wait()
		foEventually(t, "old master in sync", func() bool {
			return foInfo(t, m, "master_link_status") == "up" && foInfo(t, m, "master_repl_offset") == foInfo(t, r, "master_repl_offset")
		})
		mu.Lock()
		for k, v := range acked {
			if got := r.DoS("GET", k); got != strconv.Quote(v) {
				t.Fatalf("round %d: acknowledged write %s=%s is %s on the new master", round, k, v, got)
			}
		}
		mu.Unlock()
	}
}

// TestFailover_PausedOffsetDoesNotMove checks that neither eviction nor lazy
// expiry changes the offset while writes are paused, so the target can catch up.
func TestFailover_PausedOffsetDoesNotMove(t *testing.T) {
	_, maddr := testutil.StartServer(t, nil)
	m := testutil.MustDial(t, maddr)
	_, _ = foFakeReplica(t, maddr, "7003") // never acknowledges
	m.DoS("SET", "exp", "1", "PX", "30")
	for i := 0; i < 50; i++ {
		m.DoS("SET", "fill"+strconv.Itoa(i), strings.Repeat("x", 100))
	}
	m.DoS("CONFIG", "SET", "maxmemory-policy", "allkeys-lru")
	if got := m.DoS("FAILOVER"); got != "+OK" {
		t.Fatalf("FAILOVER: %s", got)
	}
	time.Sleep(100 * time.Millisecond)       // "exp" is expired now
	m.DoS("CONFIG", "SET", "maxmemory", "1") // CONFIG SET itself may evict once
	before := foInfo(t, m, "master_repl_offset")
	evicted := foStat(t, m, "evicted_keys")
	w := testutil.MustDial(t, maddr)
	w2 := testutil.MustDial(t, maddr)
	done := make(chan string, 2)
	go func() { done <- w.DoS("SET", "exp", "2") }()       // would lazily expire "exp" and propagate a DEL
	go func() { done <- w2.DoS("APPEND", "fill1", "y") }() // denyoom: would evict first
	time.Sleep(300 * time.Millisecond)
	if got := m.DoS("GET", "exp"); got != "(nil)" {
		t.Errorf("GET of an expired key: %s", got)
	}
	if after := foInfo(t, m, "master_repl_offset"); after != before {
		t.Errorf("master_repl_offset moved while paused: %s -> %s", before, after)
	}
	if got := foStat(t, m, "evicted_keys"); got != evicted {
		t.Errorf("evicted_keys moved while paused: %s -> %s", evicted, got)
	}
	if got := foStat(t, m, "expired_keys"); got != "0" {
		t.Errorf("expired_keys while paused: %s", got)
	}
	m.DoS("CONFIG", "SET", "maxmemory", "0")
	m.DoS("FAILOVER", "ABORT")
	<-done
	<-done
}

// TestFailover_TargetMatching covers the announced ip-address and replicas
// that announced no usable port.
func TestFailover_TargetMatching(t *testing.T) {
	_, maddr := testutil.StartServer(t, nil)
	m := testutil.MustDial(t, maddr)
	f := testutil.MustDial(t, maddr)
	f.DoS("REPLCONF", "listening-port", "7004")
	f.DoS("REPLCONF", "ip-address", "10.9.8.7")
	foSnapshotReplica(t, f)
	foEventually(t, "online", func() bool { return strings.Contains(foInfo(t, m, "slave0"), "state=online") })
	m.DoS("SET", "k", "v") // the replica never acknowledges it, so FAILOVER keeps waiting
	const notReplica = "-ERR FAILOVER target HOST and PORT is not a replica."
	if got := m.DoS("FAILOVER", "TO", "127.0.0.1", "7004"); got != notReplica {
		t.Errorf("TO the peer address: %s", got)
	}
	if got := m.DoS("FAILOVER", "TO", "10.9.8.7", "7004"); got != "+OK" {
		t.Errorf("TO the announced address: %s", got)
	}
	m.DoS("FAILOVER", "ABORT")
	// A replica that announced no listening port is no target.
	g := testutil.MustDial(t, maddr)
	foSnapshotReplica(t, g)
	foEventually(t, "second online", func() bool {
		return foInfo(t, m, "connected_slaves") == "2" && strings.Contains(foInfo(t, m, "slave0"), "state=online") && strings.Contains(foInfo(t, m, "slave1"), "state=online")
	})
	if got := m.DoS("FAILOVER", "TO", "127.0.0.1", "0"); got != notReplica {
		t.Errorf("TO port 0: %s", got)
	}
}

// TestFailover_BlockedClientsDisconnected checks that a node turning replica
// unblocks its blocked clients with -UNBLOCKED and closes them, as Redis does.
func TestFailover_BlockedClientsDisconnected(t *testing.T) {
	_, maddr := testutil.StartServer(t, nil)
	_, taddr := testutil.StartServer(t, nil)
	b := testutil.MustDial(t, maddr)
	if err := b.Send("BLPOP", "nolist", "0"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	host, port, _ := net.SplitHostPort(taddr)
	if got := testutil.MustDial(t, maddr).DoS("REPLICAOF", host, port); got != "+OK" {
		t.Fatalf("REPLICAOF: %s", got)
	}
	v, err := b.Read()
	if err != nil || v.Type != '-' || !strings.HasPrefix(string(v.Str), "UNBLOCKED force unblock from blocking operation, instance state changed (master -> replica?)") {
		t.Fatalf("blocked client got %v, %v", v, err)
	}
	if _, err := b.Read(); err == nil {
		t.Errorf("blocked client's connection stayed open")
	}
}
