// Integration tests: distcache-cli's Main against an in-process DistCache
// started with testutil.StartServer, covering one-shot commands, -r, -x,
// -X, -e, authentication, --pipe, --scan, the key tools, streaming
// (MONITOR, SUBSCRIBE) and the interactive loop with piped input.

package cli

import (
	"bytes"
	"io"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/server"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// syncBuffer is a bytes.Buffer safe for a writer and a polling reader.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

// Write appends p.
func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

// String returns the contents so far.
func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// result is one finished run of Main.
type result struct {
	stdout, stderr string
	status         int
}

// hostPort splits addr into -h and -p arguments.
func hostPort(t *testing.T, addr string) []string {
	t.Helper()
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	return []string{"-h", host, "-p", port}
}

// runCLI runs Main against addr with stdin and the given arguments.
func runCLI(t *testing.T, addr, stdin string, args ...string) result {
	t.Helper()
	return runCLIEnv(t, Env{Stdin: strings.NewReader(stdin)}, append(hostPort(t, addr), args...)...)
}

// runCLIEnv runs Main with env (stdout/stderr are captured).
func runCLIEnv(t *testing.T, env Env, args ...string) result {
	t.Helper()
	var stdout, stderr syncBuffer
	env.Stdout, env.Stderr = &stdout, &stderr
	if env.Stdin == nil {
		env.Stdin = strings.NewReader("")
	}
	status := Main(args, env)
	return result{stdout.String(), stderr.String(), status}
}

// startServer starts DistCache and returns its address and a client.
func startServer(t *testing.T, mutate func(*config.Config)) (string, *testutil.Client) {
	t.Helper()
	_, addr := testutil.StartServer(t, mutate)
	return addr, testutil.MustDial(t, addr)
}

// waitFor polls cond for up to five seconds.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestOneShot(t *testing.T) {
	addr, _ := startServer(t, nil)
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"ping", []string{"PING"}, "PONG\n"},
		{"set", []string{"SET", "k", "v"}, "OK\n"},
		{"get raw", []string{"GET", "k"}, "v\n"},
		{"get formatted", []string{"--no-raw", "GET", "k"}, "\"v\"\n"},
		{"nil raw", []string{"GET", "missing"}, "\n"},
		{"nil formatted", []string{"--no-raw", "GET", "missing"}, "(nil)\n"},
		{"integer", []string{"--no-raw", "STRLEN", "k"}, "(integer) 1\n"},
		{"csv", []string{"--csv", "MGET", "k", "missing"}, "\"v\",NULL\n"},
		{"json resp3 map", []string{"--json", "CONFIG", "GET", "databases"}, "{\"databases\":\"16\"}\n"},
		{"resp3 map formatted", []string{"-3", "--no-raw", "CONFIG", "GET", "databases"}, "1# \"databases\" => \"16\"\n"},
		{"error raw", []string{"FOO"}, "ERR unknown command 'FOO', with args beginning with: \n\n"},
		{"select db", []string{"-n", "2", "SET", "dbkey", "x"}, "OK\n"},
		{"db isolation", []string{"GET", "dbkey"}, "\n"},
		{"db 2", []string{"-n", "2", "GET", "dbkey"}, "x\n"},
		{"uri db", []string{"-u", "redis://" + addr + "/2", "GET", "dbkey"}, "x\n"},
		{"distcache uri", []string{"-u", "distcache://" + addr + "/2", "GET", "dbkey"}, "x\n"},
		{"name", []string{"--name", "cli-test", "CLIENT", "GETNAME"}, "cli-test\n"},
		{"quoted input", []string{"--quoted-input", "ECHO", `"a\tb"`}, "a\tb\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := runCLI(t, addr, "", tt.args...)
			if r.stdout != tt.want || r.status != 0 {
				t.Errorf("stdout %q status %d stderr %q, want %q", r.stdout, r.status, r.stderr, tt.want)
			}
		})
	}
}

func TestInfoPrintsRaw(t *testing.T) {
	addr, _ := startServer(t, nil)
	r := runCLI(t, addr, "", "--no-raw", "INFO", "server")
	if !strings.HasPrefix(r.stdout, "# Server\r\n") || strings.HasPrefix(r.stdout, "\"") {
		t.Errorf("INFO should print raw text, got %q", r.stdout[:min(40, len(r.stdout))])
	}
}

