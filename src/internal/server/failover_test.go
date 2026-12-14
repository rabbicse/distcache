// Tests of FAILOVER against in-process servers, with scripted fake replicas
// and a fake failover target where the test must control acknowledgements or
// the target's answer.
package server_test

import (
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/resp"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// foInfo returns field of INFO replication from c, or "" when it has none.
func foInfo(t *testing.T, c *testutil.Client, field string) string {
	t.Helper()
	v, err := c.Do("INFO", "replication")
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

// foEventually polls cond for up to 10 s.
func foEventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// foFreePort returns a TCP port that is free now.
func foFreePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	return l.Addr().(*net.TCPAddr).Port
}

// foPair starts a master and a real replica that announces a known port and
// waits until it is online. It returns both clients and the replica's port.
func foPair(t *testing.T) (m, r *testutil.Client, rport string) {
	t.Helper()
	port := foFreePort(t)
	mp := foFreePort(t) // both announce a real port, so either can be a target
	_, maddr := testutil.StartServer(t, func(c *config.Config) { c.Port = mp })
	_, raddr := testutil.StartServer(t, func(c *config.Config) { c.Port = port })
	m, r = testutil.MustDial(t, maddr), testutil.MustDial(t, raddr)
	host, mport, _ := net.SplitHostPort(maddr)
	if got := r.DoS("REPLICAOF", host, mport); got != "+OK" {
		t.Fatalf("REPLICAOF: %s", got)
	}
	foEventually(t, "replica online", func() bool {
		return strings.Contains(foInfo(t, m, "slave0"), "state=online")
	})
	return m, r, strconv.Itoa(port)
}

// foFakeReplica attaches a scripted replica on port to the master at maddr,
// completes the full sync and returns its connection. It never acknowledges
// unless the test sends REPLCONF ACK.
func foFakeReplica(t *testing.T, maddr, port string) (*testutil.Client, int64) {
	t.Helper()
	f := testutil.MustDial(t, maddr)
	if got := f.DoS("REPLCONF", "listening-port", port); got != "+OK" {
		t.Fatalf("REPLCONF listening-port: %s", got)
	}
	if err := f.Send("PSYNC", "?", "-1"); err != nil {
		t.Fatal(err)
	}
	v, err := f.Read()
	if err != nil || !strings.HasPrefix(string(v.Str), "FULLRESYNC") {
		t.Fatalf("PSYNC reply: %v %v", v, err)
	}
	off, _ := strconv.ParseInt(strings.Fields(string(v.Str))[2], 10, 64)
	if _, err := f.ReadSnapshot(); err != nil {
		t.Fatal(err)
	}
	m := testutil.MustDial(t, maddr)
	foEventually(t, "fake replica online", func() bool {
		return strings.Contains(foInfo(t, m, "slave0"), "state=online")
	})
	_ = m.Close()
	return f, off
}

// foTarget is a listener that plays a failover target: it answers the
// handshake and hands every PSYNC to the test.
type foTarget struct {
	port  string
	psync chan []string // PSYNC arguments as received
	reply chan string   // the line to answer with
	mu    sync.Mutex
	conns []net.Conn
}

// foNewTarget starts a fake target.
func foNewTarget(t *testing.T) *foTarget {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ft := &foTarget{port: strconv.Itoa(l.Addr().(*net.TCPAddr).Port), psync: make(chan []string, 8), reply: make(chan string, 8)}
	t.Cleanup(func() {
		_ = l.Close()
		ft.mu.Lock()
		for _, c := range ft.conns {
			_ = c.Close()
		}
		ft.mu.Unlock()
	})
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			ft.mu.Lock()
			ft.conns = append(ft.conns, conn)
			ft.mu.Unlock()
			go func() {
				rd := resp.NewReader(conn, 4096)
				for {
					args, err := rd.ReadCommand()
					if err != nil {
						return
					}
					switch strings.ToUpper(string(args[0])) {
					case "PING":
						_, _ = conn.Write([]byte("+PONG\r\n"))
					case "PSYNC":
						var a []string
						for _, b := range args {
							a = append(a, string(b))
						}
						ft.psync <- a
						_, _ = conn.Write([]byte(<-ft.reply + "\r\n"))
					default:
						_, _ = conn.Write([]byte("+OK\r\n"))
					}
				}
			}()
		}
	}()
	return ft
}

