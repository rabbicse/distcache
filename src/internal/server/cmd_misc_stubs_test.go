// Integration tests for PFDEBUG, PFSELFTEST, ASKING, RESTORE-ASKING and
// TRIMSLOTS. Expected replies come from the Redis 8.4 source (hyperloglog.c,
// cluster.c, cluster_asm.c); a standalone server has cluster support off.

package server_test

import (
	"bufio"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

func TestMiscStubs_PFDebug(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S(":1", "PFADD", "h", "a", "b", "c"),
		testutil.S("+sparse", "PFDEBUG", "ENCODING", "h"),
		testutil.S(":1", "PFDEBUG", "TODENSE", "h"),
		testutil.S("+dense", "PFDEBUG", "encoding", "h"),
		testutil.S(":0", "PFDEBUG", "TODENSE", "h"),
		testutil.S(":3", "PFCOUNT", "h"),
		testutil.S("-ERR HLL encoding is not sparse", "PFDEBUG", "DECODE", "h"),
		testutil.S("-ERR The specified key does not exist", "PFDEBUG", "ENCODING", "nokey"),
		testutil.S("-ERR The specified key does not exist", "PFDEBUG", "BOGUS", "nokey"),
		testutil.S("-ERR Unknown PFDEBUG subcommand 'Bogus'", "PFDEBUG", "Bogus", "h"),
		testutil.S("+OK", "SET", "str", "x"),
		testutil.S("-WRONGTYPE Key is not a valid HyperLogLog string value.", "PFDEBUG", "ENCODING", "str"),
		testutil.S(":1", "RPUSH", "l", "x"),
		testutil.S(wrongType, "PFDEBUG", "ENCODING", "l"),
		testutil.S(arityErr("pfdebug"), "PFDEBUG", "ENCODING"),
		testutil.S("+disabled", "PFDEBUG", "SIMD", "ON"),
		testutil.S("-ERR Argument must be ON or OFF", "PFDEBUG", "SIMD", "maybe"),
	})
}

func TestMiscStubs_PFDebugDecodeAndGetReg(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	// An empty sparse HLL is a single XZERO covering all 16384 registers.
	if got := c.DoS("PFADD", "e"); got != ":1" {
		t.Fatalf("PFADD = %s", got)
	}
	if got := c.DoS("PFDEBUG", "DECODE", "e"); got != `"Z:16384"` {
		t.Fatalf("DECODE empty = %s", got)
	}
	// A single element yields zero runs around one value run.
	c.DoS("PFADD", "one", "x")
	dec := c.DoS("PFDEBUG", "DECODE", "one")
	if !strings.Contains(dec, "v:") || strings.HasSuffix(dec, ` "`) {
		t.Fatalf("DECODE one = %s", dec)
	}
	v, err := c.Do("PFDEBUG", "GETREG", "one")
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Elems) != 16384 {
		t.Fatalf("GETREG len = %d", len(v.Elems))
	}
	nonzero := 0
	for _, r := range v.Elems {
		if r.Int != 0 {
			nonzero++
		}
	}
	if nonzero != 1 {
		t.Fatalf("GETREG nonzero registers = %d, want 1", nonzero)
	}
	// GETREG converted the key to dense, like Redis.
	if got := c.DoS("PFDEBUG", "ENCODING", "one"); got != "+dense" {
		t.Fatalf("ENCODING after GETREG = %s", got)
	}
	if got := c.DoS("PFCOUNT", "one"); got != ":1" {
		t.Fatalf("PFCOUNT = %s", got)
	}
}

func TestMiscStubs_PFDebugInMultiAndLua(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S(":1", "PFADD", "h", "a"),
		testutil.S("+OK", "MULTI"),
		testutil.S("+QUEUED", "PFDEBUG", "TODENSE", "h"),
		testutil.S("+QUEUED", "PFDEBUG", "ENCODING", "h"),
		testutil.S("*[:1, +dense]", "EXEC"),
		testutil.S(`"dense"`, "EVAL", "return redis.call('PFDEBUG','ENCODING','h')['ok']", "0"),
	})
}

