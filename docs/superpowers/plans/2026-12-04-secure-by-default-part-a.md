# Secure by Default, Part A: Credentials, First-Start Password, Output Limits, Audit Hardening

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Make a reachable DistCache always need a password, read credentials without argv, bound client
output by bytes, harden the replica link and the value decoder, pace AUTH brute force, and lock down files,
CI and the shipped deployment files.

**Architecture:** A new stdlib-only package `src/internal/secretfile` holds the secret-file rule. `config`
learns credential sources (file directives, environment, source tracking) and parses
`client-output-buffer-limit`. The server decides at `Start` whether it is reachable without a password and
generates one if so; output accounting lives on `Client`/`replicaConn` and feeds `used_memory`; the replica
streams full syncs to a temp file under a `recover`; `storage.readValue` validates every value. Deploy files
and CI move to secrets, pins and least privilege.

**Tech Stack:** Go 1.27 standard library only (`crypto/rand`, `encoding/hex`, `io/fs`, `syscall` for file
owner on unix, `net/netip`). The e2e module keeps go-redis. CI tools stay in CI.

**Spec:** `docs/superpowers/specs/2026-12-04-secure-by-default-design.md` (decisions approved 2026-12-04).
Section numbers below refer to it. Read sections 4 (calls), 6.1-6.8, 6.12, 7 and 10 before any task.

## Global Constraints

- Root module: standard library only. No new module dependencies (the e2e module may keep go-redis).
- Every identifier and file you create or touch gets an idiomatic Go name and a doc comment (files: a
  leading comment above `package`; every type, func, method, const and package var you add or change).
- Redis 8.4 compatibility: replies and error strings for AUTH, HELLO, `NOAUTH`, `WRONGPASS`, CONFIG
  GET/SET of `client-output-buffer-limit` match a real Redis 8.4. New directives are DistCache extensions:
  `requirepass-file`, `masterauth-file`, `allow-no-auth`, `auth-throttle`.
- Environment variables (exact names): `DISTCACHE_PASSWORD`, `DISTCACHE_PASSWORD_FILE`,
  `DISTCACHE_MASTERAUTH`, `DISTCACHE_MASTERAUTH_FILE`, `DISTCACHE_ALLOW_NO_AUTH`. `DISTCACHE_USERNAME` set
  to anything but `default` is a startup error in part A ("named users arrive with ACL support").
- Implicit secret: `/run/secrets/distcache_password`. Secrets directory: `/run/secrets`. Generated password
  file: `<dir>/distcache.password`, 64 lowercase hex characters, mode 0600.
- Precedence: built-in default < config file (with includes) < environment < command-line arguments.
- No secret in a log line, INFO, error message, or CONFIG REWRITE output when it came from the environment, a
  secret file or generation.
- Output limit defaults (Redis): `normal 0 0 0 slave 268435456 67108864 60 pubsub 33554432 8388608 60`.
- AUTH throttle constants: 10 free failures per source per 60 s; then 10 attempts per second per source;
  sources are IPv4 /32, IPv6 /64, Unix socket as one source; at most 65,536 sources tracked.
- Full-sync sanity bound: 1 TiB (`1 << 40`). `resp.Reader.MaxDepth` default 1000.
- All six test suites cover this part: unit, integration, functional, e2e, load, smoke. Tests that use
  `REDIS_SERVER_ADDR` (via `testutil.StartRedis`) or `t.Setenv` must not call `t.Parallel`.
- Benchmarks are reported exactly as measured (machine, Go version, raw numbers; no rounding, no dropped
  runs). They run on the remote test server; the controller runs them, not the task implementer.
