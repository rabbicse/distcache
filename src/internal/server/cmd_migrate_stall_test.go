// Integration tests for how a MIGRATE waiting on a slow target affects other
// clients (commands that lock every shard, the shard combiner), shutdown
// during a MIGRATE, the write-timeout path, partial target errors on a
// replica and in the AOF, the connection cache limit, the port parser and
// keyspace hit/miss counting.
package server_test

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/server"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// silentTarget starts a TCP listener that accepts connections and never
// reads or answers. It returns its host and port and a function reporting
// how many connections it accepted.
func silentTarget(t *testing.T) (host, port string, accepted func() int) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var conns []net.Conn
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, c)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, c := range conns {
			_ = c.Close()
		}
	})
	host, port, _ = net.SplitHostPort(ln.Addr().String())
	return host, port, func() int {
		mu.Lock()
		defer mu.Unlock()
		return len(conns)
	}
}

// keyOnShard returns a key named prefix<n> whose shard satisfies ok.
func keyOnShard(srv *server.Server, prefix string, ok func(shard int) bool) string {
	ks := srv.Keyspace()
	for i := 0; ; i++ {
		if k := prefix + strconv.Itoa(i); ok(ks.ShardOf(k)) {
			return k
		}
	}
}

// asyncDo runs cmd on a new connection to addr and sends the rendered reply
// and the time it arrived.
func asyncDo(t *testing.T, addr string, cmd ...string) <-chan timedReply {
	t.Helper()
	ch := make(chan timedReply, 1)
	c := testutil.MustDial(t, addr)
	go func() {
		got := c.DoS(cmd...)
		ch <- timedReply{got, time.Now()}
	}()
	return ch
}

// timedReply is a rendered reply and when it arrived.
type timedReply struct {
	reply string
	at    time.Time
}

// waitClientCmd waits until a client of addr shows cmd as its last command in
// CLIENT LIST, which call records before it takes any lock.
func waitClientCmd(t *testing.T, c *testutil.Client, cmd string) {
	t.Helper()
	waitFor(t, "a client running "+cmd, func() bool {
		return strings.Contains(c.DoS("CLIENT", "LIST"), "cmd="+cmd+" ")
	})
}

// TestMigrate_LockAllWaitsBounded demonstrates and bounds the stall a MIGRATE
// waiting on a silent target causes through a command that needs every shard
// lock: the EVAL locks the shards below the MIGRATE's one and waits there, so
// a SET on one of those shards waits too, until the MIGRATE times out, and
// then completes.
func TestMigrate_LockAllWaitsBounded(t *testing.T) {
	srv, s, _, _, _ := migratePair(t, nil)
	addr := s.Conn.RemoteAddr().String()
	host, port, accepted := silentTarget(t)
	half := srv.Keyspace().NumShards() / 2
	mkey := keyOnShard(srv, "m", func(sh int) bool { return sh >= half })
	low := keyOnShard(srv, "l", func(sh int) bool { return sh < half })
	s.DoS("SET", mkey, "v")

	const timeout = 1500 * time.Millisecond
	start := time.Now()
	mig := asyncDo(t, addr, "MIGRATE", host, port, mkey, "0", strconv.Itoa(int(timeout.Milliseconds())))
	waitFor(t, "MIGRATE to connect", func() bool { return accepted() == 1 })
	eval := asyncDo(t, addr, "EVAL", "return 1", "0")
	waitClientCmd(t, s, "eval")
	time.Sleep(50 * time.Millisecond) // let the EVAL reach the shard locks

	setStart := time.Now()
	if got := s.DoS("SET", low, "1"); got != "+OK" {
		t.Fatal(got)
	}
	setTook := time.Since(setStart)
	m := <-mig
	if m.reply != "-IOERR error or timeout reading to target instance" {
		t.Fatalf("MIGRATE: %s", m.reply)
	}
	if e := <-eval; e.reply != ":1" {
		t.Fatalf("EVAL: %s", e.reply)
	}
	// Demonstrated: the SET on another shard waited for the MIGRATE.
	if setTook < 400*time.Millisecond {
		t.Errorf("SET on shard below the MIGRATE's took %v; want it held behind the waiting EVAL", setTook)
	}
	// Bounded: it ends once the MIGRATE times out (plus a margin for load).
	if total := time.Since(start); total > timeout+3*time.Second {
		t.Errorf("SET finished %v after the MIGRATE started; want within its %v timeout plus margin", total, timeout)
	}
}

