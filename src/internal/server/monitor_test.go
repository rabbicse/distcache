// Integration tests for MONITOR: the formatted feed other clients' commands
// appear in, its argument redaction and hidden sessions, and the helpers the
// web console uses (KeyPositions, Monitors). The monitor is an in-process
// session; commands come over TCP so the client address is real.
package server_test

import (
	"regexp"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/server"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// monitorLine matches "+<unix>.<micros> [<db> <addr>] <args...>" where %s is
// the already-quoted argument text.
func monitorLine(t *testing.T, addrRe, args string) *regexp.Regexp {
	t.Helper()
	return regexp.MustCompile(`^\+\d+\.\d{6} \[0 ` + addrRe + `\] ` + regexp.QuoteMeta(args) + `$`)
}

func TestMonitor_SeesOtherClientsCommands(t *testing.T) {
	s, addr := testutil.StartServer(t, nil)
	mon := s.NewSession()
	t.Cleanup(mon.Close)
	expectReply(t, mon, "+OK", "MONITOR")
	expectReply(t, mon, "+OK", "MONITOR") // idempotent

	c := testutil.MustDial(t, addr)
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S("+OK", "SET", "k", "v"),
		testutil.S("+OK", "SET", "q", `a"b\c`),
		testutil.S(`"v"`, "GET", "k"),
	})
	re := `127\.0\.0\.1:\d+`
	for _, args := range []string{`"SET" "k" "v"`, `"SET" "q" "a\"b\\c"`, `"GET" "k"`} {
		got := sessionPush(t, mon)
		if !monitorLine(t, re, args).MatchString(got) {
			t.Fatalf("monitor line: got %s, want a line ending in %s", got, args)
		}
	}
	// Commands run inside a script are reported with the "lua" source.
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S("+OK", "EVAL", `return redis.call('set', 'x', '1')`, "0"),
	})
	// EVAL is flagged skip_monitor in Redis: only the script's own commands
	// are reported, with the "lua" source.
	if got := sessionPush(t, mon); !monitorLine(t, `lua`, `"set" "x" "1"`).MatchString(got) {
		t.Fatalf("script command line: got %s", got)
	}
	// Admin commands such as CONFIG are not echoed.
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S("+OK", "CONFIG", "SET", "maxmemory", "0"),
		testutil.S("+PONG", "PING"),
	})
	if got := sessionPush(t, mon); !monitorLine(t, re, `"PING"`).MatchString(got) {
		t.Fatalf("after CONFIG: got %s, want the PING line only", got)
	}
}

func TestMonitor_OverTCP(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	mon := testutil.MustDial(t, addr)
	testutil.RunScript(t, mon, []testutil.Step{testutil.S("+OK", "MONITOR")})
	c := testutil.MustDial(t, addr)
	testutil.RunScript(t, c, []testutil.Step{testutil.S(":1", "INCR", "n")})
	v, err := mon.Read()
	if err != nil {
		t.Fatal(err)
	}
	if got := testutil.Render(v, false); !monitorLine(t, `127\.0\.0\.1:\d+`, `"INCR" "n"`).MatchString(got) {
		t.Fatalf("got %s, want an INCR line", got)
	}
}

// monitorPrefix matches the "<unix.micro> [<db> <addr>] " start of a line.
var monitorPrefix = regexp.MustCompile(`^\d+\.\d+ \[\d+ [^\]]*\] `)

// startMonitor connects to addr, enters MONITOR and returns a function that
// reads the stripped lines up to and including the next `"PING"` sentinel.
func startMonitor(t *testing.T, addr string) func() []string {
	t.Helper()
	m := testutil.MustDial(t, addr)
	if v, err := m.Do("MONITOR"); err != nil || string(v.Str) != "OK" {
		t.Fatalf("MONITOR: %v %v", v, err)
	}
	type item struct {
		line string
		err  error
	}
	ch := make(chan item, 64)
	go func() {
		for {
			v, err := m.Read()
			if err != nil {
				ch <- item{err: err}
				return
			}
			ch <- item{line: monitorPrefix.ReplaceAllString(string(v.Str), "")}
		}
	}()
	return func() []string {
		t.Helper()
		var out []string
		deadline := time.After(2 * time.Second)
		for {
			select {
			case it := <-ch:
				if it.err != nil {
					t.Fatalf("monitor read: %v", it.err)
				}
				out = append(out, it.line)
				if it.line == `"PING"` {
					return out
				}
			case <-deadline:
				t.Fatalf("no PING sentinel; got %q", out)
			}
		}
	}
}