- Commits: author Md Mehedi Hasan (the worktree's git config already is). No `Co-Authored-By` and no
  "Generated with" trailers. Never push, merge or `git stash`.
- Run `go vet ./...` and `gofmt -l src` (empty output) before every commit.
- Treat the web-console-p3b redaction work (audit L1/L2) as merged; do not redo it.

## Review Focus

1. The data directory is not writable (read-only root, a Kubernetes pod without a volume) when a password
   must be generated: the server must exit with an error naming the directory, never start open. Pinned in
   Task 4 (`TestGeneratedPasswordUnwritableDirFails`).
2. A crash while writing the generated password leaves an empty or partial `distcache.password`: the next
   start must fail with a message naming the file and "delete it to generate a new one", not loop or start
   open. The file is written via temp file and rename. Pinned in Task 4
   (`TestGeneratedPasswordEmptyFileFails`).
3. The master drops the connection in the middle of a full-sync payload: the temp file is removed, the
   replica retries, and no `temp-replsync-*` file is left in `dir`. Pinned in Task 8
   (`TestReplicaSyncTruncatedPayloadCleansUp`).
4. Bind lists using Redis's optional-address syntax (`-::1`, `-::*`, `* -::*`) and `localhost` are classified
   correctly (`-::1` loopback, `-::*` exposed). Pinned in Task 4 (`TestExposedBind` table).
5. CONFIG SET requirepass after a generated password, then CONFIG REWRITE and restart: the config password
   wins, the generated file is reported as ignored, and REWRITE never wrote the generated password. Pinned
   in Task 4 (`TestGeneratedPasswordReplacedByConfigSet`).

---

## File Structure

| File | Responsibility |
|---|---|
| `src/internal/secretfile/secretfile.go` (new) | `Check`, `Read`, errors; the shared secret-file rule |
| `src/internal/secretfile/owner_unix.go`, `owner_other.go` (new) | file owner uid lookup per OS |
| `src/internal/config/secrets.go` (new) | credential sources, `ParseArgsEnv`, `Source`, env names |
| `src/internal/config/obuf.go` (new) | `OutputLimits`, `OutputLimit`, parse/format `client-output-buffer-limit` |
| `src/internal/config/config.go` | register new directives, REWRITE mode and omission, `tls-port`, `unixsocketperm` |
| `src/cmd/distcache-server/main.go` | `ParseArgsEnv(os.LookupEnv)`, unset secret variables |
| `src/internal/server/startup_auth.go` (new) | exposure check, generated password, open-server warnings, runtime refusal helper |
| `src/internal/server/obuf.go` (new) | per-client output accounting and limit enforcement |
| `src/internal/server/auththrottle.go` (new) | AUTH pacing per source, failure stats, sampled log |
| `src/internal/server/replication.go` | streamed full sync, bounds, recover, reader limits, replica class limits |
| `src/internal/storage/codec.go`, `codec_validate.go` (new) | value validation, `ErrInvalidValue` |
| `src/internal/resp/reader.go` | `MaxDepth`, remove `ReadRaw` |
| `deploy/**`, `.github/**`, `Makefile` | secrets, pins, least privilege, fuzz job |
| `SECURITY.md`, `docs/threat-model.md`, `docs/guides/05-security.md` (new) | security docs |

---

### Task 1: Secret-file rule (`secretfile`)

**Files:**
- Create: `src/internal/secretfile/secretfile.go`, `src/internal/secretfile/owner_unix.go` (`//go:build unix`),
  `src/internal/secretfile/owner_other.go` (`//go:build !unix`), `src/internal/secretfile/secretfile_test.go`

**Interfaces:**
- Produces:
  - `const SecretsDir = "/run/secrets"`
  - `const MaxSize = 4096`
  - `func Check(resolved string, mode fs.FileMode, owner, euid int, secretsDir string) error` (pure)
  - `func Read(path string) (string, error)`; uses `SecretsDir`
  - `func readWithPolicy(path, secretsDir string, euid int) (string, error)` (unexported; tests pass a temp
    secrets dir and any euid)
  - `func fileOwner(fi fs.FileInfo) (int, bool)` per OS (`!unix` returns `false`, and only regular-file and
    content checks apply)
  - `var ErrInsecureMode`, `ErrNotRegular`, `ErrBadContent` (wrapped with path, mode and fix text)

- [ ] **Step 1: Write the failing tests**

```go
func TestCheck(t *testing.T) {
	sec := t.TempDir()
	in := filepath.Join(sec, "pw")
	out := "/etc/distcache/pw"
	for _, tc := range []struct {
		name      string
		path      string
		mode      fs.FileMode
		owner     int
		ok        bool
	}{
		{"0600 own", out, 0o600, 1000, true},
		{"0400 own", out, 0o400, 1000, true},
		{"0600 root", out, 0o600, 0, true},
		{"0640 own", out, 0o640, 1000, false},
		{"0644 own", out, 0o644, 1000, false},
		{"0604 own", out, 0o604, 1000, false},
		{"0600 other owner", out, 0o600, 1234, false},
		{"secrets 0444 any owner", in, 0o444, 1234, true},
		{"secrets 0440 any owner", in, 0o440, 1234, true},
		{"secrets 0644", in, 0o644, 1000, false},
		{"directory", out, fs.ModeDir | 0o700, 1000, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := Check(tc.path, tc.mode, tc.owner, 1000, sec)
			if (err == nil) != tc.ok {
				t.Fatalf("Check(%s, %o) = %v, want ok=%v", tc.path, tc.mode, err, tc.ok)
			}
			if err != nil && !strings.Contains(err.Error(), tc.path) {
				t.Fatalf("error %q does not name the path", err)
			}
		})
	}
}

func TestReadContent(t *testing.T) {
	for _, tc := range []struct {
		body string
		want string
		ok   bool
	}{
		{"s3cret", "s3cret", true},
		{"s3cret\n", "s3cret", true},
		{"s3cret\r\n", "s3cret", true},
		{"s3cret\n\n", "", false},
		{"", "", false},
		{"\n", "", false},
		{"a\x00b", "", false},
		{"a\nb", "", false},
		{strings.Repeat("x", MaxSize+1), "", false},
	} {
		p := filepath.Join(t.TempDir(), "pw")
		if err := os.WriteFile(p, []byte(tc.body), 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := readWithPolicy(p, t.TempDir(), os.Geteuid())
		if (err == nil) != tc.ok || got != tc.want {
			t.Fatalf("Read(%q) = %q, %v; want %q ok=%v", tc.body, got, err, tc.want, tc.ok)
		}
	}
}
```

Also `TestReadSymlinkIntoSecretsJudgedByTarget` (a symlink outside the stand-in secrets dir pointing to a
0444 file inside it passes; a symlink inside pointing to a 0644 file outside fails) and
`TestReadRefusalNamesFix` (0644 file: error contains `chmod 600`).

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./src/internal/secretfile/`
Expected: FAIL (package has no code).

- [ ] **Step 3: Implement** per spec 6.1 "Secret files". `readWithPolicy`: `filepath.Abs`,
`filepath.EvalSymlinks` on the path and on `secretsDir` (a missing secrets dir means rule (b) never applies),
`os.Stat`, `fileOwner`, `Check`, read at most `MaxSize+1` bytes, strip one `\n` or `\r\n`, reject empty,
NUL, `\r`, `\n`. Package doc says the encryption-at-rest key-file check uses the same rule.

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./src/internal/secretfile/ -v`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add src/internal/secretfile
git commit -m "feat(secretfile): the secret-file permission rule shared by credentials and key files"
```

---

### Task 2: Credential sources in config

**Files:**
- Create: `src/internal/config/secrets.go`, `src/internal/config/secrets_test.go`
- Modify: `src/internal/config/config.go` (register `requirepass-file`, `masterauth-file`, `allow-no-auth`,
  `auth-throttle`; `requirepass`/`masterauth` setters record the source; `Rewrite`)
- Modify: `src/cmd/distcache-server/main.go`

**Interfaces:**
- Consumes: `secretfile.Read`.
- Produces:
  - `type Source int` with `SourceDefault, SourceConfigFile, SourceArgs, SourceEnv, SourceSecretFile,
    SourceGenerated, SourceRuntime`, and `func (s Source) String() string` ("default", "config file",
    "command line", "environment", "secret file", "generated", "CONFIG SET")
  - `func (c *Config) ParseArgsEnv(args []string, lookup func(string) (string, bool)) error`;
    `ParseArgs(args)` becomes `ParseArgsEnv(args, nil)`
  - `func (c *Config) RequirePassSource() Source`, `func (c *Config) MasterAuthSource() Source`
  - `func (c *Config) SetRequirePass(pw string, src Source)` (used by Task 4 for the generated password)
  - `func (c *Config) AllowNoAuth() bool`, `c.AuthThrottle atomic.Bool` (default true)
  - `func (c *Config) StartupNotes() []string`: log lines collected while parsing (sources used, overrides,
    argv warning). Never contains a secret.
  - `var SecretEnvVars = []string{"DISTCACHE_PASSWORD", "DISTCACHE_MASTERAUTH"}` (for `main` to unset)
  - `var readSecretFile = secretfile.Read` and `var implicitPasswordFile = "/run/secrets/distcache_password"`
    (package vars so tests can replace them)

- [ ] **Step 1: Write the failing tests** (`secrets_test.go`, no `t.Parallel` where `t.Setenv` is used;
  these use a `lookup` map instead)

```go
func TestParseArgsEnvPrecedence(t *testing.T) {
	conf := writeConf(t, "requirepass fromfile\n")
	env := mapLookup(map[string]string{"DISTCACHE_PASSWORD": "fromenv"})
	c := Default()
	if err := c.ParseArgsEnv([]string{conf}, env); err != nil {
		t.Fatal(err)
	}
	if c.RequirePass() != "fromenv" || c.RequirePassSource() != SourceEnv {
		t.Fatalf("got %q from %v, want fromenv from environment", c.RequirePass(), c.RequirePassSource())
	}
	c = Default()
	if err := c.ParseArgsEnv([]string{conf, "--requirepass", "fromargs"}, env); err != nil {
		t.Fatal(err)
	}
	if c.RequirePass() != "fromargs" || c.RequirePassSource() != SourceArgs {
		t.Fatalf("args must win, got %q from %v", c.RequirePass(), c.RequirePassSource())
	}
	if !slices.ContainsFunc(c.StartupNotes(), func(s string) bool { return strings.Contains(s, "process list") }) {
		t.Fatal("no warning about a password on the command line")
	}
}

func TestParseArgsEnvBothValueAndFileIsError(t *testing.T) {
	env := mapLookup(map[string]string{"DISTCACHE_PASSWORD": "a", "DISTCACHE_PASSWORD_FILE": "/x"})
	err := Default().ParseArgsEnv(nil, env)
	if err == nil || !strings.Contains(err.Error(), "DISTCACHE_PASSWORD_FILE") {
		t.Fatalf("err = %v, want one naming both variables", err)
	}
}
```

Also:
- `TestRequirePassFileDirective`: `requirepass-file <0600 file>` sets the password with `SourceSecretFile`;
  a 0644 file fails startup with `chmod 600` in the error; `CONFIG SET requirepass-file` (startup=false)
  fails as immutable.
- `TestImplicitSecretsPassword`: with `implicitPasswordFile` pointed at a temp 0600 file and no other
  source, the password comes from it; with `requirepass` in the config it is not read.
- `TestMasterAuthSources`: the same four sources for masterauth.
- `TestAllowNoAuthValues`: `DISTCACHE_ALLOW_NO_AUTH=yes` → true; `no` → false; `maybe` → error;
  `allow-no-auth yes` directive → true; immutable.
- `TestUsernameEnvPartA`: `DISTCACHE_USERNAME=default` ok; `alice` → error containing "ACL".
- `TestRewriteOmitsNonFileSecrets`: password from env, secret file and `SetRequirePass(.., SourceGenerated)`
  is absent from the rewritten file (grep the bytes); `requirepass-file` line is kept; after
  `Set("requirepass","x",false)` (CONFIG SET) REWRITE writes `requirepass "x"`.
- `TestRewriteKeepsMode`: existing file 0640 stays 0640 after `Rewrite`; a new file is 0600.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./src/internal/config/ -run 'ParseArgsEnv|RequirePassFile|ImplicitSecrets|MasterAuthSources|AllowNoAuth|UsernameEnv|Rewrite(Omits|Keeps)'`
Expected: FAIL (undefined: ParseArgsEnv, Source...).

- [ ] **Step 3: Implement** per spec 6.1. Order inside `ParseArgsEnv`: load the config file (directives
record `SourceConfigFile`), then environment (only non-empty values), then arguments (`SourceArgs`), then,
if no password source was used at all, the implicit file when it exists. `Set(..., startup=false)` on
`requirepass`/`masterauth` records `SourceRuntime`. `Rewrite` skips `requirepass`/`masterauth` when their
source is env, secret file or generated, and gives the temp file the old file's mode (`os.Stat`, then
`f.Chmod`), 0600 for a new file. Notes use the exact wording of spec 6.1 "Startup log lines".