// TestMigrate_NotCombined checks that a MIGRATE waiting on a target never runs
// on another client's goroutine through the shard combiner. Client X becomes
// its shard's combiner while an EXEC holds the shard; a MIGRATE on that shard
// arrives meanwhile. X's pipelined commands, one on another shard, must be
// answered when the EXEC ends, not after the MIGRATE's wait.
func TestMigrate_NotCombined(t *testing.T) {
	srv, s, _, _, _ := migratePair(t, nil)
	addr := s.Conn.RemoteAddr().String()
	host, port, accepted := silentTarget(t)
	ks := srv.Keyspace()
	hkey := keyOnShard(srv, "h", func(int) bool { return true })
	shard := ks.ShardOf(hkey)
	xkey := keyOnShard(srv, "x", func(sh int) bool { return sh == shard })
	mkey := keyOnShard(srv, "m", func(sh int) bool { return sh == shard })
	other := keyOnShard(srv, "o", func(sh int) bool { return sh != shard })
	s.DoS("MSET", hkey, "1", mkey, "1")

	// H holds the shard through EXEC (which locks directly, not combined)
	// while its MIGRATE waits on the silent target for 1s.
	h := testutil.MustDial(t, addr)
	h.DoS("MULTI")
	h.DoS("MIGRATE", host, port, hkey, "0", "1000")
	hdone := make(chan string, 1)
	go func() { hdone <- h.DoS("EXEC") }()
	waitFor(t, "EXEC's MIGRATE to connect", func() bool { return accepted() == 1 })

	// X: pipelined writes, the first on the held shard, so X waits as that
	// shard's combiner; the second on another shard.
	x := testutil.MustDial(t, addr)
	if err := x.Send("SET", xkey, "1"); err != nil {
		t.Fatal(err)
	}
	if err := x.Send("SET", other, "1"); err != nil {
		t.Fatal(err)
	}
	xdone := make(chan timedReply, 1)
	go func() {
		var last string
		for range 2 {
			v, err := x.Read()
			if err != nil {
				last = err.Error()
				break
			}
			last = testutil.Render(v, false)
		}
		xdone <- timedReply{last, time.Now()}
	}()
	waitClientCmd(t, s, "set")
	time.Sleep(50 * time.Millisecond)

	// M: a MIGRATE on the same shard, waiting 1.5s on the silent target once
	// it gets the lock.
	mig := asyncDo(t, addr, "MIGRATE", host, port, mkey, "0", "1500")
	waitClientCmd(t, s, "migrate")
	time.Sleep(50 * time.Millisecond)

	if got := <-hdone; !strings.Contains(got, "IOERR") {
		t.Fatalf("EXEC: %s", got)
	}
	xr := <-xdone
	if xr.reply != "+OK" {
		t.Fatalf("X's pipelined SETs: %s", xr.reply)
	}
	m := <-mig
	if m.reply != "-IOERR error or timeout reading to target instance" {
		t.Fatalf("MIGRATE: %s", m.reply)
	}
	if gap := m.at.Sub(xr.at); gap < 700*time.Millisecond {
		t.Fatalf("X was answered only %v before the MIGRATE ended; it waited for the MIGRATE", gap)
	}
}

// TestMigrate_ShutdownInterrupts checks that shutdown does not wait out an
// in-flight MIGRATE's timeout.
func TestMigrate_ShutdownInterrupts(t *testing.T) {
	srv, s, _, _, _ := migratePair(t, nil)
	host, port, accepted := silentTarget(t)
	s.DoS("SET", "k", "v")
	mig := asyncDo(t, s.Conn.RemoteAddr().String(), "MIGRATE", host, port, "k", "0", "60000")
	waitFor(t, "MIGRATE to connect", func() bool { return accepted() == 1 })
	start := time.Now()
	if err := srv.Shutdown(false); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("Shutdown took %v with a MIGRATE in flight", took)
	}
	select {
	case <-mig:
	case <-time.After(5 * time.Second):
		t.Fatal("the MIGRATE client was not released")
	}
	if accepted() != 1 {
		t.Fatalf("MIGRATE reconnected during shutdown: %d connections", accepted())
	}
}

