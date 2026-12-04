// Test of repl-backlog-ttl racing with replicas attaching under concurrent
// writes.

package server_test

import (
	"math/rand"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// expireNow makes the master's backlog expire deterministically: it sets the
// TTL to 1 s, attaches and closes one recorder, then polls INFO until the
// backlog is inactive. It returns the replication id and offset the master
// had before the expiry.
func expireNow(t *testing.T, ctl *testutil.Client, addr string) (id string, off int64) {
	t.Helper()
	mustOK(t, ctl, "CONFIG", "SET", "repl-backlog-ttl", "1")
	r := recordStream(t, addr)
	id, off = r.ID, r.Start
	_ = r.c.Close() // best-effort: the recorder is done
	deadline := time.Now().Add(30 * time.Second)
	for infoStr(t, ctl, "replication", "repl_backlog_active") != "0" {
		if time.Now().After(deadline) {
			t.Fatal("backlog never expired")
		}
		time.Sleep(50 * time.Millisecond)
	}
	return id, off
}

// TestBacklogTTL_PsyncOldIDAfterExpiry checks a PSYNC with the pre-expiry id
// and offset gets a full resync under the new id.
func TestBacklogTTL_PsyncOldIDAfterExpiry(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	ctl := testutil.MustDial(t, addr)
	mustOK(t, ctl, "SET", "k", "v")
	oldID, off := expireNow(t, ctl, addr)
	_, line := psyncReply(t, addr, oldID, off+1)
	f := strings.Fields(line)
	if len(f) != 3 || f[0] != "FULLRESYNC" {
		t.Fatalf("PSYNC old id reply %q, want FULLRESYNC", line)
	}
	if f[1] == oldID {
		t.Fatalf("FULLRESYNC advertised the old id %s", oldID)
	}
	if got := infoStr(t, ctl, "replication", "master_replid"); got != f[1] {
		t.Fatalf("FULLRESYNC id %s, master_replid %s", f[1], got)
	}
}

// TestBacklogTTL_RaceWithAttach expires the backlog, then attaches a real
// replica while writers keep running (the stream restarts at a non-zero
// offset), and checks nothing was lost. A random attach/close loop under the
// 1 s TTL adds incidental expiry races. Run with -race.
func TestBacklogTTL_RaceWithAttach(t *testing.T) {
	_, mAddr := testutil.StartServer(t, nil)
	ctl := testutil.MustDial(t, mAddr)
	mustOK(t, ctl, "SET", "seed", "1")
	expireNow(t, ctl, mAddr)

	stop := make(chan struct{})
	wait := incrWriters(t, mAddr, 8, stop)
	rng := rand.New(rand.NewSource(1))
	loopEnd := time.Now().Add(2 * time.Second)
	for time.Now().Before(loopEnd) {
		r := recordStream(t, mAddr)
		_ = r.c.Close() // best-effort: the recorder is done
		time.Sleep(time.Duration(rng.Intn(1500)) * time.Millisecond)
	}
	// Let the backlog expire again with writers running, then attach the
	// real replica while they are still writing.
	deadline := time.Now().Add(30 * time.Second)
	for infoStr(t, ctl, "replication", "repl_backlog_active") != "0" {
		if time.Now().After(deadline) {
			t.Fatal("backlog never expired the second time")
		}
		time.Sleep(50 * time.Millisecond)
	}
	_, rAddr := testutil.StartServer(t, nil)
	rep := testutil.MustDial(t, rAddr)
	replicaOf(t, rep, mAddr)
	waitInfoField(t, rep, "replication", "master_link_status:up")
	time.Sleep(200 * time.Millisecond) // writes streamed after the full sync
	close(stop)
	want := wait()

	checkCounters(t, ctl, "master", want)
	for {
		if got := ctl.DoS("WAIT", "1", "5000"); got == ":1" {
			break
		}
		if time.Now().After(deadline.Add(30 * time.Second)) {
			t.Fatal("replica never acknowledged")
		}
	}
	checkCounters(t, rep, "replica", want)
	if m, r := ctl.DoS("DEBUG", "DIGEST"), rep.DoS("DEBUG", "DIGEST"); m != r {
		t.Fatalf("digest mismatch: master %s replica %s", m, r)
	}
}