- [ ] **Step 4: Wire `main`**: `cfg.ParseArgsEnv(args, os.LookupEnv)`; then `os.Unsetenv` for every name in
`SecretEnvVars` and their `_FILE` forms; after the logger exists, log each `StartupNotes()` line at notice
level (the argv warning at warning level).

- [ ] **Step 5: Run tests to verify they pass**

Run: `go test ./src/internal/config/ && go build ./...`
Expected: PASS

- [ ] **Step 6: Commit**

```bash
git add src/internal/config src/cmd/distcache-server/main.go
git commit -m "feat(config): read passwords from files and the environment, never rewrite them"
```

---

### Task 3: Small config fixes: `tls-port`, `unixsocketperm`, `string.rep`

**Files:**
- Modify: `src/internal/config/config.go` (remove `tls-port` and `unixsocketperm` from `ignoredParams`),
  `src/internal/server/server.go` (chmod the Unix socket), `src/internal/lua/lib_string.go:35`
- Test: `src/internal/config/config_test.go`, `src/internal/server/unixsocket_test.go` (new),
  `src/internal/lua/semantics_test.go`

**Interfaces:**
- Produces: `c.UnixSocketPerm fs.FileMode` (0 = leave the umask default), param `unixsocketperm` (octal,
  immutable, `CONFIG GET` returns the octal string as given, Redis-style `700`); param `tls-port` (immutable;
  `0` accepted; any other value fails with `tls-port: TLS is not supported in this release yet; terminate TLS
  in a proxy or keep the port on a private network`).

- [ ] **Step 1: Write the failing tests**: `TestTLSPortRefused` (`--tls-port 6380` → error with "TLS is not
  supported"; `--tls-port 0` ok); `TestUnixSocketPerm` (in-process server with `unixsocket` in a temp dir and
  `unixsocketperm 700`: `os.Stat` mode perm is `0o700`; skip on Windows); `TestStringRepOverflow` in the Lua
  tests (`string.rep('abcd', 2^62)` raises "resulting string too large", not an internal error).
- [ ] **Step 2: Run them** — `go test ./src/internal/config/ ./src/internal/server/ ./src/internal/lua/ -run 'TLSPort|UnixSocketPerm|StringRepOverflow'` — Expected: FAIL.
- [ ] **Step 3: Implement.** `string.rep`: `if n > limit/len(str)` with `len(str) > 0`. Socket: `os.Chmod`
  right after `net.Listen("unix", ...)` when the perm is set; a chmod error stops startup.
- [ ] **Step 4: Run them again** — Expected: PASS.
- [ ] **Step 5: Commit**

```bash
git add src/internal/config src/internal/server/server.go src/internal/server/unixsocket_test.go src/internal/lua
git commit -m "fix: refuse tls-port, honour unixsocketperm, bound string.rep"
```

---

### Task 4: Reachable-without-password check and the generated password

**Files:**
- Create: `src/internal/server/startup_auth.go`, `src/internal/server/startup_auth_test.go` (package
  `server`, unit), `src/internal/server/startup_auth_integration_test.go` (package `server_test`)
- Modify: `src/internal/server/server.go` (`Start` calls `s.prepareAuth()` before `loadData`; cron calls
  `s.warnOpenServer(now)`), `src/internal/server/protected.go` (doc only), `src/internal/testutil/client.go`
  (`Options.Banner io.Writer`, passed to `SetBannerOutput` before `Start`)

**Interfaces:**
- Consumes: `Config.RequirePass`, `SetRequirePass(pw, SourceGenerated)`, `AllowNoAuth`, `ProtectedMode`,
  `Bind`, `Dir`; `secretfile.Read`.
- Produces:
  - `func exposedBind(bind []string) bool` (pure)
  - `func (s *Server) reachableWithoutPassword() bool`: password-less, exposed and protected mode off
  - `func (s *Server) prepareAuth() error`
  - `const generatedPasswordFile = "distcache.password"`
  - `func generatePassword() (string, error)`: 32 bytes from `crypto/rand`, hex
  - `func (s *Server) SetBannerOutput(w io.Writer)` (default `os.Stderr`; tests capture)
  - `func (s *Server) warnOpenServer(now time.Time)`: every 10 minutes while open with allow-no-auth
  - `func (s *Server) wouldOpen(change func(view *authView)) bool` with `type authView struct{ bind
    []string; protected, hasPassword, allowNoAuth bool }` (used by Task 5)

- [ ] **Step 1: Write the failing unit tests**

```go
func TestExposedBind(t *testing.T) {
	for _, tc := range []struct {
		bind []string
		want bool
	}{
		{[]string{"127.0.0.1"}, false},
		{[]string{"127.0.0.1", "-::1"}, false},
		{[]string{"localhost"}, false},
		{[]string{"::1"}, false},
		{[]string{"0.0.0.0"}, true},
		{[]string{"*"}, true},
		{[]string{"* -::*"}, true},
		{[]string{"-::*"}, true},
		{[]string{"127.0.0.1", "10.0.0.5"}, true},
		{[]string{"db.internal"}, true},
	} {
		if got := exposedBind(tc.bind); got != tc.want {
			t.Errorf("exposedBind(%q) = %v, want %v", tc.bind, got, tc.want)
		}
	}
}
```

(`bind` values may hold several space-separated addresses, as a config line does; split them.)

- [ ] **Step 2: Write the failing integration tests** (`server_test`; each starts with
  `testutil.StartServer` and a mutate that sets `Bind = []string{"0.0.0.0"}` and protected mode off, plus a
  `bytes.Buffer` via a new `testutil.Options.Banner io.Writer` field that calls `SetBannerOutput`)

```go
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
	if fi, _ := os.Stat(filepath.Join(dir, "distcache.password")); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v, want 0600", fi.Mode().Perm())
	}
	if got := c.DoS("AUTH", pw); got != "+OK" {
		t.Fatalf("AUTH = %s", got)
	}
}
```

Plus, in the same file:
- `TestGeneratedPasswordReusedOnRestart`: second start in the same dir accepts the same password, the banner
  buffer stays empty.
- `TestGeneratedPasswordUnwritableDirFails` (Review Focus 1): `dir` chmod 0500 → `Start` returns an error
  containing the dir path; skip when running as root.
- `TestGeneratedPasswordEmptyFileFails` (Review Focus 2): an empty 0600 `distcache.password` → `Start`
  error containing the path and "delete it to generate a new one".