func TestRepeatAndInterval(t *testing.T) {
	addr, _ := startServer(t, nil)
	start := time.Now()
	r := runCLI(t, addr, "", "-r", "3", "-i", "0.05", "INCR", "counter")
	if r.stdout != "1\n2\n3\n" {
		t.Errorf("got %q", r.stdout)
	}
	if time.Since(start) < 100*time.Millisecond {
		t.Errorf("-i 0.05 between 3 runs took only %v", time.Since(start))
	}
	r = runCLI(t, addr, "", "-r", "2", "--raw", "-D", "X", "PING")
	if r.stdout != "PONGXPONGX" {
		t.Errorf("-D: %q", r.stdout)
	}
}

func TestStdinArguments(t *testing.T) {
	addr, c := startServer(t, nil)
	if r := runCLI(t, addr, "line1\nline2\n", "-x", "SET", "fromstdin"); r.stdout != "OK\n" {
		t.Fatalf("-x: %+v", r)
	}
	if got := c.DoS("GET", "fromstdin"); got != strconv.Quote("line1\nline2\n") {
		t.Errorf("value %s", got)
	}
	if r := runCLI(t, addr, "payload", "-x", "ECHO"); r.stdout != "payload\n" {
		t.Errorf("-x as only argument: %q", r.stdout)
	}
	if r := runCLI(t, addr, "tagged", "-X", "TAG", "SET", "tagkey", "TAG"); r.stdout != "OK\n" {
		t.Fatalf("-X: %+v", r)
	}
	if got := c.DoS("GET", "tagkey"); got != `"tagged"` {
		t.Errorf("-X value %s", got)
	}
	r := runCLI(t, addr, "x", "-X", "NOPE", "ECHO", "a")
	if r.status != 1 || !strings.Contains(r.stderr, "NOPE") {
		t.Errorf("missing tag: %+v", r)
	}
}

func TestExitOnError(t *testing.T) {
	addr, _ := startServer(t, nil)
	r := runCLI(t, addr, "", "-e", "FOO")
	if r.status != 1 || r.stdout != "" || r.stderr != "ERR unknown command 'FOO', with args beginning with: \n" {
		t.Errorf("-e error: %+v", r)
	}
	if r := runCLI(t, addr, "", "-e", "PING"); r.status != 0 || r.stdout != "PONG\n" {
		t.Errorf("-e ok: %+v", r)
	}
	if r := runCLI(t, addr, "", "FOO"); r.status != 0 {
		t.Errorf("without -e an error reply exits 0: %+v", r)
	}
}

func TestConnectionRefused(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close() // nothing listens on addr from now on
	r := runCLI(t, addr, "", "PING")
	want := "Could not connect to DistCache at " + addr + ": Connection refused\n"
	if r.status != 1 || r.stderr != want {
		t.Errorf("got %+v, want stderr %q", r, want)
	}
}

func TestAuthentication(t *testing.T) {
	addr, _ := startServer(t, func(c *config.Config) {
		if err := c.Set("requirepass", "s3cret", true); err != nil {
			t.Fatal(err)
		}
	})
	r := runCLI(t, addr, "", "-a", "s3cret", "PING")
	if r.stdout != "PONG\n" || r.stderr != authWarning+"\n" {
		t.Errorf("-a: %+v", r)
	}
	r = runCLI(t, addr, "", "-a", "s3cret", "--no-auth-warning", "PING")
	if r.stdout != "PONG\n" || r.stderr != "" {
		t.Errorf("--no-auth-warning: %+v", r)
	}
	r = runCLI(t, addr, "", "-u", "redis://:s3cret@"+addr, "PING")
	if r.stdout != "PONG\n" || r.stderr != authWarning+"\n" {
		t.Errorf("-u: %+v", r)
	}
	r = runCLI(t, addr, "", "--user", "default", "--pass", "s3cret", "PING")
	if r.stdout != "PONG\n" {
		t.Errorf("--user/--pass: %+v", r)
	}
	for _, name := range []string{"DISTCACHECLI_AUTH", "REDISCLI_AUTH"} {
		env := Env{Getenv: func(k string) string {
			if k == name {
				return "s3cret"
			}
			return ""
		}}
		r = runCLIEnv(t, env, append(hostPort(t, addr), "PING")...)
		if r.stdout != "PONG\n" || r.stderr != "" {
			t.Errorf("%s: %+v", name, r)
		}
	}
	r = runCLI(t, addr, "", "-a", "wrong", "--no-auth-warning", "PING")
	if !strings.HasPrefix(r.stderr, "AUTH failed: WRONGPASS") || !strings.HasPrefix(r.stdout, "NOAUTH") {
		t.Errorf("wrong password: %+v", r)
	}
	r = runCLI(t, addr, "s3cret\n", "--askpass", "PING")
	if !strings.HasSuffix(r.stdout, "PONG\n") || !strings.HasPrefix(r.stdout, "Please input password: ") {
		t.Errorf("--askpass: %+v", r)
	}
}

