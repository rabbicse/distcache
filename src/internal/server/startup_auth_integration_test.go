// Integration tests for the startup authentication check: a server reachable
// from other hosts without a password generates one, reuses it on restart,
// refuses to start when it cannot, and leaves loopback-only servers alone.
package server_test

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// openNoPassword returns a mutate that makes the server reachable from other
// hosts without a password: bind 0.0.0.0, protected mode off, data in dir.
func openNoPassword(dir string) func(c *config.Config) {
	return func(c *config.Config) {
		c.Bind = []string{"0.0.0.0"}
		c.ProtectedMode.Store(false)
		c.Dir = dir
	}
}

// mustRead returns the content of path or fails the test.
func mustRead(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestGeneratedPasswordFirstStart: the first open start writes a 0600 file,
// prints the password once and requires it.
func TestGeneratedPasswordFirstStart(t *testing.T) {
	dir := t.TempDir()
	var banner bytes.Buffer
	_, addr := testutil.StartServerOpts(t, testutil.Options{Mutate: openNoPassword(dir), Banner: &banner})
	c := testutil.MustDial(t, addr)
	if got := c.DoS("GET", "k"); got != "-NOAUTH Authentication required." {
		t.Fatalf("GET without AUTH = %s", got)
	}
	pw := strings.TrimSpace(mustRead(t, filepath.Join(dir, "distcache.password")))
	if len(pw) != 64 || !strings.Contains(banner.String(), pw) {
		t.Fatalf("password %q not 64 hex or not in the banner", pw)
	}
	if !strings.Contains(banner.String(), filepath.Join(dir, "distcache.password")) {
		t.Fatalf("banner does not name the file:\n%s", banner.String())
	}
	if fi, _ := os.Stat(filepath.Join(dir, "distcache.password")); testutil.FileModes && fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v, want 0600", fi.Mode().Perm())
	}
	if _, err := os.Stat(filepath.Join(dir, "distcache.password.tmp")); !os.IsNotExist(err) {
		t.Fatalf("temp file left behind: %v", err)
	}
	if got := c.DoS("AUTH", pw); got != "+OK" {
		t.Fatalf("AUTH = %s", got)
	}
}

// TestGeneratedPasswordReusedOnRestart: a second start in the same directory
// uses the stored password and prints nothing.
func TestGeneratedPasswordReusedOnRestart(t *testing.T) {
	dir := t.TempDir()
	var first bytes.Buffer
	s1, _ := testutil.StartServerOpts(t, testutil.Options{Mutate: openNoPassword(dir), Banner: &first})
	_ = s1.Shutdown(false)
	pw := strings.TrimSpace(mustRead(t, filepath.Join(dir, "distcache.password")))

	var second bytes.Buffer
	logs := &testutil.LogBuffer{}
	_, addr := testutil.StartServerOpts(t, testutil.Options{Mutate: openNoPassword(dir), Banner: &second, Log: logs.Logger()})
	if second.Len() != 0 {
		t.Fatalf("banner printed again:\n%s", second.String())
	}
	if !strings.Contains(logs.String(), "using the generated password in") {
		t.Fatalf("log does not say the stored password is used:\n%s", logs.String())
	}
	if strings.Contains(logs.String(), pw) {
		t.Fatal("the log holds the password")
	}
	c := testutil.MustDial(t, addr)
	if got := c.DoS("AUTH", pw); got != "+OK" {
		t.Fatalf("AUTH with the stored password = %s", got)
	}
}

// TestGeneratedPasswordUnwritableDirFails: when no password can be stored the
// server refuses to start, naming the directory (Review Focus 1).
func TestGeneratedPasswordUnwritableDirFails(t *testing.T) {
	testutil.SkipWithoutFileModes(t)
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	err := testutil.StartServerErr(t, testutil.Options{Mutate: openNoPassword(dir)})
	if err == nil || !strings.Contains(err.Error(), dir) {
		t.Fatalf("Start error = %v, want one naming %s", err, dir)
	}
}

// TestGeneratedPasswordEmptyFileFails: an empty password file (a crash while
// writing it) stops the start and says how to recover (Review Focus 2).
func TestGeneratedPasswordEmptyFileFails(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "distcache.password")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	err := testutil.StartServerErr(t, testutil.Options{Mutate: openNoPassword(dir)})
	if err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "delete it to generate a new one") {
		t.Fatalf("Start error = %v", err)
	}
}