- `TestGeneratedPasswordInsecureFileFails`: a 0644 file → error containing `chmod 600`.
- `TestAllowNoAuthStaysOpen`: `allow-no-auth yes` → `GET k` replies `(nil)`, no file written.
- `TestProtectedModeOnGeneratesNothing`: protected mode on → no file; a local client works without AUTH.
- `TestGeneratedPasswordReplacedByConfigSet` (Review Focus 5): start with a conf file in the temp dir,
  generated password, `AUTH`, `CONFIG SET requirepass newpw`, `CONFIG REWRITE`; the conf has `requirepass
  "newpw"` and not the generated one; restart → `AUTH newpw` works and the log (captured through a
  `slog` handler on a buffer) contains "is ignored".
- `TestLoopbackOnlyUnchanged`: `testutil.StartServer(t, nil)` → no file, `GET k` works without AUTH.

- [ ] **Step 3: Run** — `go test ./src/internal/server/ -run 'ExposedBind|GeneratedPassword|AllowNoAuth|ProtectedModeOn|LoopbackOnly'` — Expected: FAIL.

- [ ] **Step 4: Implement** per spec 6.2. File write: create `distcache.password.tmp` with
`O_CREATE|O_EXCL|O_WRONLY` mode 0600 (remove a stale tmp first), write, `Sync`, close, `os.Rename`, fsync the
directory. Banner text is exactly the block in spec 6.2 with the real path. Log lines as in spec 6.2. The
table's "protected mode on" row logs its warning; the allow-no-auth row logs at startup and `warnOpenServer`
repeats every 10 minutes.

- [ ] **Step 5: Run again** — Expected: PASS. Also `go test ./src/internal/server/ ./src/internal/web/ ./src/internal/cli/` (nothing else changes).

- [ ] **Step 6: Commit**

```bash
git add src/internal/server src/internal/testutil
git commit -m "feat(server): generate a password when the server is reachable without one"
```

---

### Task 5: Refuse runtime changes that would open the server

**Files:**
- Modify: `src/internal/server/cmd_server.go` (CONFIG SET path), `src/internal/server/startup_auth.go`
- Test: `src/internal/server/startup_auth_integration_test.go`

**Interfaces:**
- Consumes: `wouldOpen` from Task 4.
- Produces: error text `ERR <param> would let clients from other hosts connect without a password; set
  allow-no-auth yes at startup to allow it` where `<param>` is the CONFIG SET argument name as given.

- [ ] **Step 1: Write the failing test** `TestConfigSetCannotOpenServer`: server with bind `0.0.0.0`,
  protected mode off and a password from the mutate; after AUTH, `CONFIG SET requirepass ""` → the error
  above with `requirepass`; server with bind `0.0.0.0`, protected mode on, no password: `CONFIG SET
  protected-mode no` from a local client → the error with `protected-mode`; with `allow-no-auth yes` both
  reply `+OK`. Multi-parameter `CONFIG SET requirepass "" maxmemory 1mb` is refused as a whole and
  `maxmemory` is unchanged (Redis applies CONFIG SET atomically).
- [ ] **Step 2: Run** — `go test ./src/internal/server/ -run ConfigSetCannotOpenServer` — Expected: FAIL.
- [ ] **Step 3: Implement**: before applying a CONFIG SET, build the `authView` the change would produce and
  refuse if `wouldOpen`.
- [ ] **Step 4: Run** — Expected: PASS.
- [ ] **Step 5: Commit**

```bash
git add src/internal/server
git commit -m "feat(server): CONFIG SET cannot make a reachable server password-less"
```

---

### Task 6: `client-output-buffer-limit` parsing

**Files:**
- Create: `src/internal/config/obuf.go`, `src/internal/config/obuf_test.go`
- Modify: `src/internal/config/config.go` (replace the string param)
- Test: `src/internal/server/obuf_differential_test.go` (new, `server_test`, not parallel)

**Interfaces:**
- Produces:
  - `type OutputClass int` with `ClassNormal, ClassReplica, ClassPubSub`
  - `type OutputLimit struct{ Hard, Soft int64; SoftSeconds int64 }`
  - `type OutputLimits [3]OutputLimit`
  - `func ParseOutputLimits(base OutputLimits, v string) (OutputLimits, error)`: groups of four fields;
    class names `normal`, `replica`, `slave`, `pubsub` (case-insensitive); sizes through `ParseMemory`
  - `func (l OutputLimits) String() string`: `normal 0 0 0 slave 268435456 67108864 60 pubsub 33554432 8388608 60`
  - `func (c *Config) OutputLimits() OutputLimits` (atomic pointer load)

- [ ] **Step 1: Write the failing tests**: table for `ParseOutputLimits` (defaults round-trip; `pubsub 32mb
  8mb 60` changes only pubsub; `replica 1gb 0 0` sets the replica class; wrong field count, unknown class,
  negative numbers and non-numbers fail). Differential test against Redis 8.4:

```go
func TestOutputLimitConfigDifferential(t *testing.T) {
	testutil.Differential(t, []testutil.Step{
		testutil.S("", "CONFIG", "GET", "client-output-buffer-limit"),
		testutil.S("", "CONFIG", "SET", "client-output-buffer-limit", "pubsub 32mb 8mb 60"),
		testutil.S("", "CONFIG", "SET", "client-output-buffer-limit", "replica 1gb 0 0 normal 1mb 512kb 10"),
		testutil.S("", "CONFIG", "GET", "client-output-buffer-limit"),
		testutil.S("", "CONFIG", "SET", "client-output-buffer-limit", "bogus 1 2 3"),
		testutil.S("", "CONFIG", "SET", "client-output-buffer-limit", "normal 1 2"),
		testutil.S("", "CONFIG", "SET", "client-output-buffer-limit", "normal -1 0 0"),
		testutil.S("", "CONFIG", "SET", "client-output-buffer-limit", "normal 0 0 0 slave 268435456 67108864 60 pubsub 33554432 8388608 60"),
	}, nil)
}
```

(`Differential` compares DistCache and Redis step by step; an empty `Want` means "same as Redis".)
- [ ] **Step 2: Run** — `go test ./src/internal/config/ -run OutputLimits && go test ./src/internal/server/ -run OutputLimitConfigDifferential` — Expected: FAIL.
- [ ] **Step 3: Implement**; error texts copied from what Redis 8.4 returns in the differential run.
- [ ] **Step 4: Run** — Expected: PASS.
- [ ] **Step 5: Commit**

```bash
git add src/internal/config src/internal/server/obuf_differential_test.go
git commit -m "feat(config): parse client-output-buffer-limit like Redis"
```

---

### Task 7: Enforce output limits and count them in memory (H2)

**Files:**
- Create: `src/internal/server/obuf.go`, `src/internal/server/obuf_test.go` (unit),
  `src/internal/server/obuf_integration_test.go`
- Modify: `src/internal/server/client.go` (`push`, push writer, `info`), `src/internal/server/replication.go`
  (`enqueue`, `sender`; delete `replicaOutputLimit`), `src/internal/server/dispatch.go` (normal-class check
  where the reply is flushed), `src/internal/server/cmd_server.go` (INFO memory and stats),
  `src/internal/server/expire.go` (`performEvictions` uses memory minus replica output), `src/internal/server/server.go` (stats)

