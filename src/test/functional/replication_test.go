// Functional scenario: replication. A replica started as a second in-process
// server follows a master for every data type, rejects writes, replicates key
// expiry, and resynchronises after having been detached.
package functional_test

import (
	"net"
	"strings"
	"testing"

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

func TestReplication_ExpiryPropagates(t *testing.T) {
	master, replica, maddr := replicationPair(t)
	attach(t, replica, maddr)
	master.DoS("SET", "short", "v", "PX", "100")
	master.DoS("SET", "keep", "v")
	syncReplica(t, master)
	waitFor(t, "short to vanish on replica", func() bool { return replica.DoS("EXISTS", "short") == ":0" })
	expect(t, replica, `"v"`, "GET", "keep")
}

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