// TestGeneratedPasswordPartialFileFails: a file that does not hold a full
// generated password is refused the same way.
func TestGeneratedPasswordPartialFileFails(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "distcache.password")
	if err := os.WriteFile(path, []byte("0123abcd"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := testutil.StartServerErr(t, testutil.Options{Mutate: openNoPassword(dir)})
	if err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "delete it to generate a new one") {
		t.Fatalf("Start error = %v", err)
	}
	if strings.Contains(err.Error(), "0123abcd") {
		t.Fatal("the error holds the file content")
	}
}

// TestGeneratedPasswordInsecureFileFails: a password file other users can
// read is refused with the fix.
func TestGeneratedPasswordInsecureFileFails(t *testing.T) {
	testutil.SkipWithoutFileModes(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "distcache.password")
	if err := os.WriteFile(path, []byte(strings.Repeat("ab", 32)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	err := testutil.StartServerErr(t, testutil.Options{Mutate: openNoPassword(dir)})
	if err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Fatalf("Start error = %v", err)
	}
}

// TestAllowNoAuthStaysOpen: allow-no-auth yes serves without a password and
// writes no file.
func TestAllowNoAuthStaysOpen(t *testing.T) {
	dir := t.TempDir()
	logs := &testutil.LogBuffer{}
	_, addr := testutil.StartServerOpts(t, testutil.Options{Log: logs.Logger(), Mutate: func(c *config.Config) {
		openNoPassword(dir)(c)
		if err := c.Set("allow-no-auth", "yes", true); err != nil {
			t.Fatal(err)
		}
	}})
	c := testutil.MustDial(t, addr)
	if got := c.DoS("GET", "k"); got != "(nil)" {
		t.Fatalf("GET = %s", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "distcache.password")); !os.IsNotExist(err) {
		t.Fatalf("password file written: %v", err)
	}
	if !strings.Contains(logs.String(), "serving clients from other hosts without a password (allow-no-auth yes)") {
		t.Fatalf("no open-server warning:\n%s", logs.String())
	}
}

// TestProtectedModeOnGeneratesNothing: an exposed bind with protected mode on
// keeps today's behaviour and logs why remote clients are refused.
func TestProtectedModeOnGeneratesNothing(t *testing.T) {
	dir := t.TempDir()
	logs := &testutil.LogBuffer{}
	_, addr := testutil.StartServerOpts(t, testutil.Options{Log: logs.Logger(), Mutate: func(c *config.Config) {
		openNoPassword(dir)(c)
		c.ProtectedMode.Store(true)
	}})
	c := testutil.MustDial(t, addr)
	if got := c.DoS("GET", "k"); got != "(nil)" {
		t.Fatalf("GET = %s", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "distcache.password")); !os.IsNotExist(err) {
		t.Fatalf("password file written: %v", err)
	}
	if !strings.Contains(logs.String(), "clients from other hosts are refused (protected mode)") {
		t.Fatalf("no protected-mode warning:\n%s", logs.String())
	}
}

// TestGeneratedPasswordReplacedByConfigSet: CONFIG SET requirepass after a
// generated password, then REWRITE and restart: the config password wins,
// REWRITE never wrote the generated one, and the file is reported as
// ignored (Review Focus 5).
func TestGeneratedPasswordReplacedByConfigSet(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, "distcache.conf")
	body := "port 0\nbind 0.0.0.0\nprotected-mode no\nsave \"\"\ndir " + dir + "\n"
	if err := os.WriteFile(conf, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	load := func(c *config.Config) {
		if err := c.ParseArgs([]string{conf}); err != nil {
			t.Fatal(err)
		}
	}
	s1, addr := testutil.StartServerOpts(t, testutil.Options{Mutate: load, Banner: &bytes.Buffer{}})
	pw := strings.TrimSpace(mustRead(t, filepath.Join(dir, "distcache.password")))
	c := testutil.MustDial(t, addr)
	for _, step := range [][]string{{"AUTH", pw}, {"CONFIG", "SET", "requirepass", "newpw"}, {"CONFIG", "REWRITE"}} {
		if got := c.DoS(step...); got != "+OK" {
			t.Fatalf("%s = %s", step[0], got)
		}
	}
	rewritten := mustRead(t, conf)
	if !strings.Contains(rewritten, `requirepass "newpw"`) || strings.Contains(rewritten, pw) {
		t.Fatalf("rewritten config:\n%s", rewritten)
	}
	_ = c.Close()
	_ = s1.Shutdown(false)

	logs := &testutil.LogBuffer{}
	_, addr = testutil.StartServerOpts(t, testutil.Options{Mutate: load, Log: logs.Logger()})
	c2 := testutil.MustDial(t, addr)
	if got := c2.DoS("AUTH", "newpw"); got != "+OK" {
		t.Fatalf("AUTH newpw = %s", got)
	}
	if got := c2.DoS("AUTH", pw); !strings.HasPrefix(got, "-WRONGPASS") {
		t.Fatalf("AUTH with the generated password = %s", got)
	}
	if !strings.Contains(logs.String(), "is ignored") {
		t.Fatalf("log does not report the ignored file:\n%s", logs.String())
	}
}

// TestLoopbackOnlyUnchanged: the default test server (127.0.0.1) writes no
// file and needs no AUTH.
func TestLoopbackOnlyUnchanged(t *testing.T) {
	var dir string
	_, addr := testutil.StartServer(t, func(c *config.Config) { dir = c.Dir })
	c := testutil.MustDial(t, addr)
	if got := c.DoS("GET", "k"); got != "(nil)" {
		t.Fatalf("GET = %s", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "distcache.password")); !os.IsNotExist(err) {
		t.Fatalf("password file written: %v", err)
	}
}

// TestOptionalBindAddress: a leading "-" marks an optional bind address that
// is skipped with a log line when this host does not have it, as in Redis;
// without the "-" the same address stops the start (pre-flight C12).
func TestOptionalBindAddress(t *testing.T) {
	logs := &testutil.LogBuffer{}
	_, addr := testutil.StartServerOpts(t, testutil.Options{Log: logs.Logger(), Mutate: func(c *config.Config) {
		c.Bind = []string{"127.0.0.1 -192.0.2.1"} // 192.0.2.0/24 is TEST-NET-1, never local
	}})
	c := testutil.MustDial(t, addr)
	if got := c.DoS("PING"); got != "+PONG" {
		t.Fatalf("PING = %s", got)
	}
	if !strings.Contains(logs.String(), "skipping optional bind address") {
		t.Fatalf("no log line for the skipped address:\n%s", logs.String())
	}
	if err := testutil.StartServerErr(t, testutil.Options{Mutate: func(c *config.Config) {
		c.Bind = []string{"127.0.0.1", "192.0.2.1"}
	}}); err == nil {
		t.Fatal("a required address that is not local did not stop the start")
	}
	_, addr = testutil.StartServerOpts(t, testutil.Options{Mutate: func(c *config.Config) {
		c.Bind = []string{"-127.0.0.1"}
	}})
	if got := testutil.MustDial(t, addr).DoS("PING"); got != "+PONG" {
		t.Fatalf("PING on -127.0.0.1 = %s", got)
	}
}

// TestConfigSetCannotOpenServer: CONFIG SET refuses an empty requirepass or
// protected-mode no that would leave a reachable server password-less,
// refuses a multi-parameter call as a whole (the refused pair comes last),
// and allows both with allow-no-auth yes.
func TestConfigSetCannotOpenServer(t *testing.T) {
	const refusal = "-ERR %s would let clients from other hosts connect without a password; set allow-no-auth yes at startup to allow it"
	withPassword := func(allow bool) func(c *config.Config) {
		return func(c *config.Config) {
			openNoPassword(t.TempDir())(c)
			if err := c.Set("requirepass", "pw", true); err != nil {
				t.Fatal(err)
			}
			if allow {
				if err := c.Set("allow-no-auth", "yes", true); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	protectedNoPassword := func(allow bool) func(c *config.Config) {
		return func(c *config.Config) {
			openNoPassword(t.TempDir())(c)
			c.ProtectedMode.Store(true)
			if allow {
				if err := c.Set("allow-no-auth", "yes", true); err != nil {
					t.Fatal(err)
				}
			}
		}
	}

	_, addr := testutil.StartServer(t, withPassword(false))
	c := testutil.MustDial(t, addr)
	if got := c.DoS("AUTH", "pw"); got != "+OK" {
		t.Fatalf("AUTH = %s", got)
	}
	if got := c.DoS("CONFIG", "SET", "requirepass", ""); got != fmt.Sprintf(refusal, "requirepass") {
		t.Fatalf("CONFIG SET requirepass \"\" = %s", got)
	}
	before := c.DoS("CONFIG", "GET", "maxmemory")
	if got := c.DoS("CONFIG", "SET", "maxmemory", "1mb", "requirepass", ""); got != fmt.Sprintf(refusal, "requirepass") {
		t.Fatalf("multi-parameter CONFIG SET = %s", got)
	}
	if got := c.DoS("CONFIG", "GET", "maxmemory"); got != before {
		t.Fatalf("maxmemory changed to %s from %s after a refused CONFIG SET", got, before)
	}
	if got := c.DoS("CONFIG", "GET", "requirepass"); !strings.Contains(got, "pw") {
		t.Fatalf("requirepass changed: %s", got)
	}

	for _, args := range [][]string{
		{"requirepass", "x", "requirepass", ""},
		{"RequirePass", ""},
		{"requirepass", "", "protected-mode", "no"},
	} {
		got := c.DoS(append([]string{"CONFIG", "SET"}, args...)...)
		if !strings.HasPrefix(got, "-ERR ") || !strings.Contains(got, "would let clients from other hosts") {
			t.Fatalf("CONFIG SET %q = %s, want a refusal", args, got)
		}
	}
	if got := c.DoS("CONFIG", "SET", "masterauth", ""); got != "+OK" {
		t.Fatalf("CONFIG SET masterauth \"\" = %s", got)
	}

	_, addr = testutil.StartServer(t, protectedNoPassword(false))
	c = testutil.MustDial(t, addr)
	if got := c.DoS("CONFIG", "SET", "protected-mode", "no", "requirepass", "x"); got != "+OK" {
		t.Fatalf("protected-mode no requirepass x = %s", got)
	}
	_, addr = testutil.StartServer(t, protectedNoPassword(false))
	c = testutil.MustDial(t, addr)
	if got := c.DoS("CONFIG", "SET", "protected-mode", "no"); got != fmt.Sprintf(refusal, "protected-mode") {
		t.Fatalf("CONFIG SET protected-mode no = %s", got)
	}

	_, addr = testutil.StartServer(t, withPassword(true))
	c = testutil.MustDial(t, addr)
	if got := c.DoS("AUTH", "pw"); got != "+OK" {
		t.Fatalf("AUTH = %s", got)
	}
	if got := c.DoS("CONFIG", "SET", "requirepass", ""); got != "+OK" {
		t.Fatalf("allow-no-auth: CONFIG SET requirepass \"\" = %s", got)
	}
	_, addr = testutil.StartServer(t, protectedNoPassword(true))
	c = testutil.MustDial(t, addr)
	if got := c.DoS("CONFIG", "SET", "protected-mode", "no"); got != "+OK" {
		t.Fatalf("allow-no-auth: CONFIG SET protected-mode no = %s", got)
	}
}

// TestGeneratedPasswordNeverSavedForCustomDefault: with a default user the
// aclfile customises, a generated password still stays out of ACL SAVE, and
// the saved line is the file's own; ACL SETUSER afterwards saves the user
// without the generated password.
func TestGeneratedPasswordNeverSavedForCustomDefault(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "users.acl")
	if err := os.WriteFile(file, []byte("user default on nopass ~* &* +@all -flushall\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, addr := testutil.StartServer(t, func(c *config.Config) {
		openNoPassword(dir)(c)
		if err := c.ParseArgs([]string{"--aclfile", file}); err != nil {
			t.Fatal(err)
		}
	})
	pw := strings.TrimSpace(mustRead(t, filepath.Join(dir, "distcache.password")))
	c := asUser(t, addr, "default", pw)
	mustDo(t, c, "+OK", "ACL", "SAVE")
	if data := mustRead(t, file); strings.Contains(data, sha(pw)) || !strings.Contains(data, "-flushall") {
		t.Fatalf("aclfile after ACL SAVE:\n%s", data)
	}
	mustDo(t, c, "+OK", "ACL", "SETUSER", "default", "-debug")
	mustDo(t, c, "+OK", "ACL", "SAVE")
	if data := mustRead(t, file); strings.Contains(data, sha(pw)) || !strings.Contains(data, "-debug") {
		t.Fatalf("aclfile after ACL SETUSER and ACL SAVE:\n%s", data)
	}
}

// TestGeneratedPasswordNeverRewrittenForCustomDefault: the same for a
// default user from a config user line and CONFIG REWRITE.
func TestGeneratedPasswordNeverRewrittenForCustomDefault(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, "distcache.conf")
	if err := os.WriteFile(conf, []byte("port 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, addr := testutil.StartServer(t, func(c *config.Config) {
		openNoPassword(dir)(c)
		c.ConfigFile = conf
		if err := c.ParseArgs([]string{"--user", "default", "on", "nopass", "~*", "&*", "+@all", "-flushall"}); err != nil {
			t.Fatal(err)
		}
	})
	pw := strings.TrimSpace(mustRead(t, filepath.Join(dir, "distcache.password")))
	c := asUser(t, addr, "default", pw)
	mustDo(t, c, "+OK", "CONFIG", "REWRITE")
	if data := mustRead(t, conf); strings.Contains(data, sha(pw)) || strings.Contains(data, pw) || !strings.Contains(data, "-flushall") {
		t.Fatalf("config after CONFIG REWRITE:\n%s", data)
	}
}