**Interfaces:**
- Consumes: `Config.OutputLimits()`, `OutputClass`.
- Produces:
  - `type outputMeter struct{ bytes, msgs atomic.Int64; softSince atomic.Int64 }` embedded in `Client` and
    `replicaConn`
  - `func (m *outputMeter) add(n int64, lim config.OutputLimit, now time.Time) (overLimit bool)` (pure state
    machine: hard, soft timer, reset at or below soft)
  - `func (m *outputMeter) done(n int64)`
  - `func (c *Client) outputClass() config.OutputClass`: replica → replica; subscribed or MONITOR → pubsub;
    else normal
  - `func (s *Server) closeForOutputLimit(c *Client)`: Redis's log line `Client <info> scheduled to be closed
    ASAP for overcoming of output buffer limits.`, `stats.obufDisconnections++`, `evictedClients` unchanged
  - `s.outputBytes` tracker: `normal atomic.Int64`, `replica atomic.Int64`
  - INFO: `mem_clients_normal`, `mem_clients_slaves` (memory), `client_output_buffer_limit_disconnections`
    (stats); `used_memory` = keyspace + both; eviction uses keyspace + normal
  - `CLIENT LIST`: `omem`, `oll`, `tot-mem` real values

- [ ] **Step 1: Write the failing unit test**

```go
func TestOutputMeter(t *testing.T) {
	lim := config.OutputLimit{Hard: 100, Soft: 50, SoftSeconds: 2}
	t0 := time.Unix(1000, 0)
	var m outputMeter
	if m.add(40, lim, t0) {
		t.Fatal("40 bytes closed the client")
	}
	if m.add(20, lim, t0) { // 60 > soft: timer starts
		t.Fatal("soft limit closed at once")
	}
	if m.add(1, lim, t0.Add(time.Second)) {
		t.Fatal("closed before soft-seconds")
	}
	if !m.add(1, lim, t0.Add(3*time.Second)) {
		t.Fatal("not closed after soft-seconds above soft")
	}
	var r outputMeter
	r.add(60, lim, t0)
	r.done(30) // back to 30, at or below soft
	if r.add(1, lim, t0.Add(10*time.Second)) {
		t.Fatal("timer was not reset after draining below soft")
	}
	var h outputMeter
	if !h.add(101, lim, t0) {
		t.Fatal("hard limit not enforced")
	}
}
```

(The soft timer resets when an `add` finds the total at or below soft; `done` only lowers bytes, as in Redis
where the check runs when output is added.)

- [ ] **Step 2: Write the failing integration tests**:
  - `TestStalledSubscriberClosedAtHardLimit`: `CONFIG SET client-output-buffer-limit "pubsub 1mb 0 0"`; a raw
    `net.Conn` subscriber with `SetReadBuffer(4096)` that never reads; publish 64 KiB messages until
    `INFO stats` shows `client_output_buffer_limit_disconnections:1` (poll with a 10 s deadline, at most 2000
    publishes); `INFO memory` `mem_clients_normal` falls back below 1 MiB; a second, reading subscriber got
    every message.
  - `TestSoftLimitAfterSeconds`: `pubsub 0 256kb 1`; stalled subscriber over 256 KiB is not closed at once,
    is closed after more than 1 s with continued publishing.
  - `TestMonitorUsesPubSubLimits`: a stalled MONITOR client under `pubsub 1mb 0 0` with 64 KiB SETs is closed.
  - `TestReplicaOutputLimit`: `replica 1mb 0 0`; a raw connection doing `PSYNC ? -1` that never reads; writes
    of 64 KiB values; the replica connection is closed and `connected_slaves:0`.
  - `TestNormalHardLimitOnHugeReply`: `normal 1mb 0 0`; `SET big` with 2 MiB, `GET big` closes the connection
    (read returns EOF) and the counter increments; with the default `normal 0 0 0` the GET succeeds.
  - `TestUsedMemoryCountsOutput`: with a stalled subscriber holding ~512 KiB, `used_memory` rose by at least
    that much relative to before.
- [ ] **Step 3: Run** — `go test ./src/internal/server/ -run 'OutputMeter|StalledSubscriber|SoftLimit|MonitorUsesPubSub|ReplicaOutputLimit|NormalHardLimit|UsedMemoryCountsOutput'` — Expected: FAIL.
- [ ] **Step 4: Implement** per spec 6.4. `push` adds `len(msg)` before queueing and closes on `overLimit`;
the writer goroutine calls `done(len(msg))` after each write (and for the drained tail on close). The
message-count cap stays. For normal clients, check the reply buffer size where `dispatch.go` flushes the
writer (one atomic load of the limits; skip when `Hard == 0 && Soft == 0`).
- [ ] **Step 5: Run** them and the full package — `go test ./src/internal/server/` — Expected: PASS.
- [ ] **Step 6: Commit**

```bash
git add src/internal/server
git commit -m "feat(server): enforce client output buffer limits in bytes and count them in used_memory"
```

---

### Task 8: Replica link hardening (M1)

**Files:**
- Modify: `src/internal/server/replication.go` (`linkLoop`, `syncWithMaster`, `loadFromMaster`,
  `streamFromMaster`), `src/internal/resp/reader.go` (delete `ReadRaw`)
- Create: `src/internal/server/replication_harden_test.go` (`server_test`), `src/internal/server/replication_fuzz_test.go` (package `server`)

**Interfaces:**
- Produces:
  - `const maxFullSyncBytes = 1 << 40`
  - `func (r *replication) receiveFullSync(br *resp.Reader, hdr string) (path string, n int64, err error)`:
    parses `$<n>`, checks `0 <= n <= maxFullSyncBytes`, copies in 64 KiB chunks to
    `<dir>/temp-replsync-<pid>.dcs` (0600), returns the path; removes the file on any error
  - `func (r *replication) loadFromMasterFile(path string) error` (replaces `loadFromMaster(payload)`)
  - `func (r *replication) syncOnce(host, port string, stop chan struct{}) (err error)`: wraps
    `syncWithMaster` with `recover`, turning a panic into an error and logging the stack
  - `func (r *replication) syncOverConn(conn net.Conn, stop chan struct{}) error`: the part of
    `syncWithMaster` after dialing, so tests and fuzzing drive it over `net.Pipe`

- [ ] **Step 1: Write the failing tests**. A helper `fakeMaster(t, script func(conn net.Conn, br *bufio.Reader))`
  listens on 127.0.0.1, answers `+OK`/`+PONG`/`+OK`/`+OK` to AUTH/PING/REPLCONF x2, reads PSYNC, then runs
  `script`. Tests point a server at it with `REPLICAOF`:
  - `TestReplicaRejectsNegativeLength`: script writes `+FULLRESYNC <40 hex> 0\r\n$-5\r\n`; the server is
    still answering `PING` after 2 s, and the log (captured) has "bad full sync length".
  - `TestReplicaRejectsHugeLength`: `$100000000000000` (> 1 TiB) → same, and no file larger than 0 bytes in
    `dir`.
  - `TestReplicaSyncTruncatedPayloadCleansUp` (Review Focus 3): `$1000\r\n` then 10 bytes, then close; after
    the retry, `filepath.Glob(dir+"/temp-replsync-*")` is empty.
  - `TestReplicaSurvivesGarbageSnapshot`: a 64-byte random payload; server stays up, `INFO replication`
    `master_link_status:down`, then a correct master (a real in-process DistCache) brings it up.
  - `TestReplicaStreamBulkLimit`: after a valid full sync, the stream sends `*3\r\n$3\r\nSET\r\n$1\r\nk\r\n$600000000\r\n`;
    the link drops with a protocol error instead of allocating.
- [ ] **Step 2: Write the fuzz target** `FuzzReplicaSync(f *testing.F)` in package `server`: a server from
  `New(config.Default(), discardLogger)` that never listens; `net.Pipe`; a goroutine plays the handshake
  replies then writes the fuzz bytes and closes; `r.syncOverConn` must return (any error is fine) without
  panicking. Seeds: `"+FULLRESYNC " + 40 hex + " 0\r\n$-5\r\n"`, `"$100000000000\r\n"`, a valid empty snapshot,
  `"+CONTINUE\r\n*1\r\n$4\r\nPING\r\n"`.
- [ ] **Step 3: Run** — `go test ./src/internal/server/ -run 'ReplicaRejects|ReplicaSync|ReplicaSurvives|ReplicaStream|FuzzReplicaSync'` — Expected: FAIL (the negative length panics the test binary before the fix; that counts as the failure).
- [ ] **Step 4: Implement** per spec 6.5; the stream reader uses `MaxBulkLen = cfg.ProtoMaxBulkLen.Load()`
  and `MaxMultiBulk = resp.DefaultMaxMultiBulk`.
- [ ] **Step 5: Run** — same command plus `go test ./src/internal/server/ -run '^$' -fuzz FuzzReplicaSync -fuzztime 30s` — Expected: PASS, no crashers.
- [ ] **Step 6: Commit**

```bash
git add src/internal/server src/internal/resp/reader.go
git commit -m "fix(replication): bound and stream full syncs, recover the link goroutine"
```

---

### Task 9: Value validation and loader fuzzing (M2)

**Files:**
- Create: `src/internal/storage/codec_validate.go`, `src/internal/storage/codec_validate_test.go`,
  `src/internal/storage/codec_fuzz_test.go`, `src/internal/server/aof_fuzz_test.go` (package `server`),
  `src/internal/server/restore_validate_test.go` (`server_test`)
- Modify: `src/internal/storage/codec.go` (`readValue`, `readStream`, `DecodeValue`),
  `src/internal/server/cmd_keys.go:664-668`

**Interfaces:**
- Produces:
  - `var ErrInvalidValue = errors.New("snapshot: invalid value")` (checksum fine, content not)
  - `DecodeValue` returns `ErrBadSnapshot` for version/CRC problems and `ErrInvalidValue` for content
  - RESTORE replies `ERR DUMP payload version or checksum are wrong` for `ErrBadSnapshot` and `ERR Bad data
    format` for `ErrInvalidValue` (Redis's two replies)
  - `func validateStream(s *ds.Stream, groups []decodedGroup) error` and helpers in `codec_validate.go`
  - test helper (in `_test.go`): `func encodeRaw(t testing.TB, typ byte, body []byte) []byte` that adds
    version and a correct CRC64

- [ ] **Step 1: Write the failing table test** `TestDecodeValueRejects` with one case per rule of spec 6.6:
  NaN zset score; duplicate zset member; duplicate set member; duplicate hash field; negative hash field
  expiry; stream IDs `10-0, 5-0`; duplicate stream ID; `0-0` entry; odd field count; zero field count;
  `LastID` below the last entry; `MaxDeletedID` above `LastID`; `EntriesAdded` below the count; duplicate
  group; duplicate consumer; PEL with undeclared consumer; duplicate PEL ID; PEL ID above group last-delivered;
  unknown type code; the audit's fuzzer body
  (`"\x05\x0100\x02\x010\x010000000\x01000\xe5\xe5\xe5\xe5\xe50\x00\x00\x010000000000"`). Each must return
  `ErrInvalidValue` (the last may return `ErrBadSnapshot`; it must not panic). And
  `TestDecodeValueAcceptsDeletedPEL`: a PEL entry whose ID is not in the stream but is ≤ last-delivered
  decodes fine (call 18).
- [ ] **Step 2: Write the fuzz targets**: `FuzzDecodeValue(f)` (wraps fuzz bytes with `encodeRaw` for each
  type code, calls `DecodeValue`, and on success re-encodes and decodes again to the same bytes);
  `FuzzDecode(f)` (fuzz bytes as a snapshot body with a valid header and checksum, through `Decode` with a
  no-op `LoadFunc`); `FuzzLoadAOF(f)` in package `server` (write the bytes to a temp AOF and call
  `s.loadAOF(path)` on a `New(...)` server that never listens; must return without panic). Seed each with the
  rejection table's inputs and one valid value per type.
- [ ] **Step 3: Write the failing integration test** `TestRestoreRejectsInvalid`: build each payload by
  `DUMP` of a valid key (a one-member zset; a two-entry stream), patch the bytes (the score's 8 bytes to a NaN
  bit pattern; the second entry's ID below the first), and recompute the trailing CRC with
  `crc64.Checksum(body, crc64.MakeTable(crc64.ECMA))` as `storage/codec.go` does. `RESTORE` of each →
  `-ERR Bad data format`; a payload with one CRC byte flipped → `-ERR DUMP payload version or checksum are
  wrong`.
- [ ] **Step 4: Run** — `go test ./src/internal/storage/ ./src/internal/server/ -run 'DecodeValue|RestoreRejects|Fuzz'` — Expected: FAIL.
- [ ] **Step 5: Implement** per spec 6.6; `readStream` collects groups, consumers and PEL entries into
  local slices, validates, then builds the `ds.Stream` (so `CreateGroup`/`Consumer` are only called on
  validated, unique names).
- [ ] **Step 6: Run** the tests, then each fuzz target for 30 s:
  `go test ./src/internal/storage/ -run '^$' -fuzz FuzzDecodeValue -fuzztime 30s` (and `FuzzDecode`,
  and `FuzzLoadAOF` in `./src/internal/server/`). Expected: PASS, no crashers. Commit any crasher the fuzzer
  found under `testdata/fuzz/` after fixing it.
- [ ] **Step 7: Commit**

```bash
git add src/internal/storage src/internal/server
git commit -m "fix(storage): validate decoded values; fuzz RESTORE, snapshot and AOF loaders"
```

---

### Task 10: AUTH pacing and failure visibility (L3)

**Files:**
- Create: `src/internal/server/auththrottle.go`, `src/internal/server/auththrottle_test.go` (unit),
  `src/internal/server/auththrottle_integration_test.go`
- Modify: `src/internal/server/dispatch.go` (`processCommand`), `src/internal/server/cmd_server.go`
  (`cmdAuth`, `cmdHello`, INFO stats), `src/internal/server/server.go`

**Interfaces:**
- Produces:
  - `type authThrottle struct{ ... }` with `now func() time.Time` and `sleep func(ctx context.Context, d time.Duration) error` for tests
  - `func newAuthThrottle(now func() time.Time) *authThrottle`
  - `func sourceKey(a net.Addr) netip.Prefix` (IPv4 /32, IPv6 /64, Unix socket → a fixed prefix)
  - `func (t *authThrottle) wait(ctx context.Context, src netip.Prefix) error` (returns at once when the
    source has fewer than 10 failures in the window; otherwise takes a token from a per-source bucket of
    rate 10/s, burst 1)
  - `func (t *authThrottle) fail(src netip.Prefix, user string, addr string)`
  - constants `authFreeFailures = 10`, `authWindow = 60 * time.Second`, `authRate = 10`, `authMaxSources = 65536`,
    `authLogEvery = 10 * time.Second`
  - INFO stats `acl_access_denied_auth`

- [ ] **Step 1: Write the failing unit tests** (fake clock, `sleep` records durations): 10 failures → no
  wait; 11th attempt waits ~100 ms; 20 attempts in a burst wait in total ≥ 1 s; after `authWindow` with no
  failures the source is free again; a success does not clear the count; IPv6 addresses in one /64 share a
  source, another /64 does not; inserting 65,537 sources keeps the map at 65,536 and drops the oldest;
  `wait` returns `ctx.Err()` promptly when the context is cancelled.
- [ ] **Step 2: Write the failing integration tests**:
  - `TestAuthFailuresCounted`: server with `requirepass`; 3 wrong `AUTH` → `INFO stats` has
    `acl_access_denied_auth:3`; replies stay `-WRONGPASS invalid username-password pair or user is disabled.`
  - `TestAuthPacedAfterFailures`: 30 pipelined wrong `AUTH` on one connection take at least 1.5 s (20 paced at
    10/s); with `auth-throttle no` they take under 0.5 s.
  - `TestAuthPacingDoesNotBlockOthers`: while one connection is being paced, another authenticated
    connection from the same host runs `SET`/`GET` with each reply under 50 ms, and `FLUSHALL` completes
    (the wait is outside execGate and locks).
  - `TestAuthDifferential` (not parallel): AUTH with one and two arguments, wrong password, no password
    configured, HELLO AUTH, against Redis 8.4 with `requirepass` set on both via `CONFIG SET`.
- [ ] **Step 3: Run** — `go test ./src/internal/server/ -run 'Auth(Throttle|Failures|Paced|Pacing|Differential)|SourceKey'` — Expected: FAIL.
- [ ] **Step 4: Implement** per spec 6.7. In `processCommand`, before `call`, when `cmd.Name` is `auth`, or
  `hello` with an `AUTH` argument, and `c.multi == nil && !c.isMaster` and `cfg.AuthThrottle` is on: `wait`
  with a context cancelled when the client disconnects or the server shuts down. Handlers call `fail` on a
  wrong password. The sampled log line is the text in spec 6.7.
- [ ] **Step 5: Run** — Expected: PASS.
- [ ] **Step 6: Commit**

```bash
git add src/internal/server
git commit -m "feat(server): pace AUTH after repeated failures and count them in INFO"
```

---

### Task 11: Reply nesting limit (L4)

**Files:**
- Modify: `src/internal/resp/reader.go` (`ReadValue` → `readValue(depth int)`), `src/internal/resp/fuzz_test.go`
- Test: `src/internal/resp/reader_test.go`, `src/internal/cli/conn_test.go`

**Interfaces:**
- Produces: `Reader.MaxDepth int` (0 means `DefaultMaxDepth`), `const DefaultMaxDepth = 1000`; error
  `&ProtocolError{"too many nested levels"}`.

- [ ] **Step 1: Write the failing tests**: `TestReadValueDepthLimit` (`"*1\r\n"` × 1001 + `":1\r\n"` →
  ProtocolError; × 1000 → ok); `TestReadValueDeepInputNoStackOverflow` (`"*1\r\n"` × 8,000,000 + `":1\r\n"`
  returns the error, not a fatal stack overflow); a `FuzzReadValue` seed with deep nesting; in `cli`,
  `TestCLIRejectsDeepReply` (a fake server replying with 2000 levels → the CLI prints an error line and
  exits non-zero).
- [ ] **Step 2: Run** — `go test ./src/internal/resp/ ./src/internal/cli/ -run 'Depth|DeepInput|DeepReply'` — Expected: FAIL (the 8M case crashes the test binary).
- [ ] **Step 3: Implement**; attributes (`|`) count as a level.
- [ ] **Step 4: Run** — Expected: PASS.
- [ ] **Step 5: Commit**

```bash
git add src/internal/resp src/internal/cli
git commit -m "fix(resp): limit reply nesting so a hostile server cannot crash distcache-cli"
```

---

### Task 12: File modes (L7)

**Files:**
- Modify: `src/internal/server/persistence.go:108`, `src/internal/server/propagate.go:152,299,403`,
  `src/internal/server/server.go` (startup mode warnings)
- Create: `src/internal/server/filemode_test.go` (`server_test`, `//go:build unix`)

