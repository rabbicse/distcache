// Tests for credential sources: environment variables, secret files, the
// implicit Compose secret, source tracking and CONFIG REWRITE of secrets.
// None of these tests are parallel: several replace package variables.
package config

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// fileModes reports whether this platform has Unix file modes and owners;
// on Windows the secret-file rule checks only that the file is regular.
const fileModes = runtime.GOOS != "windows"

// mapLookup returns an environment lookup function backed by m.
func mapLookup(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		v, ok := m[k]
		return v, ok
	}
}

// writeConf writes body to a config file in a fresh temp dir and returns its path.
func writeConf(t *testing.T, body string) string {
	t.Helper()
	return writeFile(t, t.TempDir(), "distcache.conf", body)
}

// writeSecret writes a secret file with the given mode and returns its path.
func writeSecret(t *testing.T, content string, mode os.FileMode) string {
	t.Helper()
	p := writeFile(t, t.TempDir(), "secret", content)
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
	return p
}

// noImplicit points implicitPasswordFile at a path that does not exist for
// the duration of the test, so the host's /run/secrets never leaks in.
func noImplicit(t *testing.T) {
	t.Helper()
	old := implicitPasswordFile
	implicitPasswordFile = filepath.Join(t.TempDir(), "absent")
	t.Cleanup(func() { implicitPasswordFile = old })
}

// notesContain reports whether any startup note contains sub.
func notesContain(c *Config, sub string) bool {
	return slices.ContainsFunc(c.StartupNotes(), func(s string) bool { return strings.Contains(s, sub) })
}

// assertNoSecretInNotes fails when any startup note contains secret.
func assertNoSecretInNotes(t *testing.T, c *Config, secret string) {
	t.Helper()
	for _, n := range c.StartupNotes() {
		if strings.Contains(n, secret) {
			t.Fatalf("startup note leaks the secret: %q", n)
		}
	}
}

func TestParseArgsEnvPrecedence(t *testing.T) {
	noImplicit(t)
	conf := writeConf(t, "requirepass fromfile\n")
	env := mapLookup(map[string]string{"DISTCACHE_PASSWORD": "fromenv"})
	c := Default()
	if err := c.ParseArgsEnv([]string{conf}, env); err != nil {
		t.Fatal(err)
	}
	if c.RequirePass() != "fromenv" || c.RequirePassSource() != SourceEnv {
		t.Fatalf("got %q from %v, want fromenv from environment", c.RequirePass(), c.RequirePassSource())
	}
	if !notesContain(c, "requirepass in the config file ignored: DISTCACHE_PASSWORD takes precedence") {
		t.Fatalf("no override note, notes = %q", c.StartupNotes())
	}
	assertNoSecretInNotes(t, c, "fromenv")
	assertNoSecretInNotes(t, c, "fromfile")

	c = Default()
	if err := c.ParseArgsEnv([]string{conf, "--requirepass", "fromargs"}, env); err != nil {
		t.Fatal(err)
	}
	if c.RequirePass() != "fromargs" || c.RequirePassSource() != SourceArgs {
		t.Fatalf("args must win, got %q from %v", c.RequirePass(), c.RequirePassSource())
	}
	if !notesContain(c, "process list") {
		t.Fatal("no warning about a password on the command line")
	}
	if !notesContain(c, "DISTCACHE_PASSWORD ignored: --requirepass on the command line takes precedence") {
		t.Fatalf("no override note, notes = %q", c.StartupNotes())
	}
	for _, s := range []string{"fromargs", "fromenv", "fromfile"} {
		assertNoSecretInNotes(t, c, s)
	}

	// An empty variable is not a source.
	c = Default()
	if err := c.ParseArgsEnv([]string{conf}, mapLookup(map[string]string{"DISTCACHE_PASSWORD": ""})); err != nil {
		t.Fatal(err)
	}
	if c.RequirePass() != "fromfile" || c.RequirePassSource() != SourceConfigFile {
		t.Fatalf("got %q from %v, want fromfile from config file", c.RequirePass(), c.RequirePassSource())
	}
}