func TestFailover_Errors(t *testing.T) {
	_, maddr := testutil.StartServer(t, nil)
	m := testutil.MustDial(t, maddr)
	testutil.RecordCommands(t)("failover")
	for _, tc := range []struct {
		want string
		args []string
	}{
		{"-ERR No failover in progress.", []string{"FAILOVER", "ABORT"}},
		{"-ERR FAILOVER requires connected replicas.", []string{"FAILOVER"}},
		{"-ERR syntax error", []string{"FAILOVER", "bogus"}},
		{"-ERR syntax error", []string{"FAILOVER", "ABORT", "x"}},
		{"-ERR syntax error", []string{"FAILOVER", "TO", "h"}},
		{"-ERR syntax error", []string{"FAILOVER", "TIMEOUT"}},
		{"-ERR syntax error", []string{"FAILOVER", "FORCE", "FORCE"}},
		{"-ERR syntax error", []string{"FAILOVER", "TIMEOUT", "5", "TIMEOUT", "6"}},
		{"-ERR syntax error", []string{"FAILOVER", "TO", "h", "1", "TO", "h", "2"}},
		{"-ERR value is not an integer or out of range", []string{"FAILOVER", "TIMEOUT", "abc"}},
		{"-ERR value is not an integer or out of range", []string{"FAILOVER", "TO", "h", "p"}},
		{"-ERR FAILOVER timeout must be greater than 0", []string{"FAILOVER", "TIMEOUT", "0"}},
		{"-ERR FAILOVER timeout must be greater than 0", []string{"FAILOVER", "TIMEOUT", "-5"}},
		{"-ERR PSYNC FAILOVER can't be sent to a master.", []string{"PSYNC", "abc", "1", "FAILOVER"}},
	} {
		if got := m.DoS(tc.args...); got != tc.want {
			t.Errorf("%v: got %s, want %s", tc.args, got, tc.want)
		}
	}
}

func TestFailover_ErrorsWithReplica(t *testing.T) {
	m, r, rport := foPair(t)
	for _, tc := range []struct {
		want string
		c    *testutil.Client
		args []string
	}{
		{"-ERR FAILOVER with force option requires both a timeout and target HOST and IP.", m, []string{"FAILOVER", "FORCE"}},
		{"-ERR FAILOVER with force option requires both a timeout and target HOST and IP.", m, []string{"FAILOVER", "TIMEOUT", "100", "TO", "127.0.0.1", rport, "FORCE"}[:0:0]},
		{"-ERR FAILOVER with force option requires both a timeout and target HOST and IP.", m, []string{"FAILOVER", "TO", "127.0.0.1", rport, "FORCE"}},
		{"-ERR FAILOVER target HOST and PORT is not a replica.", m, []string{"FAILOVER", "TO", "127.0.0.1", "1"}},
		{"-ERR FAILOVER is not valid when server is a replica.", r, []string{"FAILOVER"}},
		{"-ERR PSYNC FAILOVER replid must match my replid.", r, []string{"PSYNC", "0000", "1", "FAILOVER"}},
	} {
		if len(tc.args) == 0 {
			continue
		}
		if got := tc.c.DoS(tc.args...); got != tc.want {
			t.Errorf("%v: got %s, want %s", tc.args, got, tc.want)
		}
	}
	// FORCE needs a timeout too.
	if got, want := m.DoS("FAILOVER", "TO", "127.0.0.1", rport, "FORCE"), "-ERR FAILOVER with force option requires both a timeout and target HOST and IP."; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
	if got := foInfo(t, m, "master_failover_state"); got != "no-failover" {
		t.Errorf("master_failover_state: %s", got)
	}
}

func TestFailover_Success(t *testing.T) {
	m, r, rport := foPair(t)
	m.DoS("SET", "k", "v1")
	if got := m.DoS("FAILOVER", "TO", "127.0.0.1", rport, "TIMEOUT", "10000"); got != "+OK" {
		t.Fatalf("FAILOVER: %s", got)
	}
	foEventually(t, "replica promoted", func() bool { return foInfo(t, r, "role") == "master" })
	foEventually(t, "old master demoted and unpaused", func() bool {
		return foInfo(t, m, "role") == "slave" && foInfo(t, m, "master_failover_state") == "no-failover"
	})
	if got := r.DoS("GET", "k"); got != `"v1"` {
		t.Errorf("GET on new master: %s", got)
	}
	// The new master takes writes, the old master follows them and refuses its own.
	if got := r.DoS("SET", "k", "v2"); got != "+OK" {
		t.Errorf("SET on new master: %s", got)
	}
	foEventually(t, "old master follows", func() bool { return m.DoS("GET", "k") == `"v2"` })
	if got := m.DoS("SET", "x", "1"); !strings.HasPrefix(got, "-READONLY") {
		t.Errorf("SET on old master: %s", got)
	}
	if got := foInfo(t, m, "master_link_status"); got != "up" {
		foEventually(t, "link up", func() bool { return foInfo(t, m, "master_link_status") == "up" })
	}
	// With no target given, the new master can fail back to "any replica".
	foEventually(t, "new master sees its replica", func() bool {
		return strings.Contains(foInfo(t, r, "slave0"), "state=online")
	})
	if got := r.DoS("FAILOVER", "TIMEOUT", "10000"); got != "+OK" {
		t.Fatalf("FAILOVER any: %s", got)
	}
	foEventually(t, "failed back", func() bool { return foInfo(t, m, "role") == "master" && foInfo(t, r, "role") == "slave" })
}