func TestPipe(t *testing.T) {
	addr, c := startServer(t, nil)
	input := "SET a 1\r\n*3\r\n$3\r\nSET\r\n$1\r\nb\r\n$1\r\n2\r\nFOO\r\nINCR a\n"
	r := runCLI(t, addr, input, "--pipe")
	wantOut := "All data transferred. Waiting for the last reply...\nLast reply received from server.\nerrors: 1, replies: 4\n"
	if r.stdout != wantOut || r.status != 1 {
		t.Errorf("stdout %q status %d", r.stdout, r.status)
	}
	if r.stderr != "ERR unknown command 'FOO', with args beginning with: \n" {
		t.Errorf("stderr %q", r.stderr)
	}
	if got := c.DoS("MGET", "a", "b"); got != `*["2", "2"]` {
		t.Errorf("data: %s", got)
	}
	r = runCLI(t, addr, "", "--pipe")
	if r.status != 0 || !strings.HasSuffix(r.stdout, "errors: 0, replies: 0\n") {
		t.Errorf("empty pipe: %+v", r)
	}
	var big strings.Builder
	for i := range 20000 {
		big.WriteString("SET key:" + strconv.Itoa(i) + " v\r\n")
	}
	r = runCLI(t, addr, big.String(), "--pipe")
	if r.status != 0 || !strings.HasSuffix(r.stdout, "errors: 0, replies: 20000\n") {
		t.Errorf("bulk pipe: %+v", r)
	}
}

func TestScan(t *testing.T) {
	addr, c := startServer(t, nil)
	for i := range 25 {
		mustDo(t, c, "SET", "user:"+strconv.Itoa(i), "x")
	}
	mustDo(t, c, "SET", "other", "x")
	mustDo(t, c, "SET", "bin\x01key", "x")
	r := runCLI(t, addr, "", "--scan", "--pattern", "user:*", "--count", "5")
	keys := strings.Split(strings.TrimSuffix(r.stdout, "\n"), "\n")
	sort.Strings(keys)
	if len(keys) != 25 || keys[0] != "user:0" {
		t.Errorf("got %d keys: %q", len(keys), keys)
	}
	r = runCLI(t, addr, "", "--scan", "--quoted-pattern", `"bin\x01*"`)
	if r.stdout != "bin\x01key\n" {
		t.Errorf("raw binary key: %q", r.stdout)
	}
	r = runCLI(t, addr, "", "--no-raw", "--scan", "--pattern", "bin*")
	if r.stdout != "\"bin\\x01key\"\n" {
		t.Errorf("quoted binary key: %q", r.stdout)
	}
}

// mustDo runs a setup command and reports a failure or an error reply.
func mustDo(t *testing.T, c *testutil.Client, args ...string) {
	t.Helper()
	v, err := c.Do(args...)
	if err != nil || v.Type == '-' {
		t.Errorf("%q: %v %s", args, err, v.Str)
	}
}