func TestMiscStubs_PFDebugPropagates(t *testing.T) {
	master, maddr := testutil.StartServer(t, nil)
	_ = master
	_, raddr := testutil.StartServer(t, nil)
	host, port, _ := strings.Cut(maddr, ":")
	r := testutil.MustDial(t, raddr)
	if got := r.DoS("REPLICAOF", host, port); got != "+OK" {
		t.Fatalf("REPLICAOF = %s", got)
	}
	waitFor(t, "replica link", func() bool {
		return strings.Contains(r.DoS("INFO", "replication"), "master_link_status:up")
	})
	m := testutil.MustDial(t, maddr)
	m.DoS("PFADD", "h", "a", "b")
	if got := m.DoS("PFDEBUG", "TODENSE", "h"); got != ":1" {
		t.Fatalf("TODENSE = %s", got)
	}
	m.DoS("WAIT", "1", "5000")
	waitFor(t, "replica dense", func() bool {
		// PFDEBUG is a write command, so a replica refuses it; STRLEN shows
		// the dense size (12304 bytes) instead.
		return r.DoS("STRLEN", "h") == ":12304"
	})
}

func TestMiscStubs_PFDebugPersistsInAOF(t *testing.T) {
	dir := t.TempDir()
	mutate := func(c *config.Config) { c.Dir = dir; c.AppendOnly.Store(true) }
	s, addr := testutil.StartServerOpts(t, testutil.Options{Mutate: mutate})
	c := testutil.MustDial(t, addr)
	c.DoS("PFADD", "h", "a")
	c.DoS("PFDEBUG", "TODENSE", "h")
	if err := s.Shutdown(false); err != nil {
		t.Fatal(err)
	}
	_, addr = testutil.StartServerOpts(t, testutil.Options{Mutate: mutate})
	c = testutil.MustDial(t, addr)
	if got := c.DoS("PFDEBUG", "ENCODING", "h"); got != "+dense" {
		t.Fatalf("after reload ENCODING = %s", got)
	}
}

// The full run is TestMiscStubs_PFSelfTestRuns, which -short skips; here only
// arity is checked.
func TestMiscStubs_PFSelfTestArity(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	testutil.RunScript(t, testutil.MustDial(t, addr), []testutil.Step{
		testutil.S(arityErr("pfselftest"), "PFSELFTEST", "x"),
	})
}

func TestMiscStubs_ClusterOnly(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S(errClusterDisabled, "ASKING"),
		testutil.S(arityErr("asking"), "ASKING", "x"),
		testutil.S(errClusterDisabled, "TRIMSLOTS", "RANGES", "1", "0", "10"),
		testutil.S(arityErr("trimslots"), "TRIMSLOTS", "RANGES", "1", "0"),
	})
}

func TestMiscStubs_RestoreAsking(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	c.DoS("SET", "k", "v")
	d, err := c.Do("DUMP", "k")
	if err != nil {
		t.Fatal(err)
	}
	payload := string(d.Str)
	c.DoS("DEL", "k")
	if got := c.DoS("RESTORE-ASKING", "k", "0", payload); got != "+OK" {
		t.Fatalf("RESTORE-ASKING = %s", got)
	}
	if got := c.DoS("GET", "k"); got != `"v"` {
		t.Fatalf("GET = %s", got)
	}
	testutil.RunScript(t, c, []testutil.Step{testutil.S("-BUSYKEY Target key name already exists.", "RESTORE-ASKING", "k", "0", payload)})
	if got := c.DoS("RESTORE-ASKING", "k", "0", payload, "REPLACE"); got != "+OK" {
		t.Fatalf("REPLACE = %s", got)
	}
	if got := c.DoS("RESTORE-ASKING", "k", "0"); !strings.HasPrefix(got, "-ERR wrong number of arguments") {
		t.Fatalf("arity = %s", got)
	}
}

