// Replica differential tests for the write commands added by the
// missing-commands work: each runs against a master with a replica attached
// and then requires the replica's dataset to be identical, expiry times
// included. The replica's clock runs an hour ahead, so a command that reached
// it with a relative expiry (or a relative ID or time) instead of the
// master's absolute one shows up as a difference.
package server_test

import (
	"net"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// replicaSkew is how far a differential replica's clock runs ahead of its
// master's. Every TTL used here must be well above it, or the replica would
// report the key as expired.
const replicaSkew = time.Hour

// diffNode is a master with an attached replica.
type diffNode struct {
	addr string
	m, r *testutil.Client
}

// startSkewedReplica starts a replica of the master at addr whose clock runs
// replicaSkew ahead, and waits for the link.
func startSkewedReplica(t *testing.T, addr string) *testutil.Client {
	t.Helper()
	_, raddr := testutil.StartServerOpts(t, testutil.Options{
		Clock: func() time.Time { return time.Now().Add(replicaSkew) },
	})
	r := testutil.MustDial(t, raddr)
	replicaOf(t, r, addr)
	waitInfoField(t, r, "replication", "master_link_status:up")
	return r
}

// startDiffNode starts a master and a skewed replica of it.
func startDiffNode(t *testing.T) diffNode {
	t.Helper()
	_, addr := testutil.StartServer(t, nil)
	n := diffNode{addr: addr, m: testutil.MustDial(t, addr)}
	n.r = startSkewedReplica(t, addr)
	return n
}

// do runs commands on c, one per line split at spaces ("" is an empty
// argument), and fails on any error reply.
func do(t *testing.T, c *testutil.Client, text string) {
	t.Helper()
	for _, line := range strings.Split(text, "\n") {
		f := strings.Fields(line)
		if len(f) == 0 || strings.HasPrefix(f[0], "#") {
			continue
		}
		for i := range f {
			if f[i] == `""` {
				f[i] = ""
			}
		}
		mustOK(t, c, f...)
	}
}

// synced waits until the replica has acknowledged everything the master
// client wrote.
func (n diffNode) synced(t *testing.T) {
	t.Helper()
	if got := n.m.DoS("WAIT", "1", "10000"); got != ":1" {
		t.Fatalf("WAIT 1: %s", got)
	}
}

// bloomState renders a Bloom filter completely: its parameters and every
// byte SCANDUMP returns.
func bloomState(t *testing.T, c *testutil.Client, key string) string {
	t.Helper()
	out := c.DoS("BF.INFO", key) + c.DoS("BF.DEBUG", key)
	it := "0"
	for {
		v, err := c.Do("BF.SCANDUMP", key, it)
		if err != nil || len(v.Elems) != 2 {
			t.Fatalf("BF.SCANDUMP %s %s: %v %s", key, it, err, testutil.Render(v, false))
		}
		if v.Elems[0].Int == 0 {
			return out
		}
		it = strconv.FormatInt(v.Elems[0].Int, 10)
		out += " " + testutil.Render(v, false)
	}
}

// consumerClocks masks the two consumer fields each node keeps by its own
// clock; Redis does not replicate them either.
var consumerClocks = replaceAll(`("(?:seen|active)-time", ):-?\d+`, `${1}:T`)

// fullDataset returns every key of database db on c with its type, absolute
// expiry time and complete value.
func fullDataset(t *testing.T, c *testutil.Client, db int) map[string]string {
	t.Helper()
	mustOK(t, c, "SELECT", strconv.Itoa(db))
	defer mustOK(t, c, "SELECT", "0")
	v, err := c.Do("KEYS", "*")
	if err != nil || v.Type != '*' {
		t.Fatalf("KEYS: %v %s", err, testutil.Render(v, false))
	}
	out := make(map[string]string, len(v.Elems))
	for _, el := range v.Elems {
		k := string(el.Str)
		typ := c.DoS("TYPE", k)
		var val string
		switch typ {
		case "+string":
			val = c.DoS("GET", k)
		case "+list":
			val = c.DoS("LRANGE", k, "0", "-1")
		case "+stream":
			val = consumerClocks(c.DoS("XINFO", "STREAM", k, "FULL", "COUNT", "0"))
		case "+MBbloom--":
			val = bloomState(t, c, k)
		default:
			t.Fatalf("key %q: no comparison for type %s", k, typ)
		}
		if strings.HasPrefix(val, "-") {
			t.Fatalf("key %q: %s", k, val)
		}
		out[k] = typ + " expires " + c.DoS("PEXPIRETIME", k) + " " + val
	}
	return out
}

// firstDifference returns the index of the first byte at which a and b
// differ.
func firstDifference(a, b string) int {
	i := 0
	for i < len(a) && i < len(b) && a[i] == b[i] {
		i++
	}
	return i
}

// sameDataset fails unless want and got hold the same keys and values in
// each of dbs.
func sameDataset(t *testing.T, what string, want, got *testutil.Client, dbs ...int) {
	t.Helper()
	for _, db := range dbs {
		w, g := fullDataset(t, want, db), fullDataset(t, got, db)
		for k, v := range w {
			if g[k] != v {
				at := max(firstDifference(v, g[k])-200, 0)
				t.Errorf("%s, db %d key %q, from byte %d:\n  master  %.600s\n  replica %.600s", what, db, k, at,
					v[at:], g[k][min(at, len(g[k])):])
			}
		}
		for k := range g {
			if _, ok := w[k]; !ok {
				t.Errorf("%s, db %d key %q only on the replica: %.200s", what, db, k, g[k])
			}
		}
	}
}

// check requires the attached replica, which followed the command stream,
// and a new one, which gets a full sync, to hold the master's dataset.
func (n diffNode) check(t *testing.T, dbs ...int) {
	t.Helper()
	n.synced(t)
	sameDataset(t, "replica following the stream", n.m, n.r, dbs...)
	late := startSkewedReplica(t, n.addr)
	sameDataset(t, "replica after a full sync", n.m, late, dbs...)
}

// wantKeys fails unless database 0 of c holds exactly keys, so that a
// comparison of two datasets cannot pass because the workload did nothing.
func wantKeys(t *testing.T, c *testutil.Client, keys ...string) {
	t.Helper()
	v, err := c.Do("KEYS", "*")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, el := range v.Elems {
		got = append(got, string(el.Str))
	}
	slices.Sort(got)
	slices.Sort(keys)
	if !slices.Equal(got, keys) {
		t.Fatalf("master keys %v, want %v", got, keys)
	}
}

// TestReplicaDiffStrings84 covers SET with IFEQ, IFNE, IFDEQ and IFDNE,
// MSETEX with every expiry form, and DELEX, also inside MULTI and a script.
func TestReplicaDiffStrings84(t *testing.T) {
	n := startDiffNode(t)
	// 38e23bf5a2a77616 is the digest of "Hello".
	do(t, n.m, `
		SET ifeq-ex Hello
		SET ifeq-ex v IFEQ Hello EX 100000
		SET ifeq-px a
		SET ifeq-px b IFEQ a PX 100000000
		SET ifne-new v IFNE x EX 100000
		SET ifne-old a
		SET ifne-old b IFNE x PX 100000000 GET
		SET ifdeq Hello
		SET ifdeq v IFDEQ 38e23bf5a2a77616 EX 100000
		SET ifdne Hello
		SET ifdne v IFDNE 0000000000000000 EX 100000 GET
		SET ifdne-new v IFDNE 38e23bf5a2a77616
		SET exat a
		SET exat b IFEQ a EXAT 4102444800
		SET pxat a
		SET pxat b IFEQ a PXAT 4102444800123
		SET keepttl a EX 100000
		SET keepttl b IFEQ a KEEPTTL
		SET dropttl a EX 100000
		SET dropttl b IFEQ a
		SET failed a EX 100000
		SET failed b IFEQ zzz EX 200000
		SET failed b IFNE a PX 5000000
		SET failed b IFDEQ 0000000000000000
		SET absent v IFEQ a EX 100000
		SET past a
		SET past b IFEQ a EXAT 1

		MSETEX 3 m1 1 m2 2 m3 3 EX 100000
		MSETEX 2 mp1 1 mp2 2 PX 100000000
		MSETEX 1 mexat v EXAT 4102444800
		MSETEX 1 mpxat v PXAT 4102444800123
		MSETEX 1 mplain v
		MSETEX 1 m2 kept KEEPTTL
		MSETEX 1 m3 cleared
		MSETEX 2 m1 9 mnew 9 NX
		MSETEX 2 nx1 1 nx2 2 NX EX 100000
		MSETEX 2 nx1 3 nx2 4 XX PX 200000000
		MSETEX 2 nx1 5 nothere 6 XX EX 100000
		MSETEX 2 gone1 v gone2 v EXAT 1
		MSETEX 2 dup 1 dup 2 EX 100000

		SET del-eq d
		DELEX del-eq IFEQ d
		SET del-ne d
		DELEX del-ne IFNE x
		SET del-deq Hello
		DELEX del-deq IFDEQ 38e23bf5a2a77616
		SET del-dne Hello
		DELEX del-dne IFDNE 0000000000000000
		SET del-plain d
		DELEX del-plain
		RPUSH del-list a
		DELEX del-list
		SET del-kept d EX 100000
		DELEX del-kept IFEQ nope

		SELECT 3
		MSETEX 2 other1 1 other2 2 EX 100000
		SET other1 3 IFEQ 1 KEEPTTL
		DELEX other2 IFEQ 2
		SELECT 0

		MULTI
		SET tx a EX 100000
		SET tx b IFEQ a PX 300000000
		MSETEX 2 tx1 1 tx2 2 EX 100000
		DELEX tx2 IFEQ 2
		SET tx3 v IFNE x EX 100000
		EXEC
	`)
	mustOK(t, n.m, "EVAL", `redis.call('SET', KEYS[1], 'a', 'EX', 100000)
		redis.call('SET', KEYS[1], 'b', 'IFEQ', 'a', 'EX', 200000)
		redis.call('MSETEX', 2, KEYS[2], 'p', KEYS[3], 'q', 'PX', 100000000)
		redis.call('DELEX', KEYS[3], 'IFEQ', 'q')
		return 1`, "3", "lua1", "lua2", "lua3")
	wantKeys(t, n.m, "ifeq-ex", "ifeq-px", "ifne-new", "ifne-old", "ifdeq", "ifdne", "ifdne-new", "exat", "pxat",
		"keepttl", "dropttl", "failed", "m1", "m2", "m3", "mp1", "mp2", "mexat", "mpxat", "mplain", "nx1", "nx2", "dup",
		"del-kept", "tx", "tx1", "tx3", "lua1", "lua2")
	n.check(t, 0, 3)
}

// TestReplicaDiffStreams82 covers XDELEX, XACKDEL, the trim strategies of
// XADD and XTRIM, and XREADGROUP CLAIM, comparing the entries, the groups and
// the pending entries with their delivery times and counts.
func TestReplicaDiffStreams82(t *testing.T) {
	n := startDiffNode(t)
	for _, k := range []string{"del", "ack", "trim", "claim", "tx"} {
		for i := 1; i <= 12; i++ {
			mustOK(t, n.m, "XADD", k, strconv.Itoa(i)+"-0", "f", strconv.Itoa(i))
		}
		do(t, n.m, `
			XGROUP CREATE `+k+` g1 0
			XGROUP CREATE `+k+` g2 0
			XREADGROUP GROUP g1 alice COUNT 8 STREAMS `+k+` >
			XREADGROUP GROUP g2 bob COUNT 5 STREAMS `+k+` >
		`)
	}
	do(t, n.m, `
		XDELEX del IDS 2 1-0 99-0
		XDELEX del KEEPREF IDS 1 2-0
		XDELEX del DELREF IDS 2 3-0 11-0
		XACK del g1 4-0
		XACK del g2 4-0
		XDELEX del ACKED IDS 3 4-0 5-0 12-0

		XACKDEL ack g1 IDS 2 1-0 99-0
		XACKDEL ack g1 KEEPREF IDS 1 2-0
		XACKDEL ack g1 DELREF IDS 1 3-0
		XACKDEL ack g1 ACKED IDS 2 4-0 5-0
		XACKDEL ack g2 ACKED IDS 2 4-0 5-0
		XACKDEL ack g2 ACKED IDS 1 12-0

		XACK trim g1 1-0 2-0 3-0
		XACK trim g2 1-0 2-0
		XTRIM trim MAXLEN 0 ACKED
		XTRIM trim MAXLEN 9 DELREF
		XTRIM trim MINID 6-0 KEEPREF
		XADD trim ACKED MAXLEN 2 13-0 f 13
		XADD trim DELREF MINID 9-0 14-0 f 14
		XADD trim KEEPREF MAXLEN = 3 15-0 f 15
		XADD trim MAXLEN ~ 1 DELREF 16-0 f 16

		MULTI
		XACKDEL tx g1 IDS 1 1-0
		XDELEX tx DELREF IDS 1 2-0
		XADD tx ACKED MAXLEN 4 * f auto
		XTRIM tx MAXLEN 6 DELREF
		EXEC
	`)
	// Automatic IDs come from the master's clock, and an approximate trim
	// must remove the same entries on both sides.
	for i := range 350 {
		mustOK(t, n.m, "XADD", "auto", "MAXLEN", "~", "100", "*", "f", strconv.Itoa(i))
	}
	mustOK(t, n.m, "XADD", "auto", "ACKED", "MAXLEN", "~", "50", "*", "f", "last")
	mustOK(t, n.m, "XTRIM", "auto", "MAXLEN", "~", "10")
	mustOK(t, n.m, "EVAL", `redis.call('XACKDEL', KEYS[1], 'g1', 'IDS', 1, '6-0')
		redis.call('XADD', KEYS[1], 'DELREF', 'MAXLEN', 5, '*', 'f', 'lua')
		return redis.call('XDELEX', KEYS[1], 'ACKED', 'IDS', 1, '7-0')`, "1", "tx")

	// CLAIM moves idle entries to the reading consumer, with and without
	// NOACK. A new consumer whose read delivers nothing is deliberately not
	// tried: as in Redis, only a NOACK read propagates the creation of a
	// consumer by itself, so such a consumer stays on the master.
	time.Sleep(60 * time.Millisecond)
	do(t, n.m, `
		XREADGROUP GROUP g1 carol COUNT 3 CLAIM 50 STREAMS claim >
		XREADGROUP GROUP g1 dave CLAIM 50 STREAMS claim >
		XREADGROUP GROUP g2 erin NOACK CLAIM 50 STREAMS claim >
		XREADGROUP GROUP g2 bob CLAIM 50 STREAMS claim 0
		XREADGROUP GROUP g2 bob CLAIM 600000 STREAMS claim >
		XACKDEL claim g1 ACKED IDS 1 1-0
	`)
	// A blocked reader woken by an entry becoming claimable.
	do(t, n.m, `
		XADD wake 1-0 f 1
		XGROUP CREATE wake g 0
		XREADGROUP GROUP g first STREAMS wake >
		XREADGROUP GROUP g second BLOCK 5000 CLAIM 100 STREAMS wake >
	`)
	wantKeys(t, n.m, "del", "ack", "trim", "claim", "tx", "auto", "wake")
	if got := n.m.DoS("XPENDING", "wake", "g"); !strings.Contains(got, `"second"`) {
		t.Fatalf("the blocked reader claimed nothing: %s", got)
	}
	n.check(t, 0)
}

// TestReplicaDiffBloom covers every BF.* write, including a partially
// applied BF.INSERT, filters created with non-default parameters, LOADCHUNK
// and expiry set by the generic commands.
func TestReplicaDiffBloom(t *testing.T) {
	n := startDiffNode(t)
	do(t, n.m, `
		BF.ADD add a
		BF.ADD add a
		BF.MADD add b c d
		BF.RESERVE reserved 0.001 20 EXPANSION 4
		BF.RESERVE fixed 0.01 3 NONSCALING
		BF.MADD fixed a b c
		BF.INSERT insert CAPACITY 5 ERROR 0.001 EXPANSION 1 ITEMS a b c
		BF.INSERT insert ITEMS d e f g h
		BF.INSERT partial CAPACITY 3 NONSCALING ITEMS a b c d e
		CONFIG SET notify-keyspace-events KEA
	`)
	n.m.DoS("BF.ADD", "fixed", "overflow") // an error: the filter is full
	if got := n.m.DoS("BF.INSERT", "missing", "NOCREATE", "ITEMS", "a"); !strings.HasPrefix(got, "-") {
		t.Fatalf("BF.INSERT NOCREATE: %s", got)
	}
	mustOK(t, n.m, bfArgs(300, "BF.MADD", "grown")...)
	mustOK(t, n.m, bfArgs(100, "BF.MADD", "reserved")...)
	// Copy a filter chunk by chunk.
	it := "0"
	for {
		v, err := n.m.Do("BF.SCANDUMP", "grown", it)
		if err != nil || len(v.Elems) != 2 {
			t.Fatalf("SCANDUMP: %v %s", err, testutil.Render(v, false))
		}
		if v.Elems[0].Int == 0 {
			break
		}
		it = strconv.FormatInt(v.Elems[0].Int, 10)
		mustOK(t, n.m, "BF.LOADCHUNK", "loaded", it, string(v.Elems[1].Str))
	}
	dump, err := n.m.Do("DUMP", "grown")
	if err != nil {
		t.Fatal(err)
	}
	mustOK(t, n.m, "RESTORE", "restored", "100000000", string(dump.Str))
	mustOK(t, n.m, "RESTORE", "restored-abs", "4102444800123", string(dump.Str), "ABSTTL")
	do(t, n.m, `
		EXPIRE add 100000
		BF.ADD add after-expire
		PEXPIRE reserved 100000000
		COPY grown copied
		BF.ADD copied only-in-copy
		COPY add renamed-from
		RENAME renamed-from renamed
		MULTI
		BF.ADD tx a
		BF.MADD tx b c
		BF.INSERT tx ITEMS d
		EXPIRE tx 100000
		EXEC
	`)
	mustOK(t, n.m, "EVAL", "redis.call('BF.RESERVE', KEYS[1], '0.01', '10') return redis.call('BF.MADD', KEYS[1], 'x', 'y')", "1", "lua")
	wantKeys(t, n.m, "add", "reserved", "fixed", "insert", "partial", "grown", "loaded", "restored", "restored-abs",
		"copied", "renamed", "tx", "lua")
	n.check(t, 0)
}

// TestReplicaDiffMigrate covers both ends of MIGRATE: the source's replica
// must lose exactly the moved keys, and the target's replica must gain them
// with the target's expiry times although MIGRATE sends relative TTLs.
func TestReplicaDiffMigrate(t *testing.T) {
	src, dst := startDiffNode(t), startDiffNode(t)
	host, port, err := net.SplitHostPort(dst.addr)
	if err != nil {
		t.Fatal(err)
	}
	do(t, src.m, `
		SET plain v
		SET ttl v PX 100000000
		SET abs v PXAT 4102444800123
		RPUSH list a b c
		XADD stream 1-0 f v
		XGROUP CREATE stream g 0
		XREADGROUP GROUP g c STREAMS stream >
		BF.MADD bloom a b c
		EXPIRE bloom 100000
		SET copied v EX 100000
		SET stays v
		SET replaced new EX 100000
		SET busy source
		MSET multi1 1 multi2 2 multi3 3
		SET intx v EX 100000
		SET inlua v EX 100000
	`)
	do(t, dst.m, `
		SET replaced old
		SET busy target
	`)
	migrate := func(args ...string) {
		t.Helper()
		mustOK(t, src.m, append([]string{"MIGRATE", host, port}, args...)...)
	}
	for _, k := range []string{"plain", "ttl", "abs", "list", "stream", "bloom"} {
		migrate(k, "0", "5000")
	}
	migrate("copied", "0", "5000", "COPY")
	migrate("replaced", "0", "5000", "REPLACE")
	// The target refuses busy; the keys around it still move.
	if got := src.m.DoS("MIGRATE", host, port, "", "0", "5000", "KEYS", "multi1", "busy", "multi2"); !strings.Contains(got, "BUSYKEY") {
		t.Fatalf("MIGRATE with a busy key: %s", got)
	}
	migrate("multi3", "2", "5000")
	mustOK(t, src.m, "MULTI")
	migrate("intx", "0", "5000")
	mustOK(t, src.m, "EXEC")
	mustOK(t, src.m, "EVAL", "return redis.call('MIGRATE', ARGV[1], ARGV[2], KEYS[1], '0', '5000')", "1", "inlua", host, port)

	wantKeys(t, src.m, "copied", "stays", "busy")
	wantKeys(t, dst.m, "plain", "ttl", "abs", "list", "stream", "bloom", "copied", "replaced", "busy",
		"multi1", "multi2", "intx", "inlua")
	src.check(t, 0, 2)
	// dst.m wrote nothing of its own since MIGRATE, so WAIT on it would not
	// cover the restored keys; a write of its own makes it do so.
	mustOK(t, dst.m, "SET", "marker", "1")
	dst.check(t, 0, 2)
}

// TestReplicaDiffRestoreAndPFDebug covers RESTORE-ASKING with a relative
// TTL and the PFDEBUG subcommands that rewrite a HyperLogLog.
func TestReplicaDiffRestoreAndPFDebug(t *testing.T) {
	n := startDiffNode(t)
	do(t, n.m, `
		SET src v
		PFADD getreg a b c
		PFADD todense a b c
		EXPIRE todense 100000
		PFADD untouched a
		PFDEBUG GETREG getreg
		PFDEBUG TODENSE todense
		PFDEBUG DECODE untouched
		PFDEBUG ENCODING untouched
	`)
	dump, err := n.m.Do("DUMP", "src")
	if err != nil {
		t.Fatal(err)
	}
	payload := string(dump.Str)
	mustOK(t, n.m, "RESTORE-ASKING", "asked", "100000000", payload)
	mustOK(t, n.m, "RESTORE-ASKING", "asked-abs", "4102444800123", payload, "ABSTTL")
	mustOK(t, n.m, "RESTORE-ASKING", "src", "200000000", payload, "REPLACE")
	wantKeys(t, n.m, "src", "getreg", "todense", "untouched", "asked", "asked-abs")
	if got := n.m.DoS("PFDEBUG", "ENCODING", "getreg"); got != "+dense" {
		t.Fatalf("PFDEBUG GETREG left the HLL %s", got)
	}
	n.check(t, 0)
}

// TestReplicaDiffScriptDebug checks that the writes of a SCRIPT DEBUG SYNC
// session reach the replica, expiry made absolute, and that those of a
// rolled-back YES session do not.
func TestReplicaDiffScriptDebug(t *testing.T) {
	n := startDiffNode(t)
	do(t, n.m, `
		SET before v
		SET victim v EX 100000
	`)
	const script = `redis.call('set', KEYS[1], 'v', 'EX', 100000)
redis.call('msetex', 1, KEYS[2], 'w', 'PX', 100000000)
redis.call('delex', KEYS[3])
return 1`
	for _, s := range []struct{ mode, prefix, victim string }{
		{"YES", "rolledback", "victim"},
		{"SYNC", "kept", "before"},
	} {
		c := testutil.MustDial(t, n.addr)
		ldbStart(t, c, s.mode, script, "3", s.prefix+"1", s.prefix+"2", s.victim)
		if _, reply := ldbFinish(t, c); reply != ":1" {
			t.Fatalf("%s session: script replied %s", s.mode, reply)
		}
	}
	// A write after the sessions, for WAIT to cover.
	waitFor(t, "the debugging sessions to end", func() bool { return n.m.DoS("SET", "after", "v") == "+OK" })
	wantKeys(t, n.m, "victim", "kept1", "kept2", "after")
	n.check(t, 0)
}

// TestReplicaDiffNothingPropagated checks that the new commands that change
// no data (reads, refused conditions, no-op deletions, ACL, client tracking,
// argument errors) add nothing to the replication stream.
func TestReplicaDiffNothingPropagated(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	rec := recordStream(t, addr)
	do(t, c, `
		SET k Hello
		XADD s 1-0 f v
		XGROUP CREATE s g 0
		XADD s2 1-0 f v
		XGROUP CREATE s2 g 0
		BF.ADD bf a
		PFADD h a
		PFDEBUG TODENSE h
	`)
	start := infoInt(t, c, "replication", "master_repl_offset")
	rec.ReadTo(t, start)

	do(t, c, `
		DIGEST k
		SET k x IFEQ nope
		SET k x IFNE Hello
		SET k x IFDEQ 0000000000000000
		SET k x IFDNE 38e23bf5a2a77616 GET
		SET nokey x IFEQ a
		DELEX k IFEQ nope
		DELEX nokey
		MSETEX 1 k x NX
		MSETEX 1 nokey x XX
		XDELEX s IDS 1 9-0
		XDELEX s ACKED IDS 1 1-0
		XDELEX nokey IDS 1 1-0
		XACKDEL s g IDS 1 1-0
		XACKDEL s nogroup IDS 1 1-0
		XTRIM s MAXLEN 0 ACKED
		XTRIM s MAXLEN ~ 100 DELREF
		BF.EXISTS bf a
		BF.MEXISTS bf a b
		BF.INFO bf
		BF.CARD bf
		BF.SCANDUMP bf 0
		PFDEBUG TODENSE h
		PFDEBUG ENCODING h
		MIGRATE 127.0.0.1 1 nokey 0 100
		ACL SETUSER cmpu on >pw +get
		ACL GETUSER cmpu
		ACL DRYRUN cmpu GET k
		ACL LOG RESET
		ACL DELUSER cmpu
		CLIENT TRACKING ON
		CLIENT TRACKINGINFO
		CLIENT GETREDIR
		CLIENT TRACKING OFF
		SCRIPT DEBUG NO
	`)
	// Errors, which do must not see.
	for _, cmd := range [][]string{
		{"FAILOVER", "ABORT"},
		{"MSETEX", "0", "a", "b"},
		{"ASKING"},
		{"BF.RESERVE", "bf", "0.01", "10"},
		{"BF.INSERT", "nokey", "NOCREATE", "ITEMS", "a"},
		{"MIGRATE", "127.0.0.1", "1", "k", "0", "100"},
	} {
		if got := c.DoS(cmd...); !strings.HasPrefix(got, "-") {
			t.Fatalf("%v: got %s, want an error", cmd, got)
		}
	}
	end := infoInt(t, c, "replication", "master_repl_offset")
	for _, f := range dropPings(splitFrames(t, rec.ReadTo(t, end))) {
		t.Errorf("propagated: %s", frameArgs(t, f))
	}
}