// TestRequirePassOverridesUsers checks which password sources take
// precedence over the aclfile and user lines: the environment and the
// command line, also through a secret file they name, but not the config
// file or a requirepass-file it names.
func TestRequirePassOverridesUsers(t *testing.T) {
	noImplicit(t)
	secret := filepath.Join(t.TempDir(), "pw")
	if err := os.WriteFile(secret, []byte("s3cret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		args []string
		env  map[string]string
		want bool
	}{
		{"none", nil, nil, false},
		{"config file", []string{writeConf(t, "requirepass p\n")}, nil, false},
		{"config file secret", []string{writeConf(t, "requirepass-file "+secret+"\n")}, nil, false},
		{"environment", nil, map[string]string{"DISTCACHE_PASSWORD": "p"}, true},
		{"environment file", nil, map[string]string{"DISTCACHE_PASSWORD_FILE": secret}, true},
		{"arguments", []string{"--requirepass", "p"}, nil, true},
		{"argument file", []string{"--requirepass-file", secret}, nil, true},
	} {
		c := Default()
		if err := c.ParseArgsEnv(tc.args, mapLookup(tc.env)); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := c.RequirePassOverridesUsers(); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
	c := Default()
	if err := c.ParseArgsEnv(nil, mapLookup(map[string]string{"DISTCACHE_PASSWORD": "p"})); err != nil {
		t.Fatal(err)
	}
	c.SetRequirePass("q", SourceRuntime)
	if c.RequirePassOverridesUsers() {
		t.Error("a CONFIG SET password still counts as the environment's")
	}
}

func TestParseArgsEnvBothValueAndFileIsError(t *testing.T) {
	noImplicit(t)
	env := mapLookup(map[string]string{"DISTCACHE_PASSWORD": "a", "DISTCACHE_PASSWORD_FILE": "/x"})
	err := Default().ParseArgsEnv(nil, env)
	if err == nil || !strings.Contains(err.Error(), "DISTCACHE_PASSWORD_FILE") || !strings.Contains(err.Error(), "DISTCACHE_PASSWORD ") {
		t.Fatalf("err = %v, want one naming both variables", err)
	}
	env = mapLookup(map[string]string{"DISTCACHE_MASTERAUTH": "a", "DISTCACHE_MASTERAUTH_FILE": "/x"})
	err = Default().ParseArgsEnv(nil, env)
	if err == nil || !strings.Contains(err.Error(), "DISTCACHE_MASTERAUTH_FILE") {
		t.Fatalf("err = %v, want one naming both masterauth variables", err)
	}
}

func TestRequirePassFileDirective(t *testing.T) {
	noImplicit(t)
	good := writeSecret(t, "s3cr3t-from-file\n", 0o600)
	c := Default()
	if err := c.ParseArgsEnv([]string{writeConf(t, "requirepass-file "+good+"\n")}, nil); err != nil {
		t.Fatal(err)
	}
	if c.RequirePass() != "s3cr3t-from-file" || c.RequirePassSource() != SourceSecretFile {
		t.Fatalf("got %q from %v, want the file's password from secret file", c.RequirePass(), c.RequirePassSource())
	}
	if !notesContain(c, "password for user default read from requirepass-file ("+good+")") {
		t.Fatalf("no read note, notes = %q", c.StartupNotes())
	}
	assertNoSecretInNotes(t, c, "s3cr3t-from-file")
	if got := c.Get("requirepass-file"); len(got) != 1 || got[0][1] != good {
		t.Fatalf("CONFIG GET requirepass-file = %v, want %s", got, good)
	}
	if err := c.Set("requirepass-file", good, false); err == nil || !strings.Contains(err.Error(), "immutable") {
		t.Fatalf("CONFIG SET requirepass-file err = %v, want immutable", err)
	}

	loose := writeSecret(t, "pw\n", 0o644)
	if fileModes {
		err := Default().ParseArgsEnv([]string{"--requirepass-file", loose}, nil)
		if err == nil || !strings.Contains(err.Error(), "chmod 600") || !strings.Contains(err.Error(), "requirepass-file") {
			t.Fatalf("err = %v, want a refusal naming requirepass-file and chmod 600", err)
		}
	}

	// Both forms at the same level is an error naming both (pre-flight C17).
	for _, args := range [][]string{
		{writeConf(t, "requirepass a\nrequirepass-file "+good+"\n")},
		{"--requirepass", "a", "--requirepass-file", good},
		{"--masterauth-file", good, "--masterauth", "a"},
	} {
		err := Default().ParseArgsEnv(args, nil)
		if err == nil || !strings.Contains(err.Error(), "-file") || !strings.Contains(err.Error(), "both") {
			t.Fatalf("args %q: err = %v, want one naming both directives", args, err)
		}
	}

	// Across levels the higher one wins and the lower file is never read.
	c = Default()
	if err := c.ParseArgsEnv([]string{writeConf(t, "requirepass-file "+loose+"\n"), "--requirepass", "cli"}, nil); err != nil {
		t.Fatal(err)
	}
	if c.RequirePass() != "cli" || c.RequirePassSource() != SourceArgs {
		t.Fatalf("got %q from %v, want cli from command line", c.RequirePass(), c.RequirePassSource())
	}
}

func TestImplicitSecretsPassword(t *testing.T) {
	old := implicitPasswordFile
	t.Cleanup(func() { implicitPasswordFile = old })
	implicitPasswordFile = writeSecret(t, "implicit-pw\n", 0o600)

	c := Default()
	if err := c.ParseArgsEnv(nil, nil); err != nil {
		t.Fatal(err)
	}
	if c.RequirePass() != "implicit-pw" || c.RequirePassSource() != SourceSecretFile {
		t.Fatalf("got %q from %v, want the implicit file's password", c.RequirePass(), c.RequirePassSource())
	}
	if !notesContain(c, implicitPasswordFile) {
		t.Fatalf("the implicit file is not logged by path, notes = %q", c.StartupNotes())
	}

	c = Default()
	if err := c.ParseArgsEnv([]string{writeConf(t, "requirepass conf\n")}, nil); err != nil {
		t.Fatal(err)
	}
	if c.RequirePass() != "conf" || c.RequirePassSource() != SourceConfigFile {
		t.Fatalf("got %q from %v, want conf from config file", c.RequirePass(), c.RequirePassSource())
	}

	// With requirepass in the config file, a 0644 implicit file (which the
	// secret-file rule refuses) is never read: start succeeds, config wins.
	implicitPasswordFile = writeSecret(t, "loose-implicit\n", 0o644)
	c = Default()
	if err := c.ParseArgsEnv([]string{writeConf(t, "requirepass conf\n")}, nil); err != nil {
		t.Fatalf("implicit file read although the config file set a password: %v", err)
	}
	if c.RequirePass() != "conf" || c.RequirePassSource() != SourceConfigFile {
		t.Fatalf("got %q from %v, want conf from config file", c.RequirePass(), c.RequirePassSource())
	}

	// With another source configured, an unreadable implicit file is not read.
	implicitPasswordFile = writeSecret(t, "x\n", 0o644)
	c = Default()
	if err := c.ParseArgsEnv(nil, mapLookup(map[string]string{"DISTCACHE_PASSWORD": "env"})); err != nil {
		t.Fatalf("implicit file read although a source was set: %v", err)
	}
	// Without one, a bad implicit file stops startup.
	if err := Default().ParseArgsEnv(nil, nil); fileModes && (err == nil || !strings.Contains(err.Error(), "chmod 600")) {
		t.Fatalf("err = %v, want refusal of the loose implicit file", err)
	}
}

func TestMasterAuthSources(t *testing.T) {
	noImplicit(t)
	file := writeSecret(t, "ma-file\n", 0o600)
	for _, tc := range []struct {
		name string
		args []string
		env  map[string]string
		want string
		src  Source
	}{
		{"config", []string{writeConf(t, "masterauth ma-conf\n")}, nil, "ma-conf", SourceConfigFile},
		{"config file directive", []string{writeConf(t, "masterauth-file "+file+"\n")}, nil, "ma-file", SourceSecretFile},
		{"env", []string{writeConf(t, "masterauth ma-conf\n")}, map[string]string{"DISTCACHE_MASTERAUTH": "ma-env"}, "ma-env", SourceEnv},
		{"env file", nil, map[string]string{"DISTCACHE_MASTERAUTH_FILE": file}, "ma-file", SourceSecretFile},
		{"args", []string{"--masterauth", "ma-args"}, map[string]string{"DISTCACHE_MASTERAUTH": "ma-env"}, "ma-args", SourceArgs},
		{"args file", []string{"--masterauth-file", file}, nil, "ma-file", SourceSecretFile},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := Default()
			if err := c.ParseArgsEnv(tc.args, mapLookup(tc.env)); err != nil {
				t.Fatal(err)
			}
			if c.MasterAuth() != tc.want || c.MasterAuthSource() != tc.src {
				t.Fatalf("got %q from %v, want %q from %v", c.MasterAuth(), c.MasterAuthSource(), tc.want, tc.src)
			}
			if c.RequirePassSet.Load() || c.RequirePass() != "" {
				t.Fatal("masterauth leaked into requirepass")
			}
			for _, s := range []string{"ma-conf", "ma-file", "ma-env", "ma-args"} {
				assertNoSecretInNotes(t, c, s)
			}
		})
	}
	if s := Default().MasterAuthSource(); s != SourceDefault {
		t.Fatalf("default masterauth source = %v", s)
	}
}