// keyToolData loads one key of each type.
func keyToolData(t *testing.T, c *testutil.Client) {
	mustDo(t, c, "SET", "str", "hello")
	mustDo(t, c, "SET", "bigstr", strings.Repeat("x", 300))
	mustDo(t, c, "RPUSH", "mylist", "a", "b", "c", "d", "e")
	mustDo(t, c, "HSET", "myhash", "f1", "v1", "f2", "v2", "f3", "v3")
	mustDo(t, c, "SADD", "myset", "a", "b")
	mustDo(t, c, "ZADD", "myzset", "1", "a", "2", "b", "3", "c", "4", "d")
	mustDo(t, c, "XADD", "mystream", "1-1", "f", "v")
}

func TestBigKeys(t *testing.T) {
	addr, c := startServer(t, nil)
	keyToolData(t, c)
	r := runCLI(t, addr, "", "--bigkeys")
	for _, want := range []string{
		"# Scanning the entire keyspace to find biggest keys as well as\n",
		"-------- summary -------\n\nSampled 7 keys in the keyspace!\n",
		"Total key length in bytes is 40 (avg len 5.71)\n",
		"Biggest   list found \"mylist\" has 5 items\n",
		"Biggest   hash found \"myhash\" has 3 fields\n",
		"Biggest stream found \"mystream\" has 1 entries\n",
		"Biggest string found \"bigstr\" has 300 bytes\n",
		"Biggest    set found \"myset\" has 2 members\n",
		"Biggest   zset found \"myzset\" has 4 members\n",
		"2 strings with 305 bytes (28.57% of keys, avg size 152.50)\n",
		"1 lists with 5 items (14.29% of keys, avg size 5.00)\n",
	} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("missing %q in:\n%s", want, r.stdout)
		}
	}
	r = runCLI(t, addr, "", "--memkeys")
	if !strings.Contains(r.stdout, "Biggest string found \"bigstr\" has ") || !strings.Contains(r.stdout, "1 lists with ") {
		t.Errorf("memkeys:\n%s", r.stdout)
	}
	r = runCLI(t, addr, "", "--keystats")
	for _, want := range []string{"Keys sampled: 7\n", "--- Top 10 key sizes ---\n", "list       mylist has 5 items\n", "Key size Percentile Total keys\n"} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("keystats missing %q in:\n%s", want, r.stdout)
		}
	}
}

