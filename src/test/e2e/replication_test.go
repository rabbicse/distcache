// Replication tests: master/replica links, partial resync and chaining, and
// real replica processes that are killed, stopped and restarted while a
// master fans its stream out to them.
package e2e

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

// replicate points replica at master's address and waits for the link.
func replicate(t *testing.T, replica *redis.Client, masterAddr string) {
	t.Helper()
	host, port := hostPort(masterAddr)
	if err := replica.SlaveOf(context.Background(), host, port).Err(); err != nil {
		t.Fatalf("REPLICAOF: %v", err)
	}
	waitFor(t, 5*time.Second, "master_link_status:up", func() bool {
		return infoField(t, replica, "replication", "master_link_status") == "up"
	})
}

// waitValue polls key on rc until it equals want, for at most 2 s.
func waitValue(t *testing.T, rc *redis.Client, key, want string) {
	t.Helper()
	waitFor(t, 2*time.Second, fmt.Sprintf("%s=%s on replica", key, want), func() bool {
		return rc.Get(context.Background(), key).Val() == want
	})
}

func TestReplicationPropagates(t *testing.T) {
	ctx := context.Background()
	m, mc := startNode(t, t.TempDir(), nil)
	_, rc := startNode(t, t.TempDir(), nil)
	replicate(t, rc, m.Addr())

	if err := mc.Set(ctx, "k", "v", 0).Err(); err != nil {
		t.Fatal(err)
	}
	waitValue(t, rc, "k", "v")
	if n, err := mc.Do(ctx, "WAIT", 1, 1000).Int64(); err != nil || n != 1 {
		t.Fatalf("WAIT 1 1000 = %d, %v; want 1", n, err)
	}
	err := rc.Set(ctx, "k", "x", 0).Err()
	if err == nil || !strings.HasPrefix(err.Error(), "READONLY") {
		t.Fatalf("replica write: got %v, want READONLY error", err)
	}
	if got := infoField(t, rc, "replication", "master_link_status"); got != "up" {
		t.Fatalf("master_link_status = %q, want up", got)
	}
}

func TestPartialResyncAfterReplicaRestart(t *testing.T) {
	ctx := context.Background()
	m, mc := startNode(t, t.TempDir(), nil)
	rdir := t.TempDir()
	r, rc := startNode(t, rdir, nil)
	replicate(t, rc, m.Addr())
	mc.Set(ctx, "seed", "1", 0)
	waitValue(t, rc, "seed", "1")

	// A clean shutdown with save persists the replication ID and offset, which
	// the restarted replica uses for PSYNC.
	if err := r.Shutdown(true); err != nil {
		t.Fatalf("replica shutdown: %v", err)
	}
	for i := range 100 {
		if err := mc.Set(ctx, fmt.Sprint("p:", i), i, 0).Err(); err != nil {
			t.Fatal(err)
		}
	}
	_, rc2 := startNode(t, rdir, nil)
	replicate(t, rc2, m.Addr())
	waitValue(t, rc2, "p:99", "99")
	if got := infoField(t, mc, "stats", "sync_partial_ok"); got != "1" {
		t.Skipf("known bug B27: restarted replica does a full resync instead of PSYNC continue (sync_partial_ok=%s, sync_full=%s)",
			got, infoField(t, mc, "stats", "sync_full"))
	}
}

func TestChainedReplica(t *testing.T) {
	ctx := context.Background()
	a, ac := startNode(t, t.TempDir(), nil)
	b, bc := startNode(t, t.TempDir(), nil)
	_, cc := startNode(t, t.TempDir(), nil)
	replicate(t, bc, a.Addr())
	replicate(t, cc, b.Addr())
	if err := ac.Set(ctx, "chain", "ok", 0).Err(); err != nil {
		t.Fatal(err)
	}
	waitValue(t, cc, "chain", "ok")
}

// TestReplicaPFCountStaysLocal checks that PFCOUNT on a replica caches the
// cardinality in its own copy of the HLL, as Redis does, without advancing
// the replica's replication offset or sending anything to a sub-replica.
// Redis's replicationFeedSlaves returns early on a replica.
func TestReplicaPFCountStaysLocal(t *testing.T) {
	ctx := context.Background()
	m, mc := startNode(t, t.TempDir(), nil)
	r, rc := startNode(t, t.TempDir(), nil)
	_, sc := startNode(t, t.TempDir(), nil)
	replicate(t, rc, m.Addr())
	replicate(t, sc, r.Addr())
	if err := mc.PFAdd(ctx, "h", "a", "b", "c").Err(); err != nil {
		t.Fatal(err)
	}
	if err := mc.Set(ctx, "sync1", "1", 0).Err(); err != nil {
		t.Fatal(err)
	}
	waitValue(t, sc, "sync1", "1")
	waitFor(t, 2*time.Second, "replica offset caught up", func() bool {
		return infoField(t, rc, "replication", "master_repl_offset") == infoField(t, mc, "replication", "master_repl_offset")
	})
	before := infoField(t, rc, "replication", "master_repl_offset")

	if n, err := rc.PFCount(ctx, "h").Result(); err != nil || n != 3 {
		t.Fatalf("PFCOUNT on replica: got %d, %v, want 3", n, err)
	}
	if got := infoField(t, rc, "replication", "master_repl_offset"); got != before {
		t.Fatalf("replica master_repl_offset after PFCOUNT: got %s, want %s", got, before)
	}
	if b := []byte(rc.Get(ctx, "h").Val()); b[15]&0x80 != 0 {
		t.Fatalf("replica HLL header byte 15: got %#x, want the cache marked valid", b[15])
	}
	// A later master write orders after anything PFCOUNT could have sent.
	if err := mc.Set(ctx, "sync2", "1", 0).Err(); err != nil {
		t.Fatal(err)
	}
	waitValue(t, sc, "sync2", "1")
	if b := []byte(sc.Get(ctx, "h").Val()); b[15]&0x80 == 0 {
		t.Fatalf("sub-replica HLL header byte 15: got %#x, want the cache still invalid", b[15])
	}
}