// TestRequirePassSetForEverySource covers pre-flight C2: every path that
// sets a password must also set RequirePassSet, or the server stays open.
func TestRequirePassSetForEverySource(t *testing.T) {
	noImplicit(t)
	file := writeSecret(t, "pw-file\n", 0o600)
	for name, parse := range map[string]func(c *Config) error{
		"config": func(c *Config) error { return c.ParseArgsEnv([]string{writeConf(t, "requirepass a\n")}, nil) },
		"args":   func(c *Config) error { return c.ParseArgsEnv([]string{"--requirepass", "a"}, nil) },
		"env": func(c *Config) error {
			return c.ParseArgsEnv(nil, mapLookup(map[string]string{"DISTCACHE_PASSWORD": "a"}))
		},
		"env file": func(c *Config) error {
			return c.ParseArgsEnv(nil, mapLookup(map[string]string{"DISTCACHE_PASSWORD_FILE": file}))
		},
		"directive":  func(c *Config) error { return c.ParseArgsEnv([]string{"--requirepass-file", file}, nil) },
		"generated":  func(c *Config) error { c.SetRequirePass("gen", SourceGenerated); return nil },
		"config set": func(c *Config) error { return c.Set("requirepass", "a", false) },
		"startup set": func(c *Config) error {
			return c.Set("requirepass", "a", true)
		},
	} {
		c := Default()
		if err := parse(c); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !c.RequirePassSet.Load() || c.RequirePass() == "" {
			t.Fatalf("%s: RequirePassSet = %v, password %q", name, c.RequirePassSet.Load(), c.RequirePass())
		}
	}
	c := Default()
	c.SetRequirePass("gen", SourceGenerated)
	if c.RequirePassSource() != SourceGenerated {
		t.Fatalf("source = %v, want generated", c.RequirePassSource())
	}
	if err := c.Set("requirepass", "", false); err != nil {
		t.Fatal(err)
	}
	if c.RequirePassSet.Load() || c.RequirePassSource() != SourceRuntime {
		t.Fatalf("after CONFIG SET requirepass \"\": set=%v source=%v", c.RequirePassSet.Load(), c.RequirePassSource())
	}
}