// TestMonitor_RedactsLikeRedis84 pins MONITOR's argument redaction to what
// Redis 8.4.8 printed on 2026-12-04 for the same commands.
func TestMonitor_RedactsLikeRedis84(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	next := startMonitor(t, addr)
	c := testutil.MustDial(t, addr)
	for _, tc := range redactionCases {
		_, _ = c.Do(tc.send...)
		_, _ = c.Do("PING")
		lines := next()
		if len(lines) < 2 || lines[len(lines)-2] != tc.want {
			t.Errorf("%v: got %q, want %s before the sentinel", tc.send, lines, tc.want)
		}
	}
}

// redactionCases are the commands and the lines Redis 8.4.8 showed for them.
var redactionCases = []struct {
	send []string
	want string
}{
	{[]string{"AUTH", "secret"}, `"AUTH" "(redacted)"`},
	{[]string{"AUTH", "default", "secret"}, `"AUTH" "(redacted)" "(redacted)"`},
	{[]string{"HELLO", "3", "AUTH", "default", "secret"}, `"HELLO" "3" "AUTH" "(redacted)" "(redacted)"`},
	{[]string{"HELLO", "2"}, `"HELLO" "2"`},
	{[]string{"HELLO", "3", "SETNAME", "n1", "AUTH", "default", "secret"}, `"HELLO" "3" "SETNAME" "n1" "AUTH" "(redacted)" "(redacted)"`},
	{[]string{"hello", "3", "auth", "default", "secret"}, `"hello" "3" "auth" "(redacted)" "(redacted)"`},
}

// TestMonitor_AuthStillAuthenticates checks redaction touches only the copy
// fed to monitors: the real password still logs the client in.
func TestMonitor_AuthStillAuthenticates(t *testing.T) {
	_, addr := testutil.StartServer(t, func(c *config.Config) { _ = c.Set("requirepass", "hunter2", true) })
	c := testutil.MustDial(t, addr)
	if got := c.DoS("AUTH", "hunter2"); got != "+OK" {
		t.Fatalf("AUTH = %q, want +OK", got)
	}
	if got := c.DoS("PING"); got != "+PONG" {
		t.Fatalf("PING after AUTH = %q", got)
	}
}

// TestMonitor_SkipsAdminClientSubcommands checks the CLIENT subcommands
// Redis 8.4.8 keeps out of MONITOR, and the ones it shows.
func TestMonitor_SkipsAdminClientSubcommands(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	next := startMonitor(t, addr)
	c := testutil.MustDial(t, addr)
	runClientCases(t, c, next)
}

// runClientCases sends the hidden then the shown CLIENT subcommands on c and
// requires the monitor to have printed exactly the shown ones plus PING.
func runClientCases(t *testing.T, c *testutil.Client, next func() []string) {
	t.Helper()
	hidden := [][]string{{"CLIENT", "LIST"}, {"CLIENT", "KILL", "ID", "99999"}, {"CLIENT", "NO-EVICT", "on"}, {"CLIENT", "PAUSE", "1"}, {"CLIENT", "UNPAUSE"}, {"CLIENT", "UNBLOCK", "99999"}}
	shown := []string{`"CLIENT" "ID"`, `"CLIENT" "GETNAME"`, `"CLIENT" "SETNAME" "x"`, `"CLIENT" "INFO"`}
	for _, h := range hidden {
		_, _ = c.Do(h...)
	}
	for _, s := range shown {
		var args []string
		for _, f := range regexp.MustCompile(`"([^"]*)"`).FindAllStringSubmatch(s, -1) {
			args = append(args, f[1])
		}
		_, _ = c.Do(args...)
	}
	_, _ = c.Do("PING")
	got := next()
	want := append(append([]string(nil), shown...), `"PING"`)
	if len(got) != len(want) {
		t.Fatalf("lines = %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("lines = %q, want %q", got, want)
		}
	}
}