// TestMigrate_WriteTimeout sends a value larger than the socket buffers to a
// target that never reads: the write times out.
func TestMigrate_WriteTimeout(t *testing.T) {
	_, s, _, _, _ := migratePair(t, nil)
	host, port, _ := silentTarget(t)
	if got := s.DoS("SETRANGE", "big", strconv.Itoa(64<<20-1), "x"); got != ":"+strconv.Itoa(64<<20) {
		t.Fatal(got)
	}
	if got := s.DoS("MIGRATE", host, port, "big", "0", "300"); got != "-IOERR error or timeout writing to target instance" {
		t.Fatalf("got %s", got)
	}
	if got := s.DoS("EXISTS", "big"); got != ":1" {
		t.Fatalf("EXISTS big: %s", got)
	}
}

// TestMigrate_PartialErrorPropagation checks a target error in the middle of
// a KEYS list: the keys the target acknowledged (before and after the failing
// one, as in Redis) are deleted and only they reach the replica and the AOF.
func TestMigrate_PartialErrorPropagation(t *testing.T) {
	dir := t.TempDir()
	srcSrv, s := startAOFServer(t, dir)
	_, daddr := testutil.StartServer(t, nil)
	host, port, _ := net.SplitHostPort(daddr)
	d := testutil.MustDial(t, daddr)
	d.DoS("SET", "b", "taken")
	_, raddr := testutil.StartServer(t, nil)
	r := testutil.MustDial(t, raddr)
	mhost, mport, _ := net.SplitHostPort(srcSrv.Addr())
	if got := r.DoS("REPLICAOF", mhost, mport); got != "+OK" {
		t.Fatal(got)
	}
	s.DoS("MSET", "a", "1", "b", "2", "c", "3")
	waitDBSize(t, r, 3)
	testutil.RunScript(t, s, []testutil.Step{
		testutil.S("-ERR Target instance replied with error: BUSYKEY Target key name already exists.",
			"MIGRATE", host, port, "", "0", "1000", "KEYS", "a", "b", "c"),
		testutil.S(`*["b"]`, "KEYS", "*"),
	})
	waitDBSize(t, r, 1)
	if got := r.DoS("GET", "b"); got != `"2"` {
		t.Fatalf("replica GET b: %s", got)
	}
	if got := d.DoS("MGET", "a", "b", "c"); got != `*["1", "taken", "3"]` {
		t.Fatalf("target: %s", got)
	}
	if err := srcSrv.Shutdown(false); err != nil {
		t.Fatal(err)
	}
	aof, err := os.ReadFile(filepath.Join(dir, "appendonly.aof"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(aof), "*3\r\n$3\r\nDEL\r\n$1\r\na\r\n$1\r\nc\r\n") {
		t.Fatalf("AOF lacks DEL a c:\n%q", aof)
	}
}

// TestMigrate_CacheLimit migrates to 65 distinct cache names (the same
// target, its port spelled with growing runs of leading zeros): at most 64
// connections stay cached. It also checks that the port accepts what C's
// atoi does (leading spaces, a sign, trailing junk).
func TestMigrate_CacheLimit(t *testing.T) {
	src, s, d, host, port := migratePair(t, nil)
	s.DoS("SET", "k", "v")
	for i := range 65 {
		p := strings.Repeat("0", i) + port
		if got := s.DoS("MIGRATE", host, p, "k", "0", "1000", "COPY", "REPLACE"); got != "+OK" {
			t.Fatalf("port %q: %s", p, got)
		}
	}
	if n := src.MigrateCached(); n != 64 {
		t.Fatalf("cached: %d, want 64", n)
	}
	for _, p := range []string{" " + port, "\t+" + port, port + "abc"} {
		if got := s.DoS("MIGRATE", host, p, "k", "0", "1000", "COPY", "REPLACE"); got != "+OK" {
			t.Fatalf("port %q: %s", p, got)
		}
	}
	for _, p := range []string{"-" + port, "", "99999999999"} {
		if got := s.DoS("MIGRATE", host, p, "k", "0", "200", "COPY"); got != "-IOERR error or timeout writing to target instance" {
			t.Fatalf("port %q: %s", p, got)
		}
	}
	if got := d.DoS("GET", "k"); got != `"v"` {
		t.Fatal(got)
	}
}

// TestMigrate_KeyspaceStats checks MIGRATE counts keyspace hits and misses
// like Redis's lookupKeyRead.
func TestMigrate_KeyspaceStats(t *testing.T) {
	_, s, _, host, port := migratePair(t, nil)
	s.DoS("SET", "a", "1")
	s.DoS("CONFIG", "RESETSTAT")
	if got := s.DoS("MIGRATE", host, port, "", "0", "1000", "KEYS", "a", "nope"); got != "+OK" {
		t.Fatal(got)
	}
	info := s.DoS("INFO", "stats")
	for _, want := range []string{`keyspace_hits:1\r\n`, `keyspace_misses:1\r\n`} {
		if !strings.Contains(info, want) {
			t.Errorf("INFO stats lacks %q", strings.TrimSpace(want))
		}
	}
}

// blackholeAddr is a TEST-NET-1 address (RFC 5737); the dial stub below
// stands in for a SYN that is never answered.
const blackholeAddr = "192.0.2.1"

// blackholeDial returns a dialer for MIGRATE that, for blackholeAddr, blocks
// until its context is cancelled or wait passes, as a connect to a
// blackholed address blocks until the timeout. Other addresses dial
// normally. calls counts the blackhole dials.
func blackholeDial(wait time.Duration, calls *atomic.Int32) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		if host, _, _ := net.SplitHostPort(addr); host != blackholeAddr {
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		}
		calls.Add(1)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(wait):
			return nil, errors.New("connect timed out")
		}
	}
}

