// Integration tests for MIGRATE between two in-process servers: options,
// error replies, propagation of the deletions as DEL, keyspace events,
// MULTI and Lua use, the connection cache and its retry on a dead socket.
package server_test

import (
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/server"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// migratePair starts a source and a target server and returns the target's
// host and port with a client on each.
func migratePair(t *testing.T, targetMutate func(*config.Config)) (src *server.Server, s *testutil.Client, dst *testutil.Client, host, port string) {
	t.Helper()
	src, saddr := testutil.StartServer(t, nil)
	_, daddr := testutil.StartServer(t, targetMutate)
	host, port, _ = net.SplitHostPort(daddr)
	return src, testutil.MustDial(t, saddr), testutil.MustDial(t, daddr), host, port
}

func TestMigrate_Basic(t *testing.T) {
	src, s, d, host, port := migratePair(t, nil)
	testutil.RunScript(t, s, []testutil.Step{
		testutil.S("+OK", "SET", "k", "v"),
		testutil.S(":3", "RPUSH", "l", "a", "b", "c"),
		testutil.S("+OK", "MIGRATE", host, port, "k", "0", "1000"),
		testutil.S(":0", "EXISTS", "k"),
		testutil.S("+NOKEY", "MIGRATE", host, port, "k", "0", "1000"),
		// The cached connection already has db 0 selected; this one selects 3.
		testutil.S("+OK", "MIGRATE", host, port, "l", "3", "1000"),
		testutil.S(":0", "EXISTS", "l"),
	})
	testutil.RunScript(t, d, []testutil.Step{
		testutil.S(`"v"`, "GET", "k"),
		testutil.S(":0", "EXISTS", "l"),
		testutil.S("+OK", "SELECT", "3"),
		testutil.S(`*["a", "b", "c"]`, "LRANGE", "l", "0", "-1"),
		testutil.S(":-1", "TTL", "l"),
	})
	if n := src.MigrateCached(); n != 1 {
		t.Fatalf("cached connections: got %d, want 1", n)
	}
	// Back to db 0 on the same cached connection: SELECT is sent again.
	s.DoS("SET", "k2", "v2")
	if got := s.DoS("MIGRATE", host, port, "k2", "0", "1000"); got != "+OK" {
		t.Fatalf("MIGRATE k2: %s", got)
	}
	if got := d.DoS("SELECT", "0"); got != "+OK" {
		t.Fatal(got)
	}
	if got := d.DoS("GET", "k2"); got != `"v2"` {
		t.Fatalf("GET k2 on target db 0: %s", got)
	}
}

func TestMigrate_Options(t *testing.T) {
	_, s, d, host, port := migratePair(t, nil)
	testutil.RunScript(t, s, []testutil.Step{
		testutil.S("+OK", "MSET", "a", "1", "b", "2", "c", "3"),
		// COPY keeps the source keys.
		testutil.S("+OK", "MIGRATE", host, port, "", "0", "1000", "COPY", "KEYS", "a", "nope", "b"),
		testutil.S(":2", "EXISTS", "a", "b"),
		// Without REPLACE the target refuses an existing key; the keys
		// acknowledged before it (c) are still moved.
		testutil.S("-ERR Target instance replied with error: BUSYKEY Target key name already exists.",
			"MIGRATE", host, port, "", "0", "1000", "KEYS", "c", "a"),
		testutil.S(":0", "EXISTS", "c"),
		testutil.S(":1", "EXISTS", "a"),
		testutil.S("+OK", "SET", "a", "new"),
		testutil.S("+OK", "MIGRATE", host, port, "", "0", "1000", "replace", "copy", "KEYS", "a"),
		testutil.S(":1", "EXISTS", "a"),
		testutil.S("+OK", "MIGRATE", host, port, "a", "0", "1000", "REPLACE"),
		testutil.S(":0", "EXISTS", "a"),
		testutil.S("+NOKEY", "MIGRATE", host, port, "", "0", "1000", "KEYS", "x", "y"),
		testutil.S("+NOKEY", "MIGRATE", host, port, "", "0", "1000", "KEYS"),
		testutil.S("+NOKEY", "MIGRATE", host, port, "", "0", "1000"),
	})
	testutil.RunScript(t, d, []testutil.Step{
		testutil.S(`*["new", "2", "3"]`, "MGET", "a", "b", "c"),
	})
}

func TestMigrate_TTL(t *testing.T) {
	_, s, d, host, port := migratePair(t, nil)
	s.DoS("SET", "k", "v", "PX", "100000")
	if got := s.DoS("MIGRATE", host, port, "k", "0", "1000"); got != "+OK" {
		t.Fatal(got)
	}
	v, err := d.Do("PTTL", "k")
	if err != nil {
		t.Fatal(err)
	}
	if v.Int <= 90000 || v.Int > 100000 {
		t.Fatalf("PTTL on target: %d", v.Int)
	}
}

func TestMigrate_Errors(t *testing.T) {
	_, s, _, host, port := migratePair(t, nil)
	// A port nothing listens on.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, deadPort, _ := net.SplitHostPort(ln.Addr().String())
	_ = ln.Close()
	testutil.RunScript(t, s, []testutil.Step{
		testutil.S(arityErr("migrate"), "MIGRATE", host, port, "k", "0"),
		testutil.S("+OK", "SET", "k", "v"),
		testutil.S("-ERR syntax error", "MIGRATE", host, port, "k", "0", "1000", "BOGUS"),
		testutil.S("-ERR syntax error", "MIGRATE", host, port, "k", "0", "1000", "AUTH"),
		testutil.S("-ERR syntax error", "MIGRATE", host, port, "k", "0", "1000", "AUTH2", "u"),
		testutil.S("-ERR When using MIGRATE KEYS option, the key argument must be set to the empty string",
			"MIGRATE", host, port, "k", "0", "1000", "KEYS", "k"),
		testutil.S("-ERR value is not an integer or out of range", "MIGRATE", host, port, "k", "0", "x"),
		testutil.S("-ERR value is not an integer or out of range", "MIGRATE", host, port, "k", "x", "1000"),
		testutil.S("-ERR Target instance replied with error: ERR DB index is out of range",
			"MIGRATE", host, port, "k", "99", "1000"),
		// The failed SELECT forgot the selected db, so this one selects again.
		testutil.S("+OK", "MIGRATE", host, port, "k", "1", "1000"),
		testutil.S("+OK", "SET", "k", "v"),
		testutil.S("-IOERR error or timeout writing to target instance", "MIGRATE", "127.0.0.1", deadPort, "k", "0", "200"),
		testutil.S("-IOERR error or timeout writing to target instance", "MIGRATE", "127.0.0.1", "notaport", "k", "0", "200"),
		testutil.S(`"v"`, "GET", "k"),
		testutil.S(":1", "LPUSH", "wrongtype-is-fine", "x"),
		testutil.S("+OK", "MIGRATE", host, port, "wrongtype-is-fine", "0", "0"),
	})
}

func TestMigrate_Auth(t *testing.T) {
	_, s, d, host, port := migratePair(t, func(c *config.Config) { _ = c.Set("requirepass", "sekret", true) })
	testutil.RunScript(t, s, []testutil.Step{
		testutil.S("+OK", "SET", "k", "v"),
		testutil.S("-ERR Target instance replied with error: NOAUTH Authentication required.",
			"MIGRATE", host, port, "k", "0", "1000"),
		testutil.S("-ERR Target instance replied with error: WRONGPASS invalid username-password pair or user is disabled.",
			"MIGRATE", host, port, "k", "0", "1000", "AUTH", "nope"),
		testutil.S(":1", "EXISTS", "k"),
		testutil.S("+OK", "MIGRATE", host, port, "k", "0", "1000", "AUTH", "sekret"),
		testutil.S("+OK", "SET", "k2", "v2"),
		testutil.S("+OK", "MIGRATE", host, port, "", "0", "1000", "AUTH2", "default", "sekret", "KEYS", "k2"),
		testutil.S(":0", "EXISTS", "k", "k2"),
	})
	d.DoS("AUTH", "sekret")
	if got := d.DoS("MGET", "k", "k2"); got != `*["v", "v2"]` {
		t.Fatalf("target: %s", got)
	}
}

// TestMigrate_RedactsPassword checks SLOWLOG and MONITOR never show the
// AUTH/AUTH2 secrets.
func TestMigrate_RedactsPassword(t *testing.T) {
	_, s, _, host, port := migratePair(t, nil)
	mon := testutil.MustDial(t, s.Conn.RemoteAddr().String())
	if got := mon.DoS("MONITOR"); got != "+OK" {
		t.Fatal(got)
	}
	s.DoS("CONFIG", "SET", "slowlog-log-slower-than", "0")
	s.DoS("SET", "k", "v")
	// The target has no password: AUTH fails there, which does not matter.
	s.DoS("MIGRATE", host, port, "k", "0", "1000", "COPY", "AUTH", "pw-one-31337")
	s.DoS("MIGRATE", host, port, "", "0", "1000", "AUTH2", "user-two-31337", "pw-two-31337", "KEYS", "k")
	got := s.DoS("SLOWLOG", "GET", "-1")
	for _, secret := range []string{"pw-one-31337", "user-two-31337", "pw-two-31337"} {
		if strings.Contains(got, secret) {
			t.Errorf("SLOWLOG contains %q:\n%s", secret, got)
		}
	}
	if !strings.Contains(got, "(redacted)") {
		t.Errorf("SLOWLOG lacks (redacted):\n%s", got)
	}
	_ = mon.Conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	var lines []string
	for {
		v, err := mon.Read()
		if err != nil {
			t.Fatalf("MONITOR read: %v (so far %q)", err, lines)
		}
		lines = append(lines, string(v.Str))
		if strings.Contains(string(v.Str), `"AUTH2"`) {
			break
		}
	}
	all := strings.Join(lines, "\n")
	if strings.Contains(all, "31337") {
		t.Errorf("MONITOR shows a secret:\n%s", all)
	}
	if !strings.Contains(all, `"AUTH2" "(redacted)" "(redacted)" "KEYS" "k"`) {
		t.Errorf("MONITOR lacks the redacted AUTH2 form:\n%s", all)
	}
}

func TestMigrate_RedactArgs(t *testing.T) {
	s, _ := testutil.StartServer(t, nil)
	cmd := s.LookupCommand("migrate")
	for _, tc := range []struct{ in, want string }{
		{"MIGRATE h 1 k 0 5", "MIGRATE h 1 k 0 5"},
		{"MIGRATE h 1 k 0 5 COPY AUTH pw", "MIGRATE h 1 k 0 5 COPY AUTH (redacted)"},
		{"MIGRATE h 1 k 0 5 AUTH2 u pw REPLACE", "MIGRATE h 1 k 0 5 AUTH2 (redacted) (redacted) REPLACE"},
		{"MIGRATE h 1  0 5 KEYS AUTH x", "MIGRATE h 1  0 5 KEYS AUTH x"},
		{"MIGRATE h 1 k 0 5 AUTH p AUTH", "MIGRATE h 1 k 0 5 AUTH (redacted) AUTH"},
		{"MIGRATE h 1 k 0 5 AUTH2 u", "MIGRATE h 1 k 0 5 AUTH2 u"},
		{"MIGRATE h 1 k 0 5 BOGUS AUTH p", "MIGRATE h 1 k 0 5 BOGUS AUTH p"},
	} {
		in := strings.Split(tc.in, " ")
		args := make([][]byte, len(in))
		for i, a := range in {
			args[i] = []byte(a)
		}
		out := server.RedactArgs(cmd, args)
		got := make([]string, len(out))
		for i, a := range out {
			got[i] = string(a)
		}
		if g := strings.Join(got, " "); g != tc.want {
			t.Errorf("%q: got %q, want %q", tc.in, g, tc.want)
		}
		if string(args[len(args)-1]) != in[len(in)-1] {
			t.Errorf("%q: input modified", tc.in)
		}
	}
}

func TestMigrate_CommandInfo(t *testing.T) {
	_, s, _, _, _ := migratePair(t, nil)
	testutil.RunScript(t, s, []testutil.Step{
		testutil.S(`*["k"]`, "COMMAND", "GETKEYS", "MIGRATE", "h", "1", "k", "0", "5"),
		testutil.S(`*["a", "b"]`, "COMMAND", "GETKEYS", "MIGRATE", "h", "1", "", "0", "5", "COPY", "AUTH", "keys", "KEYS", "a", "b"),
		testutil.S(`*["a"]`, "COMMAND", "GETKEYS", "MIGRATE", "h", "1", "", "0", "5", "AUTH2", "keys", "keys", "KEYS", "a"),
		testutil.S("-ERR The command has no key arguments", "COMMAND", "GETKEYS", "MIGRATE", "h", "1", "k", "0", "5", "KEYS", "a"),
	})
	got := s.DoS("COMMAND", "INFO", "MIGRATE")
	want := `*[*["migrate", :-6, *[+write, +movablekeys], :3, :3, :1, *[+@keyspace, +@write, +@slow, +@dangerous]`
	if !strings.HasPrefix(got, want) {
		t.Fatalf("COMMAND INFO MIGRATE:\n got %s\nwant prefix %s", got, want)
	}
}

func TestMigrate_KeyspaceEvents(t *testing.T) {
	_, s, _, host, port := migratePair(t, nil)
	sub := testutil.MustDial(t, s.Conn.RemoteAddr().String())
	s.DoS("CONFIG", "SET", "notify-keyspace-events", "KEA")
	if got := sub.DoS("PSUBSCRIBE", "__key*__:*"); got != `*["psubscribe", "__key*__:*", :1]` {
		t.Fatal(got)
	}
	s.DoS("MSET", "a", "1", "b", "2")
	_ = sub.Conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	for range 4 { // the MSET events
		if _, err := sub.Read(); err != nil {
			t.Fatal(err)
		}
	}
	if got := s.DoS("MIGRATE", host, port, "", "0", "1000", "COPY", "KEYS", "a"); got != "+OK" {
		t.Fatal(got)
	}
	if got := s.DoS("MIGRATE", host, port, "", "0", "1000", "REPLACE", "KEYS", "a", "nope", "b"); got != "+OK" {
		t.Fatal(got)
	}
	s.DoS("SET", "marker", "1")
	var events []string
	for {
		v, err := sub.Read()
		if err != nil {
			t.Fatal(err)
		}
		ev := testutil.Render(v, false)
		if strings.Contains(ev, "marker") {
			break
		}
		events = append(events, ev)
	}
	want := []string{
		`*["pmessage", "__key*__:*", "__keyspace@0__:a", "del"]`,
		`*["pmessage", "__key*__:*", "__keyevent@0__:del", "a"]`,
		`*["pmessage", "__key*__:*", "__keyspace@0__:b", "del"]`,
		`*["pmessage", "__key*__:*", "__keyevent@0__:del", "b"]`,
	}
	if strings.Join(events, "\n") != strings.Join(want, "\n") {
		t.Fatalf("events:\n%s\nwant:\n%s", strings.Join(events, "\n"), strings.Join(want, "\n"))
	}
}

func TestMigrate_WatchInvalidated(t *testing.T) {
	_, s, _, host, port := migratePair(t, nil)
	s.DoS("SET", "w", "1")
	if got := s.DoS("WATCH", "w"); got != "+OK" {
		t.Fatal(got)
	}
	other := testutil.MustDial(t, s.Conn.RemoteAddr().String())
	if got := other.DoS("MIGRATE", host, port, "w", "0", "1000"); got != "+OK" {
		t.Fatal(got)
	}
	s.DoS("MULTI")
	s.DoS("SET", "x", "1")
	if got := s.DoS("EXEC"); got != "(nil-array)" {
		t.Fatalf("EXEC after the watched key migrated: %s", got)
	}
}

func TestMigrate_MultiAndLua(t *testing.T) {
	_, s, d, host, port := migratePair(t, nil)
	testutil.RunScript(t, s, []testutil.Step{
		testutil.S("+OK", "MSET", "m", "1", "l", "2"),
		testutil.S("+OK", "MULTI"),
		testutil.S("+QUEUED", "MIGRATE", host, port, "m", "0", "1000"),
		testutil.S("+QUEUED", "MIGRATE", host, port, "m", "0", "1000"),
		testutil.S("*[+OK, +NOKEY]", "EXEC"),
		testutil.S("+OK", "EVAL", "return redis.call('MIGRATE', ARGV[1], ARGV[2], KEYS[1], '0', '1000')", "1", "l", host, port),
		testutil.S("+NOKEY", "EVAL", "return redis.call('MIGRATE', ARGV[1], ARGV[2], KEYS[1], '0', '1000')", "1", "l", host, port),
		testutil.S(":0", "EXISTS", "m", "l"),
		testutil.S("-ERR Write commands are not allowed from read-only scripts. script: dcf8f04881bbf8d0cf1eb63264f9ca80cf17c318, on @user_script:1.",
			"EVAL_RO", "return redis.call('MIGRATE', ARGV[1], ARGV[2], KEYS[1], '0', '1000')", "1", "l", host, port),
	})
	if got := d.DoS("MGET", "m", "l"); got != `*["1", "2"]` {
		t.Fatalf("target: %s", got)
	}
}

// TestMigrate_Propagation checks that a replica and an AOF reload see the
// moved keys deleted (MIGRATE propagates as DEL, COPY not at all).
func TestMigrate_Propagation(t *testing.T) {
	dir := t.TempDir()
	srcSrv, s := startAOFServer(t, dir)
	_, daddr := testutil.StartServer(t, nil)
	host, port, _ := net.SplitHostPort(daddr)
	_, raddr := testutil.StartServer(t, nil)
	r := testutil.MustDial(t, raddr)
	mhost, mport, _ := net.SplitHostPort(srcSrv.Addr())
	if got := r.DoS("REPLICAOF", mhost, mport); got != "+OK" {
		t.Fatal(got)
	}
	s.DoS("MSET", "a", "1", "b", "2", "c", "3")
	waitDBSize(t, r, 3)
	if got := s.DoS("MIGRATE", host, port, "", "0", "1000", "COPY", "KEYS", "a"); got != "+OK" {
		t.Fatal(got)
	}
	if got := s.DoS("MIGRATE", host, port, "", "0", "1000", "REPLACE", "KEYS", "a", "b"); got != "+OK" {
		t.Fatal(got)
	}
	waitDBSize(t, r, 1)
	if got := r.DoS("EXISTS", "c"); got != ":1" {
		t.Fatalf("replica EXISTS c: %s", got)
	}
	if err := srcSrv.Shutdown(false); err != nil {
		t.Fatal(err)
	}
	aof, err := os.ReadFile(filepath.Join(dir, "appendonly.aof"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.ToUpper(string(aof)), "MIGRATE") {
		t.Fatalf("AOF contains MIGRATE:\n%q", aof)
	}
	if !strings.Contains(string(aof), "*3\r\n$3\r\nDEL\r\n$1\r\na\r\n$1\r\nb\r\n") {
		t.Fatalf("AOF lacks DEL a b:\n%q", aof)
	}
	_, s = startAOFServer(t, dir)
	if got := s.DoS("KEYS", "*"); got != `*["c"]` {
		t.Fatalf("after AOF reload: %s", got)
	}
}

// TestMigrate_Timeout checks a target that never answers: the reply is an
// IOERR after the timeout, the key stays, and its shard lock is released.
func TestMigrate_Timeout(t *testing.T) {
	srv, s, _, _, _ := migratePair(t, nil)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	var mu sync.Mutex
	var conns []net.Conn
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, c) // read nothing, answer nothing
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		mu.Lock()
		defer mu.Unlock()
		for _, c := range conns {
			_ = c.Close()
		}
	})
	host, port, _ := net.SplitHostPort(ln.Addr().String())
	s.DoS("SET", "k", "v")
	start := time.Now()
	if got := s.DoS("MIGRATE", host, port, "k", "0", "200"); got != "-IOERR error or timeout reading to target instance" {
		t.Fatalf("got %s", got)
	}
	if el := time.Since(start); el < 200*time.Millisecond || el > 3*time.Second {
		t.Fatalf("MIGRATE took %v; want about one 200ms timeout (no retry after a timeout)", el)
	}
	if got := s.DoS("GET", "k"); got != `"v"` {
		t.Fatalf("GET k: %s", got)
	}

	// While a MIGRATE waits on the target, only its key's shard is held: a
	// key on another shard answers at once, the key itself only afterwards.
	src := testutil.MustDial(t, s.Conn.RemoteAddr().String())
	ks := srv.Keyspace()
	other := ""
	for i := 0; other == ""; i++ {
		if k := "o" + strconv.Itoa(i); ks.ShardOf(k) != ks.ShardOf("k") {
			other = k
		}
	}
	done := make(chan string, 1)
	go func() {
		c, err := testutil.Dial(s.Conn.RemoteAddr().String())
		if err != nil {
			done <- err.Error()
			return
		}
		defer func() { _ = c.Close() }()
		done <- c.DoS("MIGRATE", host, port, "k", "0", "2000")
	}()
	// The handler connects while holding the shard lock, so once the target
	// has a new connection the lock is held.
	waitFor(t, "MIGRATE to connect", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(conns) == 2
	})
	start = time.Now()
	if got := src.DoS("SET", other, "1"); got != "+OK" {
		t.Fatal(got)
	}
	if el := time.Since(start); el > time.Second {
		t.Fatalf("SET on another shard took %v during MIGRATE", el)
	}
	if got := src.DoS("GET", "k"); got != `"v"` {
		t.Fatal(got)
	}
	if el := time.Since(start); el < time.Second {
		t.Fatalf("GET k returned after %v, while MIGRATE (timeout 2s) held its shard", el)
	}
	if got := <-done; got != "-IOERR error or timeout reading to target instance" {
		t.Fatalf("background MIGRATE: %s", got)
	}
}

