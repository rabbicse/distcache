// Integration tests for secret redaction in SLOWLOG and MONITOR: passwords
// given to AUTH, HELLO ... AUTH and CONFIG SET of sensitive settings are
// recorded as (redacted), while the commands still run with the real values.
package server_test

import (
	"strings"
	"testing"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// secretScript is the command sequence both redaction tests replay. It
// returns the distinctive secrets that must never be recorded.
func secretScript(t *testing.T, addr, pw string) (newPW, masterAuth string) {
	t.Helper()
	newPW, masterAuth = "newpw-5150", "mauth-8675"
	c := testutil.MustDial(t, addr)
	// A server without requirepass may refuse this AUTH; only the record matters.
	c.DoS("AUTH", pw)
	if got := c.DoS("CONFIG", "SET", "slowlog-log-slower-than", "0"); got != "+OK" {
		t.Fatalf("CONFIG SET slowlog = %q", got)
	}
	c.DoS("HELLO", "3", "AUTH", "default", pw)
	if got := c.DoS("CONFIG", "SET", "requirepass", newPW); got != "+OK" {
		t.Fatalf("CONFIG SET requirepass = %q, want +OK", got)
	}
	c2 := testutil.MustDial(t, addr)
	if got := c2.DoS("AUTH", newPW); got != "+OK" {
		t.Fatalf("AUTH with the new password = %q, want +OK: redaction must not alter execution", got)
	}
	if got := c2.DoS("CONFIG", "SET", "maxmemory-policy", "allkeys-lru", "masterauth", masterAuth); got != "+OK" {
		t.Fatalf("CONFIG SET pairs = %q, want +OK", got)
	}
	if got := c2.DoS("CONFIG", "GET", "masterauth"); !strings.Contains(got, masterAuth) {
		t.Fatalf("masterauth did not take effect: %q", got)
	}
	return newPW, masterAuth
}

// TestSlowlog_RedactsSecrets checks SLOWLOG records (redacted) for every
// password and sensitive value, leaves other CONFIG SET values alone and
// never contains a secret.
func TestSlowlog_RedactsSecrets(t *testing.T) {
	const pw = "pw-31337"
	_, addr := testutil.StartServer(t, func(c *config.Config) { _ = c.Set("requirepass", pw, true) })
	newPW, masterAuth := secretScript(t, addr, pw)
	c := testutil.MustDial(t, addr)
	c.DoS("AUTH", newPW)
	got := c.DoS("SLOWLOG", "GET", "-1")
	for _, secret := range []string{pw, newPW, masterAuth} {
		if strings.Contains(got, secret) {
			t.Errorf("SLOWLOG contains secret %q:\n%s", secret, got)
		}
	}
	for _, want := range []string{
		"AUTH", "(redacted)", "requirepass", "masterauth", "maxmemory-policy", "allkeys-lru", "HELLO",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("SLOWLOG lacks %q:\n%s", want, got)
		}
	}
	if strings.Count(got, "(redacted)") < 6 {
		t.Errorf("want at least 6 redactions (AUTH, HELLO x2, requirepass, new AUTH, masterauth):\n%s", got)
	}
}

// TestMonitor_RedactsConfigSetSecrets checks a secret given to CONFIG SET
// never shows on a MONITOR session. Like Redis, MONITOR skips admin commands,
// so the whole command is absent and only the PING sentinel arrives.
func TestMonitor_RedactsConfigSetSecrets(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	next := startMonitor(t, addr)
	c := testutil.MustDial(t, addr)
	_, _ = c.Do("CONFIG", "SET", "requirepass", "newpw-5150")
	_, _ = c.Do("CONFIG", "SET", "maxmemory-policy", "allkeys-lru", "masterauth", "mauth-8675")
	_, _ = c.Do("PING")
	if lines := next(); len(lines) != 1 {
		t.Errorf("monitor saw %q, want only the PING sentinel", lines)
	}
}

// TestSlowlogMonitor_DifferentialRedis replays the secret script on real
// Redis and DistCache and compares the SLOWLOG arguments and the MONITOR
// lines they produced.
func TestSlowlogMonitor_DifferentialRedis(t *testing.T) {
	raddr, ok := testutil.StartRedis(t)
	if !ok {
		t.Skip("no real Redis available")
	}
	_, daddr := testutil.StartServer(t, nil)
	var slow, mon []string
	for _, addr := range []string{raddr, daddr} {
		next := startMonitor(t, addr)
		c := testutil.MustDial(t, addr)
		restoreOnCleanup(t, addr, c)
		c.DoS("CONFIG", "SET", "slowlog-log-slower-than", "0")
		c.DoS("SLOWLOG", "RESET")
		newPW, _ := secretScript(t, addr, "pw-31337")
		c.DoS("AUTH", newPW)
		_, _ = c.Do("PING")
		mon = append(mon, strings.Join(next(), "\n"))
		slow = append(slow, slowArgs(c))
	}
	if slow[0] != slow[1] {
		t.Errorf("SLOWLOG args differ:\nredis:     %s\ndistcache: %s", slow[0], slow[1])
	}
	if mon[0] != mon[1] {
		t.Errorf("MONITOR lines differ:\nredis:     %s\ndistcache: %s", mon[0], mon[1])
	}
}

// restoreOnCleanup reads the server's slowlog threshold and registers a
// cleanup that puts it back and clears requirepass and masterauth, so a
// shared Redis is left as it was even when the script stops half way. The
// cleanup authenticates with the script's new password, then the original.
func restoreOnCleanup(t *testing.T, addr string, c *testutil.Client) string {
	t.Helper()
	orig := "10000"
	if v, err := c.Do("CONFIG", "GET", "slowlog-log-slower-than"); err == nil && len(v.Elems) == 2 {
		orig = string(v.Elems[1].Str)
	}
	t.Cleanup(func() {
		r, err := testutil.Dial(addr)
		if err != nil {
			return
		}
		defer func() { _ = r.Close() }()
		for _, pw := range []string{"newpw-5150", "pw-31337"} {
			r.DoS("AUTH", pw)
		}
		r.DoS("CONFIG", "SET", "requirepass", "", "masterauth", "", "slowlog-log-slower-than", orig)
	})
	return orig
}

// slowArgs renders only the argument lists of SLOWLOG GET -1, newest first,
// leaving out ids, timestamps, durations and client details.
func slowArgs(c *testutil.Client) string {
	v, err := c.Do("SLOWLOG", "GET", "-1")
	if err != nil {
		return err.Error()
	}
	var out []string
	for _, e := range v.Elems {
		if len(e.Elems) > 3 {
			out = append(out, testutil.Render(e.Elems[3], false))
		}
	}
	return strings.Join(out, "\n")
}