**Interfaces:**
- Produces: `const dataFileMode = 0o600`; `func (s *Server) warnLooseFileModes()` (one warning per existing
  snapshot or AOF file with `mode&0o077 != 0`: "<path> is readable by other users (mode 0644); run chmod 600
  <path>").

- [ ] **Step 1: Write the failing tests**: `TestDataFilesAre0600` (SAVE, `appendonly yes`, BGREWRITEAOF →
  `dump.dcs` and `appendonly.aof` are 0600 even with umask 0); `TestLooseModeWarned` (a 0644 `dump.dcs`
  present at start → log contains `chmod 600` and the mode is still 0644 afterwards).
- [ ] **Step 2: Run** — `go test ./src/internal/server/ -run 'DataFilesAre0600|LooseModeWarned'` — Expected: FAIL.
- [ ] **Step 3: Implement**: `os.OpenFile(..., dataFileMode)` everywhere a data file or temp file is created
  (replace `os.Create`).
- [ ] **Step 4: Run** — Expected: PASS.
- [ ] **Step 5: Commit**

```bash
git add src/internal/server
git commit -m "fix(server): create snapshot and AOF files 0600 and warn about loose modes"
```

---

### Task 13: Deployment files use secrets

**Files:**
- Modify: `deploy/docker/Dockerfile`, `deploy/docker/docker-compose.yml`, `deploy/systemd/distcache.service`,
  `deploy/distcache.conf`, `deploy/kubernetes/base/{statefulset,configmap,kustomization}.yaml`,
  `deploy/kubernetes/overlays/replication/{replica-statefulset,kustomization}.yaml`
- Create: `deploy/kubernetes/base/networkpolicy.yaml`, `deploy/docker/secrets/.gitignore` (ignores
  everything but itself; Compose reads `./secrets/distcache_password`)
- Modify: `src/test/smoke/smoke_test.go`, `.github/workflows/ci.yml` (`package` job)

**Interfaces:**
- Produces: smoke env `SMOKE_PASSWORD_FROM_LOGS=1` (read the 64-hex password from `docker logs` output passed
  in `SMOKE_LOGS_FILE`).

- [ ] **Step 1: Update the files** per spec 6.3:
  - Dockerfile header: `docker run --rm -p 127.0.0.1:6379:6379 -v distcache-data:/data distcache:dev`, then
    `docker logs <container>` shows the generated password; a second example with
    `-v ./pw:/run/secrets/distcache_password:ro`. `CMD` unchanged, with a comment: "protected mode is off
    because every container client is remote; without a password the server generates one (see docker
    logs) unless DISTCACHE_ALLOW_NO_AUTH=yes".
  - Compose: top-level `secrets: distcache_password: file: ./secrets/distcache_password`; both services list
    it; replica `environment: DISTCACHE_MASTERAUTH_FILE: /run/secrets/distcache_password`; no password in
    `command`; `ulimits: nofile: 65536`. Header shows `mkdir -p secrets && openssl rand -hex 32 >
    secrets/distcache_password && chmod 600 secrets/distcache_password`.
  - Kubernetes: Secret volume at `/run/secrets/distcache` (`defaultMode: 0440`); ConfigMap gains
    `requirepass-file /run/secrets/distcache/password`; the replica overlay patches in `masterauth-file
    /run/secrets/distcache/password`; no `args` beyond the config path (replica keeps `--replicaof`);
    `automountServiceAccountToken: false`; `networkpolicy.yaml` per spec 6.3; comment "traffic is cleartext".
  - systemd: `LoadCredential=password:/etc/distcache/password`,
    `Environment=DISTCACHE_PASSWORD_FILE=%d/password`, `UMask=0077`; header shows creating the 0600 file.
  - `distcache.conf`: commented `requirepass-file`, `allow-no-auth no`, the three
    `client-output-buffer-limit` lines, `maxmemory` placeholder comment, `timeout` advice.
- [ ] **Step 2: Smoke test**: when `SMOKE_PASSWORD_FROM_LOGS=1`, read `SMOKE_LOGS_FILE`, find the 64-hex
  line inside the banner, use it as the password; assert `GET` without AUTH is `-NOAUTH Authentication
  required.` first.
- [ ] **Step 3: CI `package` job**: run the container twice: (a) a 0444 file mounted at
  `/run/secrets/distcache_password:ro`, no password flags, `SMOKE_PASSWORD` from the file; (b) no password,
  `docker logs dc > logs.txt`, `SMOKE_PASSWORD_FROM_LOGS=1 SMOKE_LOGS_FILE=logs.txt`. Kustomize render stays.
- [ ] **Step 4: Verify**: `kubectl kustomize deploy/kubernetes/base` and the overlay render (or, without
  kubectl, `go run` nothing: just YAML-lint with `python3 -c 'import yaml,sys; [list(yaml.safe_load_all(open(f))) for f in sys.argv[1:]]' deploy/kubernetes/*/*.yaml deploy/kubernetes/overlays/*/*.yaml deploy/docker/docker-compose.yml`);
  `make docker` and both runs locally if Docker is available; `go vet -tags smoke ./src/test/smoke/`.
  Expected: renders cleanly, both smoke runs PASS.
- [ ] **Step 5: Commit**

```bash
git add deploy src/test/smoke .github/workflows/ci.yml
git commit -m "feat(deploy): secrets instead of passwords in arguments; NetworkPolicy; smoke both auth paths"
```

---

### Task 14: CI and release hardening (L5)

**Files:**
- Modify: `.github/workflows/ci.yml`, `.github/workflows/release.yml`, `deploy/docker/Dockerfile` (digests),
  `Makefile` (`fuzz` target)
- Create: `.github/dependabot.yml`

**Interfaces:**
- Produces: `make fuzz FUZZTIME=30s` running, one after another: `FuzzDecodeValue`, `FuzzDecode`
  (`./src/internal/storage`), `FuzzLoadAOF`, `FuzzReplicaSync` (`./src/internal/server`), `FuzzReadValue`
  and the existing resp fuzzers (`./src/internal/resp`).

- [ ] **Step 1: Pin**: resolve each action tag to its commit SHA with `gh api repos/<owner>/<repo>/git/ref/tags/<tag>`
  (dereference annotated tags) and write `uses: actions/checkout@<sha> # v4.x.y`. Resolve image digests with
  `docker buildx imagetools inspect golang:1.27.3` and `gcr.io/distroless/static-debian12:nonroot` and
  `redis:8.4`; write `image@sha256:... # tag`.
- [ ] **Step 2: `ci.yml`**: top-level `permissions: contents: read`; `persist-credentials: false` on every
  checkout; a `fuzz` job running `make fuzz FUZZTIME=30s` on ubuntu.
- [ ] **Step 3: `release.yml`**: top-level `permissions: {}`; job `test` (`contents: read`) runs `make test`
  and `make test-e2e`; job `build` (`contents: read`) runs `make dist` and uploads `dist/` with
  `actions/upload-artifact`; job `publish` (`needs: [test, build]`, `contents: write`, `packages: write`)
  downloads the artifact, runs `gh release create`, logs in and pushes the image. All checkouts
  `persist-credentials: false`.
- [ ] **Step 4: `dependabot.yml`**: `github-actions` (directory `/`) and `docker` (directory `/deploy/docker`),
  weekly.
- [ ] **Step 5: Verify**: `make fuzz FUZZTIME=5s` passes locally; `python3 -c 'import yaml; ...'` loads all
  three YAML files; `grep -E 'uses: [^@]+@v[0-9]' .github/workflows/*.yml` prints nothing.
- [ ] **Step 6: Commit**

```bash
git add .github Makefile deploy/docker/Dockerfile
git commit -m "ci: least-privilege tokens, pinned actions and images, split release, fuzz job"
```

---

### Task 15: E2E, functional and load coverage

**Files:**
- Create: `src/test/e2e/auth_sources_test.go`, `src/test/functional/slow_subscriber_test.go`,
  `src/test/load/security_test.go` (`//go:build load`)

**Interfaces:**
- Consumes: `startProc`/`startProcConf` from `src/test/e2e/resilience_test.go` (extend `startProc` with an
  `env []string` variant `startProcEnv(t, dir string, env []string, args ...string) *proc` if it has none,
  and a way to start without the default `--bind 127.0.0.1` for the generated-password test).

- [ ] **Step 1: E2E tests** (go-redis): `TestPasswordFileEnv` (`DISTCACHE_PASSWORD_FILE` to a 0600 file →
  go-redis with that password works, without it gets NOAUTH); `TestPasswordFileInsecureExits` (0644 →
  process exits non-zero within 5 s, stderr contains `chmod 600`); `TestPasswordAndFileBothExits`;
  `TestGeneratedPasswordProcess` (`--bind 0.0.0.0 --protected-mode no`: stderr has the banner, the file is
  0600, restart prints no banner and the same password works); `TestAllowNoAuthEnv`
  (`DISTCACHE_ALLOW_NO_AUTH=yes` → open, log has "without a password"); `TestTLSPortRefusedProcess`.
- [ ] **Step 2: Functional test** `TestSlowSubscriberDoesNotTakeServerDown`: a cache workload of 4 clients
  doing SET/GET while a stalled subscriber receives a publish flood under `pubsub 2mb 1mb 5`: the workload has
  zero errors and the subscriber is disconnected.
- [ ] **Step 3: Load scenarios** (invariants, not throughput): `TestLoadStalledSubscriber` (publisher flood
  for `LOAD_DURATION`, one stalled and N reading subscribers: stalled closed, readers got every message,
  `used_memory` stays under 64 MiB + dataset); `TestLoadAuthFailureFlood` (one connection pipelining wrong
  AUTH while `LOAD_CLIENTS` authenticated clients run SET/GET: their errors are 0; the failed AUTH count over
  the run is at most `10 + 10*seconds + slack`).
- [ ] **Step 4: Run** — `make test-e2e`, `make test-functional`, `make test-load LOAD_DURATION=5s LOAD_CLIENTS=10` — Expected: PASS.
- [ ] **Step 5: Commit**

```bash
git add src/test
git commit -m "test: e2e, functional and load coverage for credentials, output limits and AUTH pacing"
```

---

### Task 16: Security docs

**Files:**
- Create: `SECURITY.md`, `docs/threat-model.md`, `docs/guides/05-security.md`
- Modify: `docs/guides/03-deployment.md`, `docs/redis-compatibility.md`, `README.md`, `docs/features.md`,
  `docs/testing.md` (fuzz targets, `make fuzz`), `CLAUDE.md` (new env vars, `secretfile`, generated password
  rule for tests: "bind 127.0.0.1 or set allow-no-auth")

- [ ] **Step 1: Write** per spec section 11: `SECURITY.md` (GitHub private vulnerability reporting link,
  fallback `rabbi.se@gmail.com`, acknowledge within 7 days, fix target 90 days, supported: latest minor
  release line); `docs/threat-model.md` (spec section 2 plus trust boundaries as a Mermaid diagram and the
  audit findings table with their status after part A); `05-security.md` (sources table from 6.1, the
  generated-password table from 6.2, output limits, AUTH pacing, hardening checklist: `timeout`,
  `maxclients`, `rename-command`, NetworkPolicy, "traffic is cleartext until TLS: private network or a mesh");
  deployment guide sections for Docker/Compose/Kubernetes/systemd secrets; compatibility doc rows for output
  limits and the divergences 7.3 items 1, 2 and 4; README quick start with the `docker logs` step; a
  "Release notes: action needed" section in `05-security.md` with the protected-mode-off upgrade path from
  spec 7.1.
- [ ] **Step 2: Verify** — `make docs-commands && git diff --exit-code docs/commands.md` (no command changes
  expected); every relative link in the new files resolves (`grep -o '](\([^)]*\))'` and `test -e`).
- [ ] **Step 3: Commit**

```bash
git add SECURITY.md docs README.md CLAUDE.md
git commit -m "docs: security policy, threat model and security guide"
```

---

### Benchmarks (controller, after Task 16)

Run on the remote test server, report as measured: `scripts/bench-compare.sh master HEAD` (plain path:
output accounting and the normal-class flush check) and a pub/sub fan-out run with `distcache-bench -t
publish` if available, else `redis-benchmark`-style PUBLISH with 50 subscribers. Record raw numbers in
`docs/benchmarks.md` under a dated heading.