// TestMiscStubs_PFSelfTestRuns runs the whole self test (10 million adds). It
// reads the reply from a raw connection because the shared test client gives
// up after 20 seconds, which -race can exceed.
func TestMiscStubs_PFSelfTestRuns(t *testing.T) {
	if testing.Short() {
		t.Skip("adds 10 million elements")
	}
	_, addr := testutil.StartServer(t, nil)
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Minute))
	if _, err := conn.Write([]byte("*1\r\n$10\r\nPFSELFTEST\r\n")); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil || line != "+OK\r\n" {
		t.Fatalf("PFSELFTEST = %q, %v", line, err)
	}
}

// TestMiscStubs_PFDebugKeepsTTL checks the in-place conversions leave the
// key's expiry alone.
func TestMiscStubs_PFDebugKeepsTTL(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	for _, sub := range []string{"TODENSE", "GETREG"} {
		key := "ttl-" + sub
		c.DoS("PFADD", key, "a", "b")
		c.DoS("EXPIRE", key, "1000")
		if v, err := c.Do("PFDEBUG", sub, key); err != nil || v.Type == '-' {
			t.Fatalf("%s: %v %v", sub, v, err)
		}
		if got := c.DoS("PFDEBUG", "ENCODING", key); got != "+dense" {
			t.Fatalf("%s: ENCODING = %s", sub, got)
		}
		ttl, err := c.Do("TTL", key)
		if err != nil || ttl.Int < 900 || ttl.Int > 1000 {
			t.Fatalf("%s: TTL = %d (%v), want about 1000", sub, ttl.Int, err)
		}
	}
}

// TestMiscStubs_PFDebugGetRegPropagates checks GETREG's in-place conversion
// reaches a replica.
func TestMiscStubs_PFDebugGetRegPropagates(t *testing.T) {
	_, maddr := testutil.StartServer(t, nil)
	_, raddr := testutil.StartServer(t, nil)
	host, port, _ := strings.Cut(maddr, ":")
	r := testutil.MustDial(t, raddr)
	if got := r.DoS("REPLICAOF", host, port); got != "+OK" {
		t.Fatalf("REPLICAOF = %s", got)
	}
	waitFor(t, "replica link", func() bool {
		return strings.Contains(r.DoS("INFO", "replication"), "master_link_status:up")
	})
	m := testutil.MustDial(t, maddr)
	m.DoS("PFADD", "h", "a", "b")
	if v, err := m.Do("PFDEBUG", "GETREG", "h"); err != nil || len(v.Elems) != 16384 {
		t.Fatalf("GETREG: %v", err)
	}
	m.DoS("WAIT", "1", "5000")
	waitFor(t, "replica dense", func() bool { return r.DoS("STRLEN", "h") == ":12304" })
}

// TestMiscStubs_RestoreAskingGroupAndEvent checks that RESTORE-ASKING is in
// Redis's "server" group and fires the "restore" event, as restoreCommand
// does for both commands.
func TestMiscStubs_RestoreAskingGroupAndEvent(t *testing.T) {
	s, _ := testutil.StartServer(t, nil)
	w, sub := s.NewSession(), s.NewSession()
	t.Cleanup(w.Close)
	t.Cleanup(sub.Close)
	if got := sessionDo(t, w, "COMMAND", "DOCS", "restore-asking"); !strings.Contains(got, `"group", "server"`) {
		t.Fatalf("COMMAND DOCS restore-asking: %s", got)
	}
	expectReply(t, w, "+OK", "SET", "k", "v")
	d, err := w.Exec("DUMP", "k")
	if err != nil {
		t.Fatal(err)
	}
	expectReply(t, w, ":1", "DEL", "k")
	expectReply(t, w, "+OK", "CONFIG", "SET", "notify-keyspace-events", "Eg")
	expectReply(t, sub, `*["psubscribe", "__keyevent@0__:*", :1]`, "PSUBSCRIBE", "__keyevent@0__:*")
	expectReply(t, w, "+OK", "RESTORE-ASKING", "k", "0", string(d.Str))
	if got, want := sessionPush(t, sub), `*["pmessage", "__keyevent@0__:*", "__keyevent@0__:restore", "k"]`; got != want {
		t.Fatalf("RESTORE-ASKING event: got %s want %s", got, want)
	}
}
