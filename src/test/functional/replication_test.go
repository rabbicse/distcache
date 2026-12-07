// Functional scenario: replication. A replica started as a second in-process
// server follows a master for every data type, rejects writes, replicates key
// expiry, and resynchronises after having been detached. Several replicas
// share one stream, a replica that drops its link resumes with a partial or a
// full sync depending on the backlog, and an expired backlog is rebuilt on
// the next attach.
package functional_test

import (
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// attach points replica at master and waits for the link to come up.
func attach(t *testing.T, replica *testutil.Client, masterAddr string) {
	t.Helper()
	host, port, _ := net.SplitHostPort(masterAddr)
	expect(t, replica, "+OK", "REPLICAOF", host, port)
	waitFor(t, "master link up", func() bool { return infoField(replica, "replication", "master_link_status") == "up" })
}

// replicationPair returns clients for a master and an attached replica.
func replicationPair(t *testing.T) (master, replica *testutil.Client, masterAddr string) {
	t.Helper()
	_, maddr := testutil.StartServer(t, nil)
	_, raddr := testutil.StartServer(t, nil)
	master, replica = testutil.MustDial(t, maddr), testutil.MustDial(t, raddr)
	return master, replica, maddr
}

// sync waits until the replica has acknowledged everything the master wrote.
func syncReplica(t *testing.T, master *testutil.Client) {
	t.Helper()
	expect(t, master, ":1", "WAIT", "1", "5000")
}

// TestReplication_FollowsEveryDataType checks that a replica receives a full
// sync of every data type and then follows live writes of every command
// family, TTLs included.
func TestReplication_FollowsEveryDataType(t *testing.T) {
	master, replica, maddr := replicationPair(t)
	populate(t, master) // data present before the replica attaches: full sync
	attach(t, replica, maddr)
	verify(t, replica)

	// Further writes stream live and cover every family of commands.
	master.DoS("APPEND", "str", " world")
	master.DoS("RPUSH", "list", "d")
	master.DoS("LPOP", "list")
	master.DoS("HINCRBY", "hash", "n", "5")
	master.DoS("SREM", "set", "x")
	master.DoS("ZINCRBY", "zset", "10", "one")
	master.DoS("XADD", "stream", "3-1", "k", "x")
	master.DoS("PFADD", "hll", "d")
	master.DoS("SETBIT", "bits", "100", "1")
	master.DoS("RENAME", "str:ttl", "renamed")
	master.DoS("DEL", "hash:ttl")
	syncReplica(t, master)
	expect(t, replica, `"hello world"`, "GET", "str")
	expect(t, replica, `*["b", "c", "d"]`, "LRANGE", "list", "0", "-1")
	expect(t, replica, `"5"`, "HGET", "hash", "n")
	expect(t, replica, `*["y", "z"]`, "SORT_RO", "set", "ALPHA")
	expect(t, replica, `"11"`, "ZSCORE", "zset", "one")
	expect(t, replica, ":3", "XLEN", "stream")
	expect(t, replica, ":4", "PFCOUNT", "hll")
	expect(t, replica, ":2", "BITCOUNT", "bits")
	expect(t, replica, `"temp"`, "GET", "renamed")
	if ttl := integer(t, replica, "TTL", "renamed"); ttl < 900 {
		t.Errorf("TTL survived RENAME replication = %d", ttl)
	}
	expect(t, replica, ":0", "EXISTS", "hash:ttl", "str:ttl")
}

// TestReplication_ReplicaIsReadOnly checks that a replica rejects writes with
// READONLY, still serves reads, and that both sides report their role.
func TestReplication_ReplicaIsReadOnly(t *testing.T) {
	master, replica, maddr := replicationPair(t)
	attach(t, replica, maddr)
	master.DoS("SET", "k", "v")
	syncReplica(t, master)
	for _, cmd := range [][]string{{"SET", "k", "x"}, {"DEL", "k"}, {"LPUSH", "l", "a"}, {"INCR", "n"}, {"EXPIRE", "k", "10"}} {
		if got := replica.DoS(cmd...); !strings.HasPrefix(got, "-READONLY") {
			t.Errorf("%v on replica = %s, want -READONLY", cmd, got)
		}
	}
	expect(t, replica, `"v"`, "GET", "k") // reads still work and data is untouched
	if infoField(replica, "replication", "role") != "slave" {
		t.Errorf("role = %q", infoField(replica, "replication", "role"))
	}
	if infoField(master, "replication", "role") != "master" || infoField(master, "replication", "connected_slaves") != "1" {
		t.Errorf("master INFO: role=%q slaves=%q", infoField(master, "replication", "role"), infoField(master, "replication", "connected_slaves"))
	}
}

// TestReplication_ExpiryPropagates checks that a key expiring on the master
// disappears from the replica while others stay.
func TestReplication_ExpiryPropagates(t *testing.T) {
	master, replica, maddr := replicationPair(t)
	attach(t, replica, maddr)
	master.DoS("SET", "short", "v", "PX", "100")
	master.DoS("SET", "keep", "v")
	syncReplica(t, master)
	waitFor(t, "short to vanish on replica", func() bool { return replica.DoS("EXISTS", "short") == ":0" })
	expect(t, replica, `"v"`, "GET", "keep")
}

// TestReplication_DetachAndResync checks that a replica detached with
// REPLICAOF NO ONE and then attached again converges on the master's dataset,
// dropping its local writes, and keeps following.
func TestReplication_DetachAndResync(t *testing.T) {
	master, replica, maddr := replicationPair(t)
	master.DoS("SET", "before", "1")
	attach(t, replica, maddr)
	syncReplica(t, master)
	expect(t, replica, `"1"`, "GET", "before")

	// Detach (promote to standalone), then diverge on both sides.
	expect(t, replica, "+OK", "REPLICAOF", "NO", "ONE")
	expect(t, replica, "+OK", "SET", "local-only", "x") // now writable
	master.DoS("SET", "while-away", "2")
	master.DoS("INCR", "before-counter")
	expect(t, replica, "(nil)", "GET", "while-away")

	// Re-attach: the replica converges on the master's dataset.
	attach(t, replica, maddr)
	syncReplica(t, master)
	expect(t, replica, `"2"`, "GET", "while-away")
	expect(t, replica, `"1"`, "GET", "before-counter")
	expect(t, replica, "(nil)", "GET", "local-only")
	expect(t, replica, ":3", "DBSIZE")
	// And keeps following afterwards.
	master.DoS("SET", "after", "3")
	syncReplica(t, master)
	expect(t, replica, `"3"`, "GET", "after")
}

// statField reads a counter from the stats section as an integer.
func statField(t *testing.T, c *testutil.Client, name string) int64 {
	t.Helper()
	n, err := strconv.ParseInt(infoField(c, "stats", name), 10, 64)
	if err != nil {
		t.Fatalf("INFO stats %s = %q", name, infoField(c, "stats", name))
	}
	return n
}

// digest returns DEBUG DIGEST of c.
func digest(t *testing.T, c *testutil.Client) string {
	t.Helper()
	v, err := c.Do("DEBUG", "DIGEST")
	if err != nil {
		t.Fatalf("DEBUG DIGEST: %v", err)
	}
	return string(v.Str)
}

// sameDigest requires every replica to hold the master's dataset.
func sameDigest(t *testing.T, master *testutil.Client, replicas ...*testutil.Client) {
	t.Helper()
	want := digest(t, master)
	for i, r := range replicas {
		if got := digest(t, r); got != want {
			t.Errorf("replica %d digest = %s, master %s", i, got, want)
		}
	}
}

// TestReplication_FourReplicasFollowMixedWorkload checks that four replicas
// reading one shared stream all end with the master's digest after a mixed
// workload of every data type, MULTI/EXEC and EVAL.
func TestReplication_FourReplicasFollowMixedWorkload(t *testing.T) {
	_, maddr := testutil.StartServer(t, nil)
	master := testutil.MustDial(t, maddr)
	replicas := make([]*testutil.Client, 4)
	for i := range replicas {
		_, raddr := testutil.StartServer(t, nil)
		replicas[i] = testutil.MustDial(t, raddr)
	}
	populate(t, master) // present before attaching: full sync for every replica
	for _, r := range replicas {
		attach(t, r, maddr)
	}

	for i := range 200 {
		n := itoa(i)
		master.DoS("SET", "s:"+n, n)
		master.DoS("INCRBY", "counter", "3")
		master.DoS("RPUSH", "l", n)
		master.DoS("HSET", "h", "f"+n, n)
		master.DoS("SADD", "set", n)
		master.DoS("ZADD", "z", n, "m"+n)
		master.DoS("XADD", "x", n+"-1", "k", n)
		master.DoS("PFADD", "hll", n)
		master.DoS("SETBIT", "bits", n, "1")
		if i%10 == 0 {
			master.DoS("LPOP", "l")
			master.DoS("SREM", "set", itoa(i/2))
			master.DoS("DEL", "s:"+itoa(i/2))
		}
	}
	expect(t, master, "+OK", "MULTI")
	expect(t, master, "+QUEUED", "INCR", "tx")
	expect(t, master, "+QUEUED", "RPUSH", "txl", "a", "b")
	expect(t, master, "+QUEUED", "HSET", "txh", "a", "1")
	if got := master.DoS("EXEC"); !strings.HasPrefix(got, "*") {
		t.Fatalf("EXEC = %s", got)
	}
	master.DoS("EVAL", "redis.call('SET','ev','1'); redis.call('INCR','evn'); return redis.call('LPUSH','evl','a','b')", "0")

	expect(t, master, ":4", "WAIT", "4", "5000")
	sameDigest(t, master, replicas...)
	for _, r := range replicas {
		expect(t, r, `"1"`, "GET", "ev")
		expect(t, r, `"600"`, "GET", "counter")
	}
}

// TestReplication_ReattachWithinBacklogIsPartial checks that a replica whose
// link is killed reconnects with a partial resync while its offset is still
// in the backlog, and ends with the master's digest.
func TestReplication_ReattachWithinBacklogIsPartial(t *testing.T) {
	master, replica, maddr := replicationPair(t)
	attach(t, replica, maddr)
	master.DoS("SET", "a", "1")
	syncReplica(t, master)
	partial, full := statField(t, master, "sync_partial_ok"), statField(t, master, "sync_full")

	expect(t, master, ":1", "CLIENT", "KILL", "TYPE", "replica")
	master.DoS("SET", "b", "2")
	waitFor(t, "partial resync", func() bool {
		return statField(t, master, "sync_partial_ok") == partial+1 &&
			infoField(replica, "replication", "master_link_status") == "up"
	})
	syncReplica(t, master)
	if got := statField(t, master, "sync_full"); got != full {
		t.Errorf("sync_full = %d, want unchanged %d", got, full)
	}
	expect(t, replica, `"2"`, "GET", "b")
	sameDigest(t, master, replica)
}

// TestReplication_ReattachAfterBacklogIsFull checks that a replica whose
// offset has left a 16 KiB backlog by the time it reconnects gets a full
// resync, and ends with the master's digest.
func TestReplication_ReattachAfterBacklogIsFull(t *testing.T) {
	_, maddr := testutil.StartServer(t, nil)
	_, raddr := testutil.StartServer(t, nil)
	master, replica := testutil.MustDial(t, maddr), testutil.MustDial(t, raddr)
	expect(t, master, "+OK", "CONFIG", "SET", "repl-backlog-size", "16384")
	attach(t, replica, maddr)
	master.DoS("SET", "a", "1")
	syncReplica(t, master)
	partial, full := statField(t, master, "sync_partial_ok"), statField(t, master, "sync_full")

	// The replica's linkLoop waits 1 s before reconnecting, so 512 KiB written
	// now moves the 16 KiB window past the offset it will ask for.
	expect(t, master, ":1", "CLIENT", "KILL", "TYPE", "replica")
	chunk := strings.Repeat("x", 1024)
	for i := range 512 {
		master.DoS("SET", "big:"+itoa(i), chunk)
	}
	waitFor(t, "full resync", func() bool {
		return statField(t, master, "sync_full") == full+1 &&
			infoField(replica, "replication", "master_link_status") == "up"
	})
	syncReplica(t, master)
	if got := statField(t, master, "sync_partial_ok"); got != partial {
		t.Errorf("sync_partial_ok = %d, want unchanged %d", got, partial)
	}
	expect(t, replica, ":513", "DBSIZE")
	sameDigest(t, master, replica)
}

// TestReplication_BacklogTTLThenReattach checks that with repl-backlog-ttl 1
// the master frees its backlog and takes a new replication ID soon after its
// last replica leaves, and that a replica attaching afterwards still syncs.
func TestReplication_BacklogTTLThenReattach(t *testing.T) {
	_, maddr := testutil.StartServer(t, nil)
	_, raddr := testutil.StartServer(t, nil)
	master, replica := testutil.MustDial(t, maddr), testutil.MustDial(t, raddr)
	expect(t, master, "+OK", "CONFIG", "SET", "repl-backlog-ttl", "1")
	attach(t, replica, maddr)
	replid := infoField(master, "replication", "master_replid")
	expect(t, replica, "+OK", "REPLICAOF", "NO", "ONE")

	start := time.Now()
	waitFor(t, "backlog freed", func() bool {
		return infoField(master, "replication", "repl_backlog_active") == "0" &&
			infoField(master, "replication", "master_replid") != replid
	})
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("backlog freed after %v, want within 5 s", d)
	}

	expect(t, master, "+OK", "SET", "x", "1")
	attach(t, replica, maddr)
	syncReplica(t, master)
	expect(t, replica, `"1"`, "GET", "x")
}