func TestFailover_TimeoutAbortsAndPausesWrites(t *testing.T) {
	_, maddr := testutil.StartServer(t, nil)
	m := testutil.MustDial(t, maddr)
	f, _ := foFakeReplica(t, maddr, "7001") // never acknowledges
	m.DoS("SET", "a", "1")
	if got := m.DoS("FAILOVER", "TIMEOUT", "800"); got != "+OK" {
		t.Fatalf("FAILOVER: %s", got)
	}
	if got := foInfo(t, m, "master_failover_state"); got != "waiting-for-sync" {
		t.Errorf("master_failover_state: %s", got)
	}
	if got := m.DoS("FAILOVER", "TIMEOUT", "800"); got != "-ERR FAILOVER already in progress." {
		t.Errorf("second FAILOVER: %s", got)
	}
	if got := m.DoS("REPLICAOF", "127.0.0.1", "1"); got != "-ERR REPLICAOF not allowed while failing over." {
		t.Errorf("REPLICAOF: %s", got)
	}
	// CLIENT UNPAUSE does not lift the failover pause; reads still work.
	m.DoS("CLIENT", "UNPAUSE")
	if got := m.DoS("GET", "a"); got != `"1"` {
		t.Errorf("GET while paused: %s", got)
	}
	w := testutil.MustDial(t, maddr)
	start := time.Now()
	done := make(chan string, 1)
	go func() { done <- w.DoS("SET", "b", "2") }()
	select {
	case got := <-done:
		t.Fatalf("SET returned during the pause: %s", got)
	case <-time.After(300 * time.Millisecond):
	}
	if got := <-done; got != "+OK" {
		t.Errorf("SET after abort: %s", got)
	}
	if time.Since(start) < 600*time.Millisecond {
		t.Errorf("write was held only %v", time.Since(start))
	}
	if got := foInfo(t, m, "master_failover_state"); got != "no-failover" {
		t.Errorf("after timeout master_failover_state: %s", got)
	}
	if got := foInfo(t, m, "role"); got != "master" {
		t.Errorf("role after abort: %s", got)
	}
	_ = f
}

func TestFailover_Abort(t *testing.T) {
	_, maddr := testutil.StartServer(t, nil)
	m := testutil.MustDial(t, maddr)
	_, _ = foFakeReplica(t, maddr, "7002")
	m.DoS("SET", "a", "1")
	if got := m.DoS("FAILOVER"); got != "+OK" {
		t.Fatalf("FAILOVER: %s", got)
	}
	w := testutil.MustDial(t, maddr)
	done := make(chan string, 1)
	go func() { done <- w.DoS("SET", "b", "2") }()
	time.Sleep(300 * time.Millisecond)
	select {
	case got := <-done:
		t.Fatalf("SET returned during the pause: %s", got)
	default:
	}
	if got := m.DoS("FAILOVER", "ABORT"); got != "+OK" {
		t.Fatalf("ABORT: %s", got)
	}
	if got := <-done; got != "+OK" {
		t.Errorf("SET after ABORT: %s", got)
	}
	if got := foInfo(t, m, "master_failover_state"); got != "no-failover" {
		t.Errorf("master_failover_state: %s", got)
	}
	if got := m.DoS("FAILOVER", "ABORT"); got != "-ERR No failover in progress." {
		t.Errorf("second ABORT: %s", got)
	}
}