// TestMigrate_RetriesDeadCachedConnection kills the cached connection on the
// target side: the next MIGRATE fails on it, reconnects once and succeeds.
func TestMigrate_RetriesDeadCachedConnection(t *testing.T) {
	src, s, d, host, port := migratePair(t, nil)
	s.DoS("MSET", "a", "1", "b", "2")
	if got := s.DoS("MIGRATE", host, port, "a", "0", "1000"); got != "+OK" {
		t.Fatal(got)
	}
	if got := d.DoS("CLIENT", "KILL", "TYPE", "normal", "SKIPME", "yes"); got != ":1" {
		t.Fatalf("CLIENT KILL: %s", got)
	}
	if got := s.DoS("MIGRATE", host, port, "b", "0", "1000"); got != "+OK" {
		t.Fatalf("MIGRATE over a dead cached connection: %s", got)
	}
	if got := d.DoS("MGET", "a", "b"); got != `*["1", "2"]` {
		t.Fatal(got)
	}
	if n := src.MigrateCached(); n != 1 {
		t.Fatalf("cached: %d", n)
	}
}

func TestMigrate_IdleConnectionsClosed(t *testing.T) {
	src, s, d, host, port := migratePair(t, nil)
	s.DoS("SET", "k", "v")
	if got := s.DoS("MIGRATE", host, port, "k", "0", "1000"); got != "+OK" {
		t.Fatal(got)
	}
	src.MigrateCloseIdle(time.Now().Add(5 * time.Second))
	if n := src.MigrateCached(); n != 1 {
		t.Fatalf("cached after 5s: %d, want 1", n)
	}
	src.MigrateCloseIdle(time.Now().Add(11 * time.Second))
	if n := src.MigrateCached(); n != 0 {
		t.Fatalf("cached after 11s: %d, want 0", n)
	}
	// The target sees the connection go away.
	waitFor(t, "target to drop the closed connection", func() bool {
		return strings.Count(d.DoS("CLIENT", "LIST"), "id=") == 1
	})
}