func TestAllowNoAuthValues(t *testing.T) {
	noImplicit(t)
	for _, tc := range []struct {
		args []string
		env  map[string]string
		want bool
		err  bool
	}{
		{nil, nil, false, false},
		{nil, map[string]string{"DISTCACHE_ALLOW_NO_AUTH": "yes"}, true, false},
		{nil, map[string]string{"DISTCACHE_ALLOW_NO_AUTH": "no"}, false, false},
		{nil, map[string]string{"DISTCACHE_ALLOW_NO_AUTH": "maybe"}, false, true},
		{[]string{"--allow-no-auth", "yes"}, nil, true, false},
		{[]string{writeConf(t, "allow-no-auth yes\n")}, nil, true, false},
		{[]string{writeConf(t, "allow-no-auth no\n")}, map[string]string{"DISTCACHE_ALLOW_NO_AUTH": "yes"}, true, false},
		{[]string{"--allow-no-auth", "no"}, map[string]string{"DISTCACHE_ALLOW_NO_AUTH": "yes"}, false, false},
	} {
		c := Default()
		err := c.ParseArgsEnv(tc.args, mapLookup(tc.env))
		if tc.err {
			if err == nil || !strings.Contains(err.Error(), "DISTCACHE_ALLOW_NO_AUTH") {
				t.Fatalf("%q %v: err = %v, want one naming the variable", tc.args, tc.env, err)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%q %v: %v", tc.args, tc.env, err)
		}
		if c.AllowNoAuth() != tc.want {
			t.Fatalf("%q %v: AllowNoAuth = %v, want %v", tc.args, tc.env, c.AllowNoAuth(), tc.want)
		}
	}
	if err := Default().Set("allow-no-auth", "yes", false); err == nil || !strings.Contains(err.Error(), "immutable") {
		t.Fatalf("CONFIG SET allow-no-auth err = %v, want immutable", err)
	}
}

func TestAuthThrottleParam(t *testing.T) {
	c := Default()
	if !c.AuthThrottle.Load() {
		t.Fatal("auth-throttle must default to yes")
	}
	if err := c.Set("auth-throttle", "no", false); err != nil {
		t.Fatalf("CONFIG SET auth-throttle no: %v", err)
	}
	if c.AuthThrottle.Load() {
		t.Fatal("auth-throttle still on")
	}
	if got := c.Get("auth-throttle"); len(got) != 1 || got[0][1] != "no" {
		t.Fatalf("CONFIG GET auth-throttle = %v", got)
	}
}

func TestUsernameEnvPartA(t *testing.T) {
	noImplicit(t)
	c := Default()
	if err := c.ParseArgsEnv(nil, mapLookup(map[string]string{"DISTCACHE_USERNAME": "default"})); err != nil {
		t.Fatalf("DISTCACHE_USERNAME=default: %v", err)
	}
	if c.Username() != "" {
		t.Fatalf("Username() = %q, want empty for default", c.Username())
	}
	c = Default()
	if err := c.ParseArgsEnv(nil, mapLookup(map[string]string{"DISTCACHE_USERNAME": "alice"})); err != nil {
		t.Fatalf("DISTCACHE_USERNAME=alice: %v", err)
	}
	if c.Username() != "alice" {
		t.Fatalf("Username() = %q, want alice", c.Username())
	}
	err := Default().ParseArgsEnv(nil, mapLookup(map[string]string{"DISTCACHE_USERNAME": "a b"}))
	if err == nil || !strings.Contains(err.Error(), "DISTCACHE_USERNAME") {
		t.Fatalf("err = %v, want one naming DISTCACHE_USERNAME", err)
	}
}

func TestSourceString(t *testing.T) {
	want := map[Source]string{SourceDefault: "default", SourceConfigFile: "config file", SourceArgs: "command line",
		SourceEnv: "environment", SourceSecretFile: "secret file", SourceGenerated: "generated", SourceRuntime: "CONFIG SET"}
	for s, w := range want {
		if s.String() != w {
			t.Errorf("Source(%d).String() = %q, want %q", int(s), s.String(), w)
		}
	}
}

// rewriteAndRead runs Rewrite and returns the file contents.
func rewriteAndRead(t *testing.T, c *Config) string {
	t.Helper()
	if err := c.Rewrite(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(c.ConfigFile)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestRewriteOmitsNonFileSecrets(t *testing.T) {
	noImplicit(t)

	// Environment over a config-file password (pre-flight C7): the file's own
	// line stays exactly as it was and the env password never appears.
	conf := writeConf(t, "requirepass a\nmasterauth m\n")
	c := Default()
	env := mapLookup(map[string]string{"DISTCACHE_PASSWORD": "env-secret-b", "DISTCACHE_MASTERAUTH": "env-secret-m"})
	if err := c.ParseArgsEnv([]string{conf}, env); err != nil {
		t.Fatal(err)
	}
	got := rewriteAndRead(t, c)
	if strings.Contains(got, "env-secret") {
		t.Fatalf("rewrite wrote an environment secret:\n%s", got)
	}
	if !strings.Contains(got, "requirepass a\n") || !strings.Contains(got, "masterauth m\n") {
		t.Fatalf("rewrite dropped the file's own password lines:\n%s", got)
	}

	// Secret file: the requirepass-file line is kept, the content never written.
	secret := writeSecret(t, "file-secret-c\n", 0o600)
	conf = writeConf(t, "requirepass-file "+secret+"\n")
	c = Default()
	if err := c.ParseArgsEnv([]string{conf}, nil); err != nil {
		t.Fatal(err)
	}
	got = rewriteAndRead(t, c)
	if strings.Contains(got, "file-secret-c") {
		t.Fatalf("rewrite wrote a secret file's content:\n%s", got)
	}
	if !strings.Contains(got, "requirepass-file "+strconv.Quote(secret)+"\n") {
		t.Fatalf("rewrite dropped the requirepass-file line:\n%s", got)
	}
	if strings.Contains(got, "\nrequirepass ") || strings.HasPrefix(got, "requirepass ") {
		t.Fatalf("rewrite added a requirepass line:\n%s", got)
	}
	// After CONFIG SET the runtime password is written as Redis does, and the
	// file directive goes, so the next start has one source.
	if err := c.Set("requirepass", "x", false); err != nil {
		t.Fatal(err)
	}
	got = rewriteAndRead(t, c)
	if !strings.Contains(got, "requirepass \"x\"\n") || strings.Contains(got, "requirepass-file") {
		t.Fatalf("after CONFIG SET, rewrite = \n%s", got)
	}
	if err := Default().ParseArgsEnv([]string{conf}, nil); err != nil {
		t.Fatalf("rewritten file does not load: %v", err)
	}

	// Environment file and generated passwords.
	conf = writeConf(t, "port 7000\n")
	c = Default()
	if err := c.ParseArgsEnv([]string{conf}, mapLookup(map[string]string{"DISTCACHE_PASSWORD_FILE": secret})); err != nil {
		t.Fatal(err)
	}
	if got = rewriteAndRead(t, c); strings.Contains(got, "file-secret-c") || strings.Contains(got, secret) {
		t.Fatalf("rewrite wrote the env secret file or its path:\n%s", got)
	}
	c = Default()
	if err := c.ParseArgsEnv([]string{conf}, nil); err != nil {
		t.Fatal(err)
	}
	c.SetRequirePass("generated-secret-d", SourceGenerated)
	if got = rewriteAndRead(t, c); strings.Contains(got, "generated-secret-d") || strings.Contains(got, "requirepass") {
		t.Fatalf("rewrite wrote the generated password:\n%s", got)
	}

	// A command-line password is rewritten as Redis does.
	c = Default()
	if err := c.ParseArgsEnv([]string{conf, "--requirepass", "cli-pw"}, nil); err != nil {
		t.Fatal(err)
	}
	if got = rewriteAndRead(t, c); !strings.Contains(got, "requirepass \"cli-pw\"\n") {
		t.Fatalf("rewrite dropped the command-line password:\n%s", got)
	}
}

func TestRewriteKeepsMode(t *testing.T) {
	if !fileModes {
		t.Skip("no Unix file modes on Windows")
	}
	conf := writeConf(t, "port 7000\n")
	if err := os.Chmod(conf, 0o640); err != nil {
		t.Fatal(err)
	}
	c := Default()
	if err := c.LoadFile(conf); err != nil {
		t.Fatal(err)
	}
	rewriteAndRead(t, c)
	if fi, err := os.Stat(conf); err != nil || fi.Mode().Perm() != 0o640 {
		t.Fatalf("mode after rewrite = %v (%v), want 0640", fi.Mode().Perm(), err)
	}

	c = Default()
	c.ConfigFile = filepath.Join(t.TempDir(), "new.conf")
	rewriteAndRead(t, c)
	if fi, err := os.Stat(c.ConfigFile); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("new file mode = %v (%v), want 0600", fi.Mode().Perm(), err)
	}
}

// TestRewriteLinesUseLiveSource checks that the credential lines come from
// the live value and source, not from an earlier CONFIG GET snapshot: a
// CONFIG SET between the snapshot and the line building must never let the
// snapshot's environment password reach the file.
func TestRewriteLinesUseLiveSource(t *testing.T) {
	noImplicit(t)
	c := Default()
	if err := c.ParseArgsEnv(nil, mapLookup(map[string]string{"DISTCACHE_PASSWORD": "env-secret"})); err != nil {
		t.Fatal(err)
	}
	snapshot := map[string]string{"requirepass": `requirepass "env-secret"`, "requirepass-file": ""}
	if err := c.Set("requirepass", "runtime-pw", false); err != nil {
		t.Fatal(err)
	}
	c.rewriteCredentials(snapshot)
	if got := snapshot["requirepass"]; got != `requirepass "runtime-pw"` {
		t.Fatalf("requirepass line = %q, want the runtime password", got)
	}
	for k, v := range snapshot {
		if strings.Contains(v, "env-secret") {
			t.Fatalf("line %s = %q holds the environment password", k, v)
		}
	}

	// The other order: snapshot taken with a runtime value, then the source
	// is the environment again (SetRequirePass stands in for any non-file
	// source): the line is dropped from management, not written.
	snapshot = map[string]string{"requirepass": `requirepass "runtime-pw"`}
	c.SetRequirePass("gen-secret", SourceGenerated)
	c.rewriteCredentials(snapshot)
	if _, managed := snapshot["requirepass"]; managed {
		t.Fatalf("generated password left managed: %q", snapshot["requirepass"])
	}
}

func TestRewriteAllowNoAuthFromEnv(t *testing.T) {
	noImplicit(t)
	env := mapLookup(map[string]string{"DISTCACHE_ALLOW_NO_AUTH": "yes"})

	conf := writeConf(t, "allow-no-auth no\n")
	c := Default()
	if err := c.ParseArgsEnv([]string{conf}, env); err != nil {
		t.Fatal(err)
	}
	got := rewriteAndRead(t, c)
	if !strings.Contains(got, "allow-no-auth no\n") || strings.Contains(got, `allow-no-auth "yes"`) {
		t.Fatalf("rewrite changed allow-no-auth from the environment:\n%s", got)
	}

	conf = writeConf(t, "port 7000\n")
	c = Default()
	if err := c.ParseArgsEnv([]string{conf}, env); err != nil {
		t.Fatal(err)
	}
	if got = rewriteAndRead(t, c); strings.Contains(got, "allow-no-auth") {
		t.Fatalf("rewrite persisted allow-no-auth from the environment:\n%s", got)
	}

	// A command-line value over the environment is rewritten as usual.
	c = Default()
	if err := c.ParseArgsEnv([]string{conf, "--allow-no-auth", "yes"}, env); err != nil {
		t.Fatal(err)
	}
	if got = rewriteAndRead(t, c); !strings.Contains(got, `allow-no-auth "yes"`) {
		t.Fatalf("rewrite dropped the command-line allow-no-auth:\n%s", got)
	}
}