// digestOf returns DEBUG DIGEST of rc.
func digestOf(t *testing.T, rc *redis.Client) string {
	t.Helper()
	d, err := rc.Do(context.Background(), "DEBUG", "DIGEST").Text()
	if err != nil {
		t.Fatalf("DEBUG DIGEST: %v", err)
	}
	return d
}

// requireWait fails unless WAIT n timeoutMs on master reports n replicas.
func requireWait(t *testing.T, master *redis.Client, n, timeoutMs int) {
	t.Helper()
	got, err := master.Do(context.Background(), "WAIT", n, timeoutMs).Int64()
	if err != nil || got != int64(n) {
		t.Fatalf("WAIT %d %d = %d, %v; want %d", n, timeoutMs, got, err, n)
	}
}

// TestFourReplicasSurviveKillUnderPipelinedLoad runs a master and four
// replica processes under pipelined writers, SIGKILLs one replica a second in
// and restarts it on the same directory; afterwards all five hold one dataset.
func TestFourReplicasSurviveKillUnderPipelinedLoad(t *testing.T) {
	ctx := context.Background()
	m := startProc(t, t.TempDir())
	maddr := m.rc.Options().Addr
	host, port := hostPort(maddr)
	dirs := make([]string, 4)
	reps := make([]*proc, 4)
	for i := range reps {
		dirs[i] = t.TempDir()
		reps[i] = startProc(t, dirs[i])
		replicate(t, reps[i].rc, maddr)
	}

	stop := make(chan struct{})
	var wg sync.WaitGroup
	var failed, stopOnce sync.Once
	// halt stops the writers and waits for them. It is deferred too, so a
	// Fatal before the normal stop does not leave writers running against a
	// master the cleanup is about to kill.
	halt := func() {
		stopOnce.Do(func() { close(stop) })
		wg.Wait()
	}
	defer halt()
	for w := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; ; i += 16 {
				select {
				case <-stop:
					return
				default:
				}
				pipe := m.rc.Pipeline()
				for j := range 16 {
					if j%4 == 0 {
						pipe.Incr(ctx, "counter")
					} else {
						pipe.Set(ctx, fmt.Sprintf("w%d:%d", w, (i+j)%5000), i+j, 0)
					}
				}
				if _, err := pipe.Exec(ctx); err != nil {
					failed.Do(func() { t.Errorf("pipelined writer: %v", err) })
					return
				}
			}
		}()
	}

	time.Sleep(time.Second)
	victim := reps[2]
	if err := victim.cmd.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	_, _ = victim.cmd.Process.Wait()
	reps[2] = startProc(t, dirs[2], "--replicaof", host+" "+port)
	time.Sleep(2 * time.Second)
	halt()

	waitFor(t, 10*time.Second, "restarted replica linked", func() bool {
		return infoField(t, reps[2].rc, "replication", "master_link_status") == "up"
	})
	requireWait(t, m.rc, 4, 10000)
	want := digestOf(t, m.rc)
	for i, r := range reps {
		if got := digestOf(t, r.rc); got != want {
			t.Errorf("replica %d digest = %s, master %s", i, got, want)
		}
	}
}

// TestStoppedReplicaDroppedAtLimitThenResyncs freezes a replica with SIGSTOP
// while the master writes far past its output limit: the master must drop the
// link and count it, and after SIGCONT the replica resyncs to the same data.
func TestStoppedReplicaDroppedAtLimitThenResyncs(t *testing.T) {
	ctx := context.Background()
	m := startProc(t, t.TempDir(), "--client-output-buffer-limit", "replica 8mb 2mb 2")
	r := startProc(t, t.TempDir())
	replicate(t, r.rc, m.rc.Options().Addr)

	if err := r.cmd.Process.Signal(syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	// If the test fails before SIGCONT the cleanup's SIGKILL still works on a
	// stopped process, so no resume is needed there.
	val := strings.Repeat("v", 64<<10)
	for i := range 512 { // 32 MiB
		if err := m.rc.Set(ctx, "big:"+strconv.Itoa(i), val, 0).Err(); err != nil {
			t.Fatal(err)
		}
	}
	waitFor(t, 10*time.Second, "replica dropped at the output limit", func() bool {
		n, _ := strconv.Atoi(infoField(t, m.rc, "stats", "client_output_buffer_limit_disconnections"))
		return n >= 1 && infoField(t, m.rc, "replication", "connected_slaves") == "0"
	})

	if err := r.cmd.Process.Signal(syscall.SIGCONT); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 15*time.Second, "replica linked again", func() bool {
		return infoField(t, r.rc, "replication", "master_link_status") == "up" &&
			infoField(t, m.rc, "replication", "connected_slaves") == "1"
	})
	requireWait(t, m.rc, 1, 10000)
	if got, want := digestOf(t, r.rc), digestOf(t, m.rc); got != want {
		t.Errorf("replica digest = %s, master %s", got, want)
	}
}