func TestFailover_ForceAfterTimeout(t *testing.T) {
	ms, maddr := testutil.StartServer(t, nil)
	_ = ms
	m := testutil.MustDial(t, maddr)
	tgt := foNewTarget(t)
	_, _ = foFakeReplica(t, maddr, tgt.port) // behind: never acknowledges
	m.DoS("SET", "a", "1")
	if got := m.DoS("FAILOVER", "TO", "127.0.0.1", tgt.port, "TIMEOUT", "500", "FORCE"); got != "+OK" {
		t.Fatalf("FAILOVER: %s", got)
	}
	if got := foInfo(t, m, "master_failover_state"); got != "waiting-for-sync" {
		t.Errorf("before timeout: %s", got)
	}
	// A write held during the pause must not run on the node once it is
	// demoted: it is re-checked and refused.
	w := testutil.MustDial(t, maddr)
	done := make(chan string, 1)
	go func() { done <- w.DoS("SET", "late", "1") }()
	// After the timeout the master turns replica of the target and sends PSYNC with FAILOVER.
	var args []string
	select {
	case args = <-tgt.psync:
	case <-time.After(10 * time.Second):
		t.Fatal("target never got PSYNC")
	}
	if len(args) != 4 || !strings.EqualFold(args[3], "FAILOVER") {
		t.Fatalf("PSYNC args: %v", args)
	}
	if got := foInfo(t, m, "master_failover_state"); got != "failover-in-progress" {
		t.Errorf("state while target is silent: %s", got)
	}
	if got := foInfo(t, m, "role"); got != "slave" {
		t.Errorf("role: %s", got)
	}
	select {
	case got := <-done:
		t.Fatalf("SET returned before the target answered: %s", got)
	case <-time.After(200 * time.Millisecond):
	}
	tgt.reply <- "+CONTINUE " + args[1]
	if got := <-done; !strings.HasPrefix(got, "-READONLY") {
		t.Errorf("held SET: %s", got)
	}
	foEventually(t, "failover state cleared", func() bool { return foInfo(t, m, "master_failover_state") == "no-failover" })
	if got := foInfo(t, m, "master_port"); got != tgt.port {
		t.Errorf("master_port: %s, want %s", got, tgt.port)
	}
}

func TestFailover_TargetRejectsAbortsAndRestoresMaster(t *testing.T) {
	_, maddr := testutil.StartServer(t, nil)
	m := testutil.MustDial(t, maddr)
	tgt := foNewTarget(t)
	_, _ = foFakeReplica(t, maddr, tgt.port)
	m.DoS("SET", "a", "1")
	if got := m.DoS("FAILOVER", "TO", "127.0.0.1", tgt.port, "TIMEOUT", "300", "FORCE"); got != "+OK" {
		t.Fatalf("FAILOVER: %s", got)
	}
	select {
	case <-tgt.psync:
	case <-time.After(10 * time.Second):
		t.Fatal("target never got PSYNC")
	}
	tgt.reply <- "-ERR PSYNC FAILOVER replid must match my replid."
	foEventually(t, "aborted", func() bool {
		return foInfo(t, m, "master_failover_state") == "no-failover" && foInfo(t, m, "role") == "master"
	})
	if got := m.DoS("SET", "b", "2"); got != "+OK" {
		t.Errorf("SET after rejected failover: %s", got)
	}
}

func TestFailover_AbortWhileInProgress(t *testing.T) {
	_, maddr := testutil.StartServer(t, nil)
	m := testutil.MustDial(t, maddr)
	tgt := foNewTarget(t)
	_, _ = foFakeReplica(t, maddr, tgt.port)
	if got := m.DoS("FAILOVER", "TO", "127.0.0.1", tgt.port, "TIMEOUT", "300", "FORCE"); got != "+OK" {
		t.Fatalf("FAILOVER: %s", got)
	}
	select {
	case <-tgt.psync:
	case <-time.After(10 * time.Second):
		t.Fatal("target never got PSYNC")
	}
	if got := m.DoS("FAILOVER", "ABORT"); got != "+OK" {
		t.Fatalf("ABORT: %s", got)
	}
	if got := foInfo(t, m, "role"); got != "master" {
		t.Errorf("role after ABORT: %s", got)
	}
	if got := m.DoS("SET", "b", "2"); got != "+OK" {
		t.Errorf("SET after ABORT: %s", got)
	}
	tgt.reply <- "+CONTINUE x" // let the fake's goroutine finish
}

func TestFailover_CommandTable(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	// COMMAND INFO: arity -1, flags admin noscript stale, no keys.
	if got, want := c.DoS("COMMAND", "INFO", "failover"), `*[*["failover", :-1, *[+admin, +noscript, +stale], :0, :0, :0,`; !strings.HasPrefix(got, want) {
		t.Errorf("COMMAND INFO failover: %s", got)
	}
	if got := c.DoS("ACL", "CAT", "dangerous"); !strings.Contains(got, "failover") {
		t.Errorf("failover not in @dangerous: %s", got)
	}
}