// TestMigrate_ShutdownCancelsDial shuts down while a MIGRATE is connecting
// to a blackholed address with a long timeout: the dial is cancelled and
// shutdown does not wait out the timeout.
func TestMigrate_ShutdownCancelsDial(t *testing.T) {
	srv, s, _, _, _ := migratePair(t, nil)
	var calls atomic.Int32
	srv.SetMigrateDial(blackholeDial(10*time.Second, &calls))
	s.DoS("SET", "k", "v")
	mig := asyncDo(t, s.Conn.RemoteAddr().String(), "MIGRATE", blackholeAddr, "6379", "k", "0", "10000")
	waitFor(t, "MIGRATE to start dialing", func() bool { return calls.Load() == 1 })
	start := time.Now()
	if err := srv.Shutdown(false); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Fatalf("Shutdown took %v with a MIGRATE dialing a blackholed address", took)
	}
	select {
	case <-mig:
	case <-time.After(5 * time.Second):
		t.Fatal("the MIGRATE client was not released")
	}
}

// TestMigrate_ShutdownNoNewDial shuts down while one MIGRATE waits on a
// silent target and a second one, on the same key, waits for the shard lock:
// once the first is interrupted, the second must not dial at all.
func TestMigrate_ShutdownNoNewDial(t *testing.T) {
	srv, s, _, _, _ := migratePair(t, nil)
	var calls atomic.Int32
	srv.SetMigrateDial(blackholeDial(10*time.Second, &calls))
	host, port, accepted := silentTarget(t)
	addr := s.Conn.RemoteAddr().String()
	s.DoS("SET", "k", "v")
	first := asyncDo(t, addr, "MIGRATE", host, port, "k", "0", "10000")
	waitFor(t, "first MIGRATE to connect", func() bool { return accepted() == 1 })
	second := asyncDo(t, addr, "MIGRATE", blackholeAddr, "6379", "k", "0", "10000")
	waitFor(t, "second MIGRATE to queue", func() bool {
		return strings.Count(s.DoS("CLIENT", "LIST"), "cmd=migrate ") == 2
	})
	time.Sleep(50 * time.Millisecond) // let it reach the shard lock
	start := time.Now()
	if err := srv.Shutdown(false); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Fatalf("Shutdown took %v", took)
	}
	for _, ch := range []<-chan timedReply{first, second} {
		select {
		case <-ch:
		case <-time.After(5 * time.Second):
			t.Fatal("a MIGRATE client was not released")
		}
	}
	if n := calls.Load(); n != 0 {
		t.Fatalf("the queued MIGRATE dialed %d time(s) during shutdown", n)
	}
}
