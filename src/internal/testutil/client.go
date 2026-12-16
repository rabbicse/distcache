// Package testutil provides a minimal RESP client and helpers for starting
// DistCache (and optionally a real redis-server) in tests.
package testutil

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/resp"
	"github.com/rabbicse/distcache/src/internal/server"
)

// Client is a synchronous RESP client.
type Client struct {
	Conn net.Conn
	r    *resp.Reader
	w    *bufio.Writer
}

// Dial connects to addr.
func Dial(addr string) (*Client, error) {
	c, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		return nil, err
	}
	r := resp.NewReader(c, 64*1024)
	r.MaxBulkLen = 1 << 40
	return &Client{Conn: c, r: r, w: bufio.NewWriter(c)}, nil
}

// MustDial dials or fails the test.
func MustDial(t testing.TB, addr string) *Client {
	t.Helper()
	c, err := Dial(addr)
	if err != nil {
		t.Fatalf("dial %s: %v", addr, err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// Close closes the connection.
func (c *Client) Close() error { return c.Conn.Close() }

// Send writes a command without reading the reply.
func (c *Client) Send(args ...string) error {
	_, err := c.w.Write(resp.AppendCommandStrings(nil, args...))
	if err != nil {
		return err
	}
	return c.w.Flush()
}

// Read reads one reply.
func (c *Client) Read() (resp.Value, error) {
	_ = c.Conn.SetReadDeadline(time.Now().Add(20 * time.Second))
	return c.r.ReadValue()
}

// maxTestSnapshot bounds the snapshot length ReadSnapshot accepts (1 GiB);
// test snapshots are far smaller.
const maxTestSnapshot = 1 << 30

// ReadSnapshot reads a full-sync snapshot transfer: "$<len>\r\n" followed
// by exactly len payload bytes. Unlike a RESP bulk string the payload has no
// trailing CRLF, so Read cannot be used for it. A non-'$' line (such as an
// error) is returned as an error. Blank keepalive lines, which Redis sends
// while it prepares the snapshot, are skipped.
func (c *Client) ReadSnapshot() ([]byte, error) {
	_ = c.Conn.SetReadDeadline(time.Now().Add(20 * time.Second))
	line := ""
	for line == "" {
		var err error
		if line, err = c.r.ReadLine(); err != nil {
			return nil, err
		}
	}
	n, err := strconv.ParseInt(strings.TrimPrefix(line, "$"), 10, 64)
	if !strings.HasPrefix(line, "$") || err != nil || n < 0 || n > maxTestSnapshot {
		return nil, fmt.Errorf("snapshot header: got %q, want $<len> with len in [0, %d]", line, maxTestSnapshot)
	}
	defer func() { _ = c.Conn.SetReadDeadline(time.Time{}) }() // best-effort reset
	buf := make([]byte, n)
	if _, err := io.ReadFull(c.r.Underlying(), buf); err != nil {
		return nil, err
	}
	return buf, nil
}

// ReadRaw reads exactly n bytes from the client's buffered reader (the one
// Read and ReadSnapshot use), bypassing RESP parsing, with a 20 s deadline
// that is cleared afterwards. It is for reading a replication stream.
func (c *Client) ReadRaw(n int64) ([]byte, error) {
	_ = c.Conn.SetReadDeadline(time.Now().Add(20 * time.Second))
	defer func() { _ = c.Conn.SetReadDeadline(time.Time{}) }() // best-effort reset
	buf := make([]byte, n)
	if _, err := io.ReadFull(c.r.Underlying(), buf); err != nil {
		return nil, err
	}
	return buf, nil
}

// Do sends a command and reads its reply.
func (c *Client) Do(args ...string) (resp.Value, error) {
	if err := c.Send(args...); err != nil {
		return resp.Value{}, err
	}
	return c.Read()
}

// DoS sends a command and renders the reply as a string.
func (c *Client) DoS(args ...string) string {
	v, err := c.Do(args...)
	if err != nil {
		return "IOERR " + err.Error()
	}
	return Render(v, false)
}

// Render formats a reply canonically; sorted sorts aggregate elements
// (top level only) to compare unordered replies.
func Render(v resp.Value, sorted bool) string {
	switch v.Type {
	case '+':
		return "+" + string(v.Str)
	case '-':
		return "-" + string(v.Str)
	case ':':
		return ":" + strconv.FormatInt(v.Int, 10)
	case '$', '=':
		if v.Null {
			return "(nil)"
		}
		return strconv.Quote(string(v.Str))
	case '_':
		return "(nil)"
	case ',':
		return "," + string(v.Str)
	case '#':
		if v.Int == 1 {
			return "#t"
		}
		return "#f"
	case '*', '~', '>', '%':
		if v.Null {
			return "(nil-array)"
		}
		parts := make([]string, len(v.Elems))
		for i, e := range v.Elems {
			parts[i] = Render(e, false)
		}
		if sorted {
			if v.Type == '%' {
				pairs := make([]string, 0, len(parts)/2)
				for i := 0; i+1 < len(parts); i += 2 {
					pairs = append(pairs, parts[i]+"=>"+parts[i+1])
				}
				sort.Strings(pairs)
				parts = pairs
			} else {
				sort.Strings(parts)
			}
		}
		return string(v.Type) + "[" + strings.Join(parts, ", ") + "]"
	}
	return fmt.Sprintf("?%c", v.Type)
}

// Options configures StartServerOpts.
type Options struct {
	// Mutate, when non-nil, adjusts the config before the server is built.
	Mutate func(c *config.Config)
	// Clock, when non-nil, replaces the server's data-path clock before Start.
	Clock func() time.Time
	// Banner, when non-nil, receives what the server prints to standard error
	// at startup (the generated-password banner).
	Banner io.Writer
	// Log, when non-nil, is the server's logger; nil discards logs.
	Log *slog.Logger
	// BeforeStart, when non-nil, runs on the server after it is built and
	// before Start (cluster tests shorten the cluster's delays there).
	BeforeStart func(s *server.Server)
}

// TestNetModeEnv names the environment variable that sets the net-mode of
// every server StartServer and StartServerOpts start: goroutine or epoll
// (Linux; elsewhere the server falls back to goroutine).
const TestNetModeEnv = "DISTCACHE_TEST_NET_MODE"

// StartServer starts an in-process DistCache on a random port and returns
// its address. mutate can adjust the config.
func StartServer(t testing.TB, mutate func(c *config.Config)) (*server.Server, string) {
	t.Helper()
	return StartServerOpts(t, Options{Mutate: mutate})
}

// StartServerOpts starts an in-process DistCache on a random port configured
// by o and returns it with its address. The server is shut down on cleanup.
func StartServerOpts(t testing.TB, o Options) (*server.Server, string) {
	t.Helper()
	s, err := startServer(t, o)
	if err != nil {
		t.Fatalf("server start: %v", err)
	}
	return s, s.Addr()
}

// StartServerErr starts a server like StartServerOpts but returns the error
// Start failed with instead of failing the test, for tests of startup
// refusals. A server that does start is shut down on cleanup and nil is
// returned.
func StartServerErr(t testing.TB, o Options) error {
	t.Helper()
	_, err := startServer(t, o)
	return err
}

// startServer builds and starts the server for StartServerOpts and
// StartServerErr. It returns Start's error when Start fails before the server
// is ready.
func startServer(t testing.TB, o Options) (*server.Server, error) {
	t.Helper()
	cfg := config.Default()
	cfg.Bind = []string{"127.0.0.1"}
	cfg.Port = 0
	cfg.Dir = t.TempDir()
	cfg.Save = nil
	// Tests drive the server through DEBUG, which is off by default.
	if err := cfg.Set("enable-debug-command", "yes", true); err != nil {
		t.Fatalf("enable-debug-command: %v", err)
	}
	// DISTCACHE_TEST_NET_MODE (goroutine or epoll) runs every test server
	// in that net-mode; Mutate, applied next, can still override it.
	if m := os.Getenv(TestNetModeEnv); m != "" {
		if err := cfg.Set("net-mode", m, true); err != nil {
			t.Fatalf("%s: %v", TestNetModeEnv, err)
		}
	}
	if o.Mutate != nil {
		o.Mutate(cfg)
	}
	s := server.New(cfg, o.Log)
	if o.Clock != nil {
		s.SetClock(o.Clock)
	}
	if o.Banner != nil {
		s.SetBannerOutput(o.Banner)
	}
	if o.BeforeStart != nil {
		o.BeforeStart(s)
	}
	errCh := make(chan error, 1)
	go func() { errCh <- s.Start() }()
	select {
	case <-s.Ready():
	case err := <-errCh:
		if err == nil {
			err = errors.New("server stopped before it was ready")
		}
		return nil, err
	case <-time.After(10 * time.Second):
		t.Fatal("server did not start")
	}
	t.Cleanup(func() {
		// Shutdown does not stop a running BGSAVE or AOF rewrite, and one
		// still writing into cfg.Dir makes t.TempDir's removal fail.
		waitBackgroundIdle(s.Addr(), cfg.RequirePass())
		_ = s.Shutdown(false)
	})
	return s, nil
}

// waitBackgroundIdle polls INFO persistence on addr until no background save
// or AOF rewrite is running, for at most 5 seconds. It is best-effort: if
// the server cannot be reached or refuses INFO it returns at once.
func waitBackgroundIdle(addr, password string) {
	if addr == "" {
		return
	}
	c, err := Dial(addr)
	if err != nil {
		return
	}
	defer func() { _ = c.Close() }() // best-effort: probe connection
	_ = c.Conn.SetDeadline(time.Now().Add(5 * time.Second))
	if password != "" {
		if v, err := c.Do("AUTH", password); err != nil || v.Type == '-' {
			return
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		v, err := c.Do("INFO", "persistence")
		if err != nil || v.Type == '-' {
			return
		}
		info := string(v.Str)
		if strings.Contains(info, "rdb_bgsave_in_progress:0\r\n") &&
			strings.Contains(info, "aof_rewrite_in_progress:0\r\n") {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// LogBuffer collects log output safely from several goroutines, for tests
// that assert on server log lines.
type LogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

// Write appends p to the buffer.
func (b *LogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

// String returns everything written so far.
func (b *LogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// Logger returns a text logger at debug level that writes into b.
func (b *LogBuffer) Logger() *slog.Logger {
	return slog.New(slog.NewTextHandler(b, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

// StartRedis returns the address of a real Redis to compare against; ok=false
// means none is available and callers should skip.
//
// If REDIS_SERVER_ADDR is set (CI provides a redis:8.4 service) that server is
// used: it is PINGed, skipped if its redis_version is below 8.4, and FLUSHALLed
// on cleanup. That server is shared, so tests using it must NOT run in
// parallel (no t.Parallel). Otherwise a private redis-server child process is
// started on a free port (unless DISTCACHE_SKIP_REDIS is set).
func StartRedis(t testing.TB) (addr string, ok bool) {
	t.Helper()
	if env := os.Getenv("REDIS_SERVER_ADDR"); env != "" {
		return useExternalRedis(t, env)
	}
	bin, err := exec.LookPath("redis-server")
	if err != nil || os.Getenv("DISTCACHE_SKIP_REDIS") != "" {
		return "", false
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", false
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close() // best-effort: cleanup after failure or teardown
	dir := t.TempDir()
	cmd := exec.Command(bin, "--port", strconv.Itoa(port), "--bind", "127.0.0.1", "--save", "",
		"--appendonly", "no", "--dir", dir, "--daemonize", "no", "--logfile", filepath.Join(dir, "redis.log"))
	if err := cmd.Start(); err != nil {
		return "", false
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	})
	addr = "127.0.0.1:" + strconv.Itoa(port)
	for i := 0; i < 100; i++ {
		if c, err := Dial(addr); err == nil {
			if v, err := c.Do("PING"); err == nil && string(v.Str) == "PONG" {
				_ = c.Close() // best-effort: cleanup after failure or teardown
				return addr, true
			}
			_ = c.Close() // best-effort: cleanup after failure or teardown
		}
		time.Sleep(50 * time.Millisecond)
	}
	return "", false
}

// RedisVersion returns the server version via INFO.
func RedisVersion(c *Client) string {
	v, err := c.Do("INFO", "server")
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(v.Str), "\n") {
		if strings.HasPrefix(line, "redis_version:") {
			return strings.TrimSpace(strings.TrimPrefix(line, "redis_version:"))
		}
	}
	return ""
}

// useExternalRedis validates and adopts the Redis at addr.
func useExternalRedis(t testing.TB, addr string) (string, bool) {
	t.Helper()
	c, err := Dial(addr)
	if err != nil {
		t.Fatalf("REDIS_SERVER_ADDR=%s: %v", addr, err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if v, err := c.Do("PING"); err != nil || string(v.Str) != "PONG" {
		t.Fatalf("REDIS_SERVER_ADDR=%s: PING failed: %v %q", addr, err, v.Str)
	}
	if ver := RedisVersion(c); !versionAtLeast(ver, 8, 4) {
		t.Skipf("REDIS_SERVER_ADDR reports redis_version %q, need >= 8.4", ver)
	}
	t.Cleanup(func() {
		fc, err := Dial(addr)
		if err != nil {
			t.Errorf("FLUSHALL dial: %v", err)
			return
		}
		defer func() { _ = fc.Close() }()
		if _, err := fc.Do("FLUSHALL"); err != nil {
			t.Errorf("FLUSHALL: %v", err)
		}
	})
	if _, err := c.Do("FLUSHALL"); err != nil {
		t.Fatalf("FLUSHALL: %v", err)
	}
	return addr, true
}

// versionAtLeast reports whether a "major.minor[.patch]" string is >= major.minor.
func versionAtLeast(ver string, major, minor int) bool {
	parts := strings.SplitN(ver, ".", 3)
	if len(parts) < 2 {
		return false
	}
	ma, err1 := strconv.Atoi(parts[0])
	mi, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil {
		return false
	}
	return ma > major || (ma == major && mi >= minor)
}
