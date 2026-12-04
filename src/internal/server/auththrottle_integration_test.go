// Integration tests for AUTH pacing over TCP: the INFO failure counter,
// pacing of a pipelined brute force, that pacing blocks nobody else, and
// AUTH/HELLO AUTH replies compared with a real Redis.
package server_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// wrongPass is the reply to a wrong AUTH password, as Redis 8.4 sends it.
const wrongPass = "-WRONGPASS invalid username-password pair or user is disabled."

// startAuthServer starts a server with requirepass "secret".
func startAuthServer(t *testing.T) string {
	t.Helper()
	_, addr := testutil.StartServer(t, func(c *config.Config) {
		if err := c.Set("requirepass", "secret", true); err != nil {
			t.Fatalf("requirepass: %v", err)
		}
	})
	return addr
}

// infoField returns one field of an INFO reply, or "" when it is missing.
func infoField(info, name string) string {
	for _, line := range strings.Split(info, "\r\n") {
		if v, ok := strings.CutPrefix(line, name+":"); ok {
			return v
		}
	}
	return ""
}

func TestAuthFailuresCounted(t *testing.T) {
	addr := startAuthServer(t)
	c := testutil.MustDial(t, addr)
	for i := 0; i < 3; i++ {
		if got := c.DoS("AUTH", "wrong"); got != wrongPass {
			t.Fatalf("AUTH wrong #%d = %q, want %q", i, got, wrongPass)
		}
	}
	if got := c.DoS("AUTH", "secret"); got != "+OK" {
		t.Fatalf("AUTH secret = %q", got)
	}
	v, err := c.Do("INFO", "stats")
	if err != nil {
		t.Fatal(err)
	}
	if got := infoField(string(v.Str), "acl_access_denied_auth"); got != "3" {
		t.Fatalf("acl_access_denied_auth = %q, want 3", got)
	}
	// HELLO AUTH failures count too.
	if got := c.DoS("HELLO", "3", "AUTH", "default", "wrong"); got != wrongPass {
		t.Fatalf("HELLO AUTH wrong = %q", got)
	}
	v, err = c.Do("INFO", "stats")
	if err != nil {
		t.Fatal(err)
	}
	if got := infoField(string(v.Str), "acl_access_denied_auth"); got != "4" {
		t.Fatalf("acl_access_denied_auth after HELLO = %q, want 4", got)
	}
}

// pipelineAuth sends n wrong AUTHs in one write and reads every reply,
// returning how long that took.
func pipelineAuth(t *testing.T, c *testutil.Client, n int) time.Duration {
	t.Helper()
	var b strings.Builder
	for i := 0; i < n; i++ {
		b.WriteString("*2\r\n$4\r\nAUTH\r\n$5\r\nwrong\r\n")
	}
	start := time.Now()
	if _, err := c.Conn.Write([]byte(b.String())); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < n; i++ {
		v, err := c.Read()
		if err != nil {
			t.Fatalf("reply %d: %v", i, err)
		}
		if got := testutil.Render(v, false); got != wrongPass {
			t.Fatalf("reply %d = %q, want %q", i, got, wrongPass)
		}
	}
	return time.Since(start)
}

func TestAuthPacedAfterFailures(t *testing.T) {
	addr := startAuthServer(t)
	c := testutil.MustDial(t, addr)
	if d := pipelineAuth(t, c, 30); d < 1500*time.Millisecond {
		t.Fatalf("30 pipelined wrong AUTHs took %v, want at least 1.5s", d)
	}

	off := testutil.MustDial(t, startAuthServer(t))
	if got := off.DoS("AUTH", "secret"); got != "+OK" {
		t.Fatalf("AUTH secret = %q", got)
	}
	if got := off.DoS("CONFIG", "SET", "auth-throttle", "no"); got != "+OK" {
		t.Fatalf("CONFIG SET auth-throttle no = %q", got)
	}
	if d := pipelineAuth(t, off, 30); d >= 500*time.Millisecond {
		t.Fatalf("with auth-throttle no, 30 wrong AUTHs took %v, want under 0.5s", d)
	}
}