// TestMonitor_HiddenSessionNotFed: a session with SetMonitorHidden(true)
// runs SET a 1, including inside MULTI/EXEC; MONITOR sees neither. After
// SetMonitorHidden(false), SET b 2 appears.
func TestMonitor_HiddenSessionNotFed(t *testing.T) {
	srv, addr := testutil.StartServer(t, nil)
	next := startMonitor(t, addr)
	ss := srv.NewSession()
	defer ss.Close()
	ss.SetMonitorHidden(true)
	for _, cmd := range [][]string{{"SET", "a", "1"}, {"MULTI"}, {"SET", "m", "1"}, {"EXEC"}} {
		if _, err := ss.Exec(cmd...); err != nil {
			t.Fatal(err)
		}
	}
	ss.SetMonitorHidden(false)
	if _, err := ss.Exec("SET", "b", "2"); err != nil {
		t.Fatal(err)
	}
	c := testutil.MustDial(t, addr)
	_, _ = c.Do("PING")
	got := next()
	// The session's own MULTI/SET/EXEC after unhiding are not run, so only
	// SET b 2 and the sentinel remain.
	want := []string{`"SET" "b" "2"`, `"PING"`}
	if len(got) != len(want) || got[0] != want[0] {
		t.Fatalf("lines = %q, want %q", got, want)
	}
}

// TestMonitor_DifferentialRedis runs the redaction and CLIENT cases against
// a real Redis when testutil.StartRedis provides one (skips otherwise; not
// parallel) and requires DistCache's stripped lines to equal Redis's.
func TestMonitor_DifferentialRedis(t *testing.T) {
	raddr, ok := testutil.StartRedis(t)
	if !ok {
		t.Skip("no real Redis available")
	}
	_, daddr := testutil.StartServer(t, nil)
	for _, addr := range []string{raddr, daddr} {
		next := startMonitor(t, addr)
		c := testutil.MustDial(t, addr)
		for _, tc := range redactionCases {
			_, _ = c.Do(tc.send...)
			_, _ = c.Do("PING")
			lines := next()
			if len(lines) < 2 || lines[len(lines)-2] != tc.want {
				t.Errorf("%s %v: got %q, want %s", addr, tc.send, lines, tc.want)
			}
		}
		c2 := testutil.MustDial(t, addr)
		runClientCases(t, c2, next)
	}
}

// TestKeyPositions covers SET k v -> [1], MSET a 1 b 2 -> [1 3], GET (wrong
// arity) -> nil, NOPE x -> nil, and that CommandKeyCount agrees.
func TestKeyPositions(t *testing.T) {
	s := server.New(config.Default(), nil)
	cases := []struct {
		args []string
		want []int
	}{
		{[]string{"SET", "k", "v"}, []int{1}},
		{[]string{"MSET", "a", "1", "b", "2"}, []int{1, 3}},
		{[]string{"GET"}, nil},
		{[]string{"NOPE", "x"}, nil},
	}
	for _, tc := range cases {
		got := s.KeyPositions(tc.args)
		if len(got) != len(tc.want) {
			t.Fatalf("KeyPositions(%v) = %v, want %v", tc.args, got, tc.want)
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Fatalf("KeyPositions(%v) = %v, want %v", tc.args, got, tc.want)
			}
		}
		if n := s.CommandKeyCount(tc.args); n != len(tc.want) {
			t.Errorf("CommandKeyCount(%v) = %d, want %d", tc.args, n, len(tc.want))
		}
	}
}

// TestMonitors counts 0, then 1 after MONITOR on a session, then 0 after
// that session's Close.
func TestMonitors(t *testing.T) {
	s := server.New(config.Default(), nil)
	if n := s.Monitors(); n != 0 {
		t.Fatalf("Monitors() = %d, want 0", n)
	}
	ss := s.NewSession()
	defer ss.Close()
	if _, err := ss.Exec("MONITOR"); err != nil {
		t.Fatal(err)
	}
	if n := s.Monitors(); n != 1 {
		t.Fatalf("Monitors() = %d, want 1", n)
	}
	ss.Close()
	if n := s.Monitors(); n != 0 {
		t.Fatalf("Monitors() after Close = %d, want 0", n)
	}
}

// TestMonitor_HiddenSessionScriptNotFed: redis.call commands run by a hidden
// session's EVAL stay out of MONITOR, while a normal session's show up with
// the lua source.
func TestMonitor_HiddenSessionScriptNotFed(t *testing.T) {
	srv, addr := testutil.StartServer(t, nil)
	next := startMonitor(t, addr)
	ss := srv.NewSession()
	defer ss.Close()
	script := "return redis.call('SET','x',1)"
	ss.SetMonitorHidden(true)
	if _, err := ss.Exec("EVAL", script, "0"); err != nil {
		t.Fatal(err)
	}
	ss.SetMonitorHidden(false)
	if _, err := ss.Exec("EVAL", script, "0"); err != nil {
		t.Fatal(err)
	}
	c := testutil.MustDial(t, addr)
	_, _ = c.Do("PING")
	got := next()
	want := []string{`"SET" "x" "1"`, `"PING"`}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("lines = %q, want %q", got, want)
	}
}