func TestEvalFile(t *testing.T) {
	addr, _ := startServer(t, nil)
	script := filepath.Join(t.TempDir(), "s.lua")
	if err := os.WriteFile(script, []byte("return {KEYS[1], KEYS[2], ARGV[1]}"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := runCLI(t, addr, "", "--eval", script, "k1", "k2", ",", "a1")
	if r.stdout != "k1\nk2\na1\n" {
		t.Errorf("got %+v", r)
	}
	r = runCLI(t, addr, "", "--eval", script+".missing")
	if r.status != 1 || r.stderr != "Can't open file '"+script+".missing': No such file or directory\n" {
		t.Errorf("missing file: %+v", r)
	}
}

func TestLatencyOneShot(t *testing.T) {
	addr, _ := startServer(t, nil)
	r := runCLI(t, addr, "", "--latency", "-i", "0.2")
	fields := strings.Fields(r.stdout)
	if len(fields) != 4 || r.status != 0 {
		t.Fatalf("got %+v", r)
	}
	if n, err := strconv.Atoi(fields[3]); err != nil || n < 5 {
		t.Errorf("samples %q", fields[3])
	}
}

func TestIntrinsicLatency(t *testing.T) {
	r := runCLIEnv(t, Env{}, "--intrinsic-latency", "1")
	if r.status != 0 || !strings.Contains(r.stdout, " total runs (avg latency: ") || !strings.Contains(r.stdout, "Worst run took ") {
		t.Errorf("got %+v", r)
	}
}

// streamUntil runs Main in the background in interactive mode with an
// interrupt channel, waits until stdout contains want, presses Ctrl-C and
// returns the final output.
func streamUntil(t *testing.T, addr, stdin string, trigger func(), want string, args ...string) result {
	t.Helper()
	pr, pw := io.Pipe()
	interrupts := make(chan os.Signal, 1)
	var stdout, stderr syncBuffer
	done := make(chan int, 1)
	go func() {
		done <- Main(append(hostPort(t, addr), args...), Env{
			Stdin: pr, Stdout: &stdout, Stderr: &stderr,
			CatchInterrupts: func() <-chan os.Signal { return interrupts },
		})
	}()
	if _, err := io.WriteString(pw, stdin); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "stream to start", func() bool { return strings.Count(stdout.String(), "\n") >= 1 })
	trigger()
	waitFor(t, want, func() bool { return strings.Contains(stdout.String(), want) })
	interrupts <- os.Interrupt
	if _, err := io.WriteString(pw, "PING\nquit\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case status := <-done:
		return result{stdout.String(), stderr.String(), status}
	case <-time.After(5 * time.Second):
		t.Fatalf("interactive session did not end; stdout %q", stdout.String())
	}
	return result{}
}

func TestMonitorInteractive(t *testing.T) {
	addr, c := startServer(t, nil)
	r := streamUntil(t, addr, "MONITOR\n", func() { mustDo(t, c, "SET", "watched", "value") }, `"SET" "watched" "value"`)
	if !strings.HasPrefix(r.stdout, "OK\n") || !strings.HasSuffix(r.stdout, "PONG\n") {
		t.Errorf("got %q", r.stdout)
	}
}

func TestSubscribeInteractive(t *testing.T) {
	addr, c := startServer(t, nil)
	for _, tc := range []struct{ subscribe, publish, kind string }{
		{"SUBSCRIBE ch", "PUBLISH", "message"},
		{"PSUBSCRIBE c*", "PUBLISH", "pmessage"},
		{"SSUBSCRIBE ch", "SPUBLISH", "smessage"},
	} {
		r := streamUntil(t, addr, tc.subscribe+"\n", func() {
			waitFor(t, "subscription", func() bool {
				v, _ := c.Do(tc.publish, "ch", "hello")
				return v.Int > 0
			})
		}, "hello", "--no-raw")
		if !strings.Contains(r.stdout, "1) \""+tc.kind+"\"\n") || !strings.HasSuffix(r.stdout, "PONG\n") {
			t.Errorf("%s: %q", tc.subscribe, r.stdout)
		}
	}
}

// TestSubscribeOneShot: a one-shot stream ends when the connection does.
func TestSubscribeOneShot(t *testing.T) {
	s, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	var stdout, stderr syncBuffer
	done := make(chan int, 1)
	go func() {
		done <- Main(append(hostPort(t, addr), "SUBSCRIBE", "news"), Env{Stdin: strings.NewReader(""), Stdout: &stdout, Stderr: &stderr})
	}()
	waitFor(t, "subscription", func() bool {
		v, _ := c.Do("PUBLISH", "news", "flash")
		return v.Int > 0
	})
	waitFor(t, "message", func() bool { return strings.Contains(stdout.String(), "flash") })
	if got := stdout.String(); !strings.HasPrefix(got, "subscribe\nnews\n1\nmessage\nnews\nflash\n") {
		t.Errorf("got %q", got)
	}
	_ = s.Shutdown(false)
	select {
	case status := <-done:
		if status != 1 {
			t.Errorf("status %d", status)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("stream did not end with the server")
	}
}

func TestInteractivePiped(t *testing.T) {
	addr, _ := startServer(t, nil)
	input := strings.Join([]string{
		"PING",
		"",
		"FOO",
		`set "unbalanced`,
		"3 INCR n",
		"0 PING",
		"SELECT 1",
		"SET in1 yes",
		":set nohints",
		"help get",
		"quit",
		"PING",
	}, "\n") + "\n"
	r := runCLI(t, addr, input, "--no-raw")
	want := "PONG\n" +
		"(error) ERR unknown command 'FOO', with args beginning with: \n" +
		"Invalid argument(s)\n" +
		"(integer) 1\n(integer) 2\n(integer) 3\n" +
		"Invalid redis-cli repeat command option value.\n" +
		"OK\nOK\n" +
		"\r\n  \x1b[1mGET\x1b[0m \x1b[90mkey\x1b[0m\r\n  \x1b[33msummary:\x1b[0m Returns the string value of a key.\r\n" +
		"  \x1b[33msince:\x1b[0m 1.0.0\r\n  \x1b[33mgroup:\x1b[0m string\r\n\r\n"
	if r.stdout != want || r.status != 0 {
		t.Errorf("got\n%q\nwant\n%q", r.stdout, want)
	}
	if r := runCLI(t, addr, "-1 PING\n"); r.stdout != "Invalid redis-cli repeat command option value.\n" {
		t.Errorf("negative repeat: %q", r.stdout)
	}
}

func TestInteractiveNotConnected(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close() // nothing listens on addr from now on
	r := runCLI(t, addr, "PING\nPING\n")
	msg := "Could not connect to DistCache at " + addr + ": Connection refused\n"
	if r.stderr != strings.Repeat(msg, 3) || r.status != 0 {
		t.Errorf("got %+v", r)
	}
}

// TestInteractiveReconnect: after the server drops the connection the next
// command reconnects and is retried, like redis-cli.
func TestInteractiveReconnect(t *testing.T) {
	addr, c := startServer(t, nil)
	input := "CLIENT SETNAME victim\nPING\n"
	pr, pw := io.Pipe()
	var stdout, stderr syncBuffer
	done := make(chan int, 1)
	go func() {
		done <- Main(hostPort(t, addr), Env{Stdin: pr, Stdout: &stdout, Stderr: &stderr})
	}()
	if _, err := io.WriteString(pw, input); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "PONG", func() bool { return strings.Contains(stdout.String(), "PONG") })
	v, err := c.Do("CLIENT", "KILL", "TYPE", "normal", "SKIPME", "yes")
	if err != nil || v.Int != 1 {
		t.Fatalf("CLIENT KILL: %v %+v", err, v)
	}
	if _, err := io.WriteString(pw, "ECHO again\nquit\n"); err != nil {
		t.Fatal(err)
	}
	<-done
	if got := stdout.String(); got != "OK\nPONG\nagain\n" {
		t.Errorf("stdout %q stderr %q", got, stderr.String())
	}
}

func TestPrompt(t *testing.T) {
	addr, _ := startServer(t, nil)
	opts := mustParse(t, false, hostPort(t, addr)...)
	c := &CLI{opts: opts, conn: NewConn(opts, io.Discard)}
	if got := c.prompt(); got != "not connected> " {
		t.Errorf("disconnected: %q", got)
	}
	if err := c.conn.Connect(); err != nil {
		t.Fatal(err)
	}
	defer c.conn.Close()
	if got := c.prompt(); got != addr+"> " {
		t.Errorf("connected: %q", got)
	}
	for _, args := range [][]string{{"SELECT", "3"}, {"MULTI"}} {
		v, err := c.conn.Do(args...)
		if err != nil {
			t.Fatal(err)
		}
		c.conn.Track(args, v)
	}
	if got := c.prompt(); got != addr+"[3](TX)> " {
		t.Errorf("db 3 in MULTI: %q", got)
	}
	v, _ := c.conn.Do("EXEC")
	c.conn.Track([]string{"EXEC"}, v)
	if got := c.prompt(); got != addr+"[3]> " {
		t.Errorf("after EXEC: %q", got)
	}
}

// TestVersionMatchesServer keeps the client's default version in step
// with the server's; release builds stamp both.
func TestVersionMatchesServer(t *testing.T) {
	if Version != server.Version {
		t.Errorf("cli.Version %q != server.Version %q", Version, server.Version)
	}
}

func TestVersionAndHelp(t *testing.T) {
	r := runCLIEnv(t, Env{}, "--version")
	if r.stdout != "distcache-cli "+Version+"\n" {
		t.Errorf("version %q", r.stdout)
	}
	r = runCLIEnv(t, Env{}, "--help")
	if !strings.Contains(r.stdout, "Usage: distcache-cli [OPTIONS] [cmd [arg [arg ...]]]") || r.status != 0 {
		t.Errorf("help %q", r.stdout)
	}
	r = runCLIEnv(t, Env{}, "--cluster", "info")
	if r.status != 1 || r.stderr != "[ERR] Wrong number of arguments for specified --cluster sub command\n" {
		t.Errorf("--cluster info without a node: %+v", r)
	}
}