func TestAuthPacingDoesNotBlockOthers(t *testing.T) {
	addr := startAuthServer(t)
	good := testutil.MustDial(t, addr)
	if got := good.DoS("AUTH", "secret"); got != "+OK" {
		t.Fatalf("AUTH secret = %q", got)
	}
	bad := testutil.MustDial(t, addr)
	const n = 40 // 30 paced attempts: about 3 s
	var b strings.Builder
	for i := 0; i < n; i++ {
		b.WriteString("*2\r\n$4\r\nAUTH\r\n$5\r\nwrong\r\n")
	}
	if _, err := bad.Conn.Write([]byte(b.String())); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		for i := 0; i < n; i++ {
			if _, err := bad.Read(); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	// Let the brute force reach its paced attempts.
	time.Sleep(300 * time.Millisecond)
	for i := 0; i < 10; i++ {
		key := fmt.Sprintf("k%d", i)
		for _, cmd := range [][]string{{"SET", key, "v"}, {"GET", key}} {
			start := time.Now()
			v, err := good.Do(cmd...)
			if err != nil {
				t.Fatalf("%v: %v", cmd, err)
			}
			if d := time.Since(start); d >= 50*time.Millisecond {
				t.Fatalf("%v took %v while another client was paced, want under 50ms", cmd, d)
			}
			if got := testutil.Render(v, false); got != "+OK" && got != `"v"` {
				t.Fatalf("%v = %q", cmd, got)
			}
		}
	}
	start := time.Now()
	if got := good.DoS("FLUSHALL"); got != "+OK" {
		t.Fatalf("FLUSHALL = %q", got)
	}
	if d := time.Since(start); d > 500*time.Millisecond {
		t.Fatalf("FLUSHALL took %v while another client was paced", d)
	}
	select {
	case err := <-done:
		t.Fatalf("the paced client finished early (err %v); pacing did not run", err)
	default:
	}
	if err := <-done; err != nil {
		t.Fatalf("paced client: %v", err)
	}
}

// authScript is the AUTH and HELLO AUTH sequence compared with Redis. It
// ends by clearing requirepass, so the shared Redis is left as found.
var authScript = []testutil.Step{
	{Cmd: []string{"AUTH", "x"}},
	{Cmd: []string{"AUTH", "default", "x"}},
	{Cmd: []string{"AUTH", "nobody", "x"}},
	{Cmd: []string{"AUTH", "a", "b", "c"}},
	{Cmd: []string{"CONFIG", "SET", "requirepass", "secret"}},
	{Cmd: []string{"AUTH", "wrong"}},
	{Cmd: []string{"AUTH", "secret"}},
	{Cmd: []string{"AUTH", "default", "wrong"}},
	{Cmd: []string{"AUTH", "default", "secret"}},
	{Cmd: []string{"AUTH", "nobody", "secret"}},
	{Cmd: []string{"HELLO", "3", "AUTH", "default", "wrong"}},
	{Cmd: []string{"HELLO", "3", "AUTH", "default"}},
	{Cmd: []string{"HELLO", "2", "AUTH", "default", "secret"}},
	{Cmd: []string{"PING"}},
	{Cmd: []string{"CONFIG", "SET", "requirepass", ""}},
	{Cmd: []string{"AUTH", "x"}},
}

// TestAuthDifferential compares AUTH and HELLO AUTH replies with Redis 8.4.
// It changes requirepass on the (possibly shared) Redis, so it is not
// parallel and resets requirepass on cleanup even if the script stops early.
func TestAuthDifferential(t *testing.T) {
	redisAddr, ok := testutil.StartRedis(t)
	if ok {
		// Registered after StartRedis's own cleanup, so it runs first and
		// that cleanup's FLUSHALL is not refused with NOAUTH.
		t.Cleanup(func() { resetRedisRequirePass(t, redisAddr) })
	}
	_, addr := testutil.StartServer(t, nil)
	dc := testutil.MustDial(t, addr)
	record := testutil.RecordCommands(t)
	run := func(c *testutil.Client) []string {
		out := make([]string, len(authScript))
		for i, st := range authScript {
			record(st.Cmd[0])
			v, err := c.Do(st.Cmd...)
			if err != nil {
				t.Fatalf("step %d %v: %v", i, st.Cmd, err)
			}
			out[i] = testutil.Render(v, false)
		}
		return out
	}
	gotDC := run(dc)
	if !ok {
		t.Skip("redis-server not available (install it or set REDIS_SERVER_ADDR); ran steps on DistCache only")
	}
	gotRedis := run(testutil.MustDial(t, redisAddr))
	testutil.CompareReplies(t, authScript, gotDC, gotRedis, testutil.KnownDivergences)
}

// resetRedisRequirePass clears requirepass on the Redis at addr, logging in
// with the script's password if it is still set.
func resetRedisRequirePass(t *testing.T, addr string) {
	c, err := testutil.Dial(addr)
	if err != nil {
		t.Errorf("reset requirepass: dial: %v", err)
		return
	}
	defer func() { _ = c.Close() }()
	_, _ = c.Do("AUTH", "secret") // best-effort: fails harmlessly when no password is set
	if got := c.DoS("CONFIG", "SET", "requirepass", ""); got != "+OK" {
		t.Errorf("reset requirepass: CONFIG SET = %q", got)
	}
}

// startBruteForce sends n pipelined wrong AUTHs on a new connection to addr
// without reading the replies, and returns the connection.
func startBruteForce(t *testing.T, addr string, n int) *testutil.Client {
	t.Helper()
	c := testutil.MustDial(t, addr)
	if _, err := c.Conn.Write([]byte(strings.Repeat("*2\r\n$4\r\nAUTH\r\n$5\r\nwrong\r\n", n))); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestAuthPacingDoesNotDelayShutdown(t *testing.T) {
	s, addr := testutil.StartServer(t, func(c *config.Config) {
		if err := c.Set("requirepass", "secret", true); err != nil {
			t.Fatalf("requirepass: %v", err)
		}
	})
	startBruteForce(t, addr, 60) // 50 paced attempts: about 5 s
	time.Sleep(300 * time.Millisecond)
	start := time.Now()
	if err := s.Shutdown(false); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("Shutdown took %v with a paced client, want it not delayed", d)
	}
}

func TestAuthPacingEndsOnDisconnect(t *testing.T) {
	addr := startAuthServer(t)
	good := testutil.MustDial(t, addr)
	if got := good.DoS("AUTH", "secret"); got != "+OK" {
		t.Fatalf("AUTH secret = %q", got)
	}
	bad := startBruteForce(t, addr, 60)
	time.Sleep(300 * time.Millisecond)
	_ = bad.Close()
	deadline := time.Now().Add(time.Second)
	for {
		v, err := good.Do("INFO", "clients")
		if err != nil {
			t.Fatal(err)
		}
		if infoField(string(v.Str), "connected_clients") == "1" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("a paced client that disconnected is still connected after 1s")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestAuthFailuresSurviveResetStat checks acl_access_denied_auth is not
// zeroed by CONFIG RESETSTAT, as in Redis 8.4.
func TestAuthFailuresSurviveResetStat(t *testing.T) {
	c := testutil.MustDial(t, startAuthServer(t))
	for i := 0; i < 2; i++ {
		if got := c.DoS("AUTH", "wrong"); got != wrongPass {
			t.Fatalf("AUTH wrong = %q", got)
		}
	}
	if got := c.DoS("AUTH", "secret"); got != "+OK" {
		t.Fatalf("AUTH secret = %q", got)
	}
	if got := c.DoS("CONFIG", "RESETSTAT"); got != "+OK" {
		t.Fatalf("CONFIG RESETSTAT = %q", got)
	}
	v, err := c.Do("INFO", "stats")
	if err != nil {
		t.Fatal(err)
	}
	if got := infoField(string(v.Str), "acl_access_denied_auth"); got != "2" {
		t.Fatalf("acl_access_denied_auth after RESETSTAT = %q, want 2", got)
	}
}