// TestMigrate_Concurrent runs MIGRATEs to one target from several clients at
// once (run with -race): every key arrives exactly once.
func TestMigrate_Concurrent(t *testing.T) {
	src, saddr := testutil.StartServer(t, nil)
	_, daddr := testutil.StartServer(t, nil)
	host, port, _ := net.SplitHostPort(daddr)
	const workers, per = 8, 25
	setup := testutil.MustDial(t, saddr)
	for i := range workers * per {
		setup.DoS("SET", "k"+strconv.Itoa(i), strconv.Itoa(i))
	}
	var wg sync.WaitGroup
	errs := make(chan string, workers*per)
	for w := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, err := testutil.Dial(saddr)
			if err != nil {
				errs <- err.Error()
				return
			}
			defer func() { _ = c.Close() }()
			for i := range per {
				k := "k" + strconv.Itoa(w*per+i)
				if got := c.DoS("MIGRATE", host, port, k, "0", "5000"); got != "+OK" {
					errs <- k + ": " + got
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Error(e)
	}
	if got := setup.DoS("DBSIZE"); got != ":0" {
		t.Fatalf("source DBSIZE: %s", got)
	}
	d := testutil.MustDial(t, daddr)
	if got := d.DoS("DBSIZE"); got != ":"+strconv.Itoa(workers*per) {
		t.Fatalf("target DBSIZE: %s", got)
	}
	if n := src.MigrateCached(); n != 1 {
		t.Fatalf("cached: %d, want 1 (one per target)", n)
	}
}

// BenchmarkRedactArgs measures redactArgs, which SLOWLOG recording runs for
// every command, on commands with nothing to redact: the MIGRATE case added
// to its switch must not slow the common path.
func BenchmarkRedactArgs(b *testing.B) {
	s, _ := testutil.StartServer(b, nil)
	for _, name := range []string{"get", "set"} {
		cmd := s.LookupCommand(name)
		args := [][]byte{[]byte(name), []byte("key"), []byte("value")}
		b.Run(name, func(b *testing.B) {
			for b.Loop() {
				_ = server.RedactArgs(cmd, args)
			}
		})
	}
}

// TestMigrate_WorksAfterFailedShutdown checks that a SHUTDOWN whose save
// fails lets MIGRATE connect again: shutdown stops new MIGRATE connections
// while it waits, and must resume them when it gives up.
func TestMigrate_WorksAfterFailedShutdown(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	_, saddr := testutil.StartServer(t, func(c *config.Config) { c.Dir = dir })
	_, daddr := testutil.StartServer(t, nil)
	host, port, _ := net.SplitHostPort(daddr)
	s := testutil.MustDial(t, saddr)
	// The save cannot create its temporary file once the directory is gone.
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	testutil.RunScript(t, s, []testutil.Step{
		testutil.S("-ERR Errors trying to SHUTDOWN. Check logs.", "SHUTDOWN", "SAVE"),
		testutil.S("+OK", "SET", "k", "v"),
		testutil.S("+OK", "MIGRATE", host, port, "k", "0", "1000"),
	})
}
