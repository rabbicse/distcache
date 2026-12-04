# Secure by default

Status: decisions approved by the user on 2026-12-04 ("go with your picks", "security first"). Every other
decision in this document is listed under "Calls made by the designer" (section 4) and can be revisited.

Inputs: the security audit of 2026-12-04 (scratchpad `security/2026-12-04-security-audit.md`, 2 High, 3
Medium, 7 Low, 6 Info findings), `docs/redis-compatibility.md`, `deploy/`, `scripts/release.sh`,
`.github/workflows`, and the code in `src/internal/{config,server,web,resp,storage,cli}`.

## 1. Intent

Today DistCache is as safe as Redis when it is configured well, and as unsafe as Redis when it is not. The
container image ships with protected mode off and no password, so `docker run -p 6379:6379 image` serves
anyone who can reach the host. Passwords can only be given on the command line or in the config file.
There are no users other than `default`, no TLS, and one client that never reads can make the server buffer
gigabytes.

This project makes the safe setup the one you get without trying:

- A server that clients from other hosts can reach always needs a password, unless the operator turns that
  off by name.
- Credentials come from files and environment variables that the binary reads itself, never from argv.
- Applications get their own ACL users with the permissions they need, in Redis 8.4 syntax.
- Client and replication traffic can be encrypted with TLS, in Redis 8.4 config names.
- Each OS has an installer that writes a secure config and prints the password once.
- The High and Medium audit findings are fixed, and the Low ones are fixed or deferred with a reason.

Clients must not notice any of this beyond having to authenticate. Replies, error strings (`NOAUTH`,
`WRONGPASS`, `NOPERM`) and ACL syntax follow Redis 8.4.

## 2. Threat model

**Assets.** The dataset; the credentials (passwords, ACL hashes, TLS keys); the data files on disk;
availability of the process; the integrity of replicas and the AOF.

**Attackers considered.**

| Attacker | Example | What this project does |
|---|---|---|
| Anyone who can reach the RESP port | Port published on `0.0.0.0` by Docker, a flat pod network, a cloud VPC | Exposed servers always need a password (section 6.2); AUTH is paced after failures (6.7); TLS (6.10) |
| An authenticated application client | A web app whose credentials leaked, a buggy job | ACL users limit commands, keys and channels (6.9); output buffer limits (6.4); RESTORE validation (6.6) |
| A stalled or slow consumer | A subscriber paused in a debugger | Output buffer limits by bytes (6.4) |
| A malicious or impersonated master | `REPLICAOF attacker`, or a man in the middle on the replication link | Bounded, streamed full sync and validation (6.5); `recover` on the link; TLS for replication (6.10) |
| A network observer | Shared L2, a compromised node, traffic mirroring | TLS on the RESP port and replication (6.10) |
| A local unprivileged user on the host | Another account on a shared VM | Secret files and data files are 0600 and checked (6.1, 6.8) |
| Someone reading process metadata | `ps`, `docker inspect`, `/proc/<pid>/cmdline`, crash reports | Secrets never on argv; env variables cleared after reading (6.1) |
| A compromised CI dependency | A retagged GitHub Action | Pinned actions and images, least-privilege tokens, split release job (6.12) |
| A malicious server, for distcache-cli | A user points the CLI at a hostile host | Reply nesting limit (6.11) |

**Out of scope.** Root or the server's own user on the host (they can read memory and secret files). Memory
dumps, swap and core files. Denial of service by sheer connection volume beyond `maxclients` (use the
network). Side channels other than password-compare timing. Lua scripts that allocate without bound or loop
forever under a write lock (audit I2: same as Redis, deferred, see section 9). At-rest encryption is the
separate `encryption-at-rest` project.

## 3. Goals, non-goals, anti-goals

**Goals**
1. No configuration in which clients from other hosts can run commands without a password, unless
   `allow-no-auth yes` or `DISTCACHE_ALLOW_NO_AUTH=yes` says so.
2. Passwords from `requirepass-file`, `DISTCACHE_PASSWORD`, `DISTCACHE_PASSWORD_FILE`, or Docker/Kubernetes
   secret files, read by the binary. Every shipped example stops passing secrets as arguments.
3. ACL users: AUTH/HELLO with a username, `ACL SETUSER/DELUSER/GETUSER/LIST/USERS/WHOAMI/CAT/DRYRUN/GENPASS/
   LOAD/SAVE/LOG`, `user` lines and `aclfile`, with Redis 8.4 replies for everything implemented.
4. TLS on a `tls-port` and for replication, optional mutual TLS, Redis 8.4 config names.
5. Output buffer limits enforced by bytes for the normal, replica and pubsub classes, counted in
   `used_memory`.
6. A replica survives any byte stream from its master. RESTORE and every loader reject malformed values.
7. Installers for Linux (script, .deb, .rpm, systemd), macOS (Homebrew, launchd) and Windows (zip, service,
   preview), all sharing `distcache-server --init`.
8. `SECURITY.md` and a threat model document.

**Non-goals**
- ACL selectors (`(...)` rules), `ACL LOG` entries for key and channel denials in scripts beyond what Redis
  logs, per-key-spec read/write flags (section 6.9 explains the approximation).
- Certificate-based authentication to an ACL user (Redis does not have it).
- Hot reload of `requirepass-file` when the file changes.
- MSI packages for Windows (later). Windows stays a preview.
- Lua memory limits (audit I2).

**Anti-goals**
- No change to replies or error strings that Redis 8.4 clients depend on, except the documented cases in
  section 7.3, each of which only refuses something that would open the server.
- No third-party Go module in the root module. Build tools in CI (nfpm, cosign) are fine; they never enter
  `go.mod`.
- No secret in a log line, INFO field, error message, CONFIG REWRITE output (unless it came from the config
  file or CONFIG SET, as in Redis), or process argument list that DistCache itself creates.
- No silent breakage: every behaviour change on upgrade prints a clear log line saying what changed and how
  to get the old behaviour.

## 4. Decisions

### Decisions (approved 2026-12-04)

1. **Credentials are read by the server binary.** The image is distroless with no shell. Sources:
   `requirepass` in the config, `DISTCACHE_PASSWORD`, or `DISTCACHE_PASSWORD_FILE` (Docker and Kubernetes
   secrets). Compose, Kubernetes and systemd examples stop passing passwords as arguments.
2. **Usernames and basic ACL users.** `DISTCACHE_USERNAME` plus a password creates a named admin user and
   turns off the password-less `default` user. AUTH/HELLO with a username, `ACL SETUSER/DELUSER/GETUSER/
   LIST/USERS/WHOAMI/CAT/DRYRUN/GENPASS/LOAD/SAVE`, `user` lines and an `aclfile`. Rules: `on`/`off`,
   `>pass`, `<pass`, `#hash`, `nopass`, `resetpass`, `~pattern`, `%R~`/`%W~`, `allkeys`, `+cmd`/`-cmd`,
   `+@category`/`-@category`, `allcommands`, `&channel`, `allchannels`, `reset`. Key checks go through the
   command table's key positions, the same specs that drive shard locking. The web console logs in with
   username and password. Replication uses `masteruser` and `masterauth`.
3. **First start without a password while reachable from other hosts**: generate a strong random password,
   save it in the data directory with mode 0600, print it once (as Elasticsearch does). Running with no
   authentication needs `DISTCACHE_ALLOW_NO_AUTH=yes` or the matching `allow-no-auth yes`. Loopback-only
   servers keep today's protected-mode behaviour.
4. **Installers** per OS sharing `distcache-server --init` (secure config, random password, 0600, correct
   owner, password printed once): Linux script and .deb/.rpm with a systemd unit running as `distcache`;
   macOS Homebrew formula and launchd plist; Windows zip and a Windows service under `%ProgramData%`
   (preview, MSI later).
5. **TLS** on the RESP port and replication with Redis 8.4 names (`tls-port`, `tls-cert-file`,
   `tls-key-file`, `tls-ca-cert-file`, `tls-auth-clients`, `tls-replication`, `tls-protocols`,
   `tls-ciphersuites`, ...) on `crypto/tls`. Mutual TLS optional.
6. **Audit fixes**: H2 output buffer limits in bytes, counted in `used_memory`; M1 replica link hardening;
   M2 RESTORE/DCSNAP validation and fuzz tests for RESTORE, the snapshot and AOF loaders and the replication
   reader; L3 AUTH brute-force throttling with Redis-compatible replies; L4 depth limit in the CLI's
   `ReadValue`; L5 CI permissions, pinned actions and base images, least-privilege release; L7 0600 for
   config rewrite and data files. Plus `SECURITY.md` and a threat model document.

### Calls made by the designer

1. The "reachable without a password" trigger is: no password for an enabled `default` user, at least one
   non-loopback TCP listener, **and protected mode off**. With protected mode on, remote clients are already
   refused (Redis behaviour), so nothing is generated and a warning is logged instead. This keeps
   `distcache-server` with no arguments (default bind `0.0.0.0`, protected mode on) working for local
   clients without a password, as today.
2. The container image keeps `--protected-mode no` in its `CMD`. With call 1 that no longer means "open": it
   means "generate a password unless one is given". The audit suggested protected mode on, but in a
   container every client is non-loopback, so protected mode would refuse all of them and the generated
   password would never be used.
3. The generated password is 64 hex characters from `crypto/rand` (256 bits, the same format as
   `ACL GENPASS`), stored in `<dir>/distcache.password`, mode 0600, and printed once to standard error in a
   framed block. It is never written to the log file; the log gets a line naming the file.
4. Precedence of sources: built-in default < config file (with includes) < environment < command-line
   arguments. Setting both `DISTCACHE_PASSWORD` and `DISTCACHE_PASSWORD_FILE` is a startup error.
5. When no password source is configured at all and `/run/secrets/distcache_password` exists, it is used
   (and logged by path). This makes a Compose secret named `distcache_password` work with no variables.
6. New directives `requirepass-file` and `masterauth-file`; they are immutable (startup only), because a
   settable path plus `CONFIG GET requirepass` would let an admin client read any file the secret-file rule
   accepts.
7. Secret files follow the encryption-at-rest rule: regular file; either mode `& 0o077 == 0` and owned by
   the effective uid or root, or inside `/run/secrets` with no write bit. It lives in a new shared package
   `src/internal/secretfile` that the encryption project's key-file check also uses.
8. Environment variables holding secrets are removed from the process environment after reading
   (`os.Unsetenv`), so nothing the server starts inherits them.
9. CONFIG REWRITE never writes a password that came from the environment, a secret file or generation. A
   password from the config file, the command line or CONFIG SET is rewritten as Redis does.
10. A password on the command line still works (Redis compatibility) but logs a warning that names the
    safer options.
11. While the server runs with `allow-no-auth yes` and is reachable without a password, it logs a warning at
    startup and every 10 minutes.
12. At runtime, `CONFIG SET requirepass ""`, `CONFIG SET protected-mode no`, `ACL SETUSER default nopass`
    and `ACL SETUSER default on` are refused when they would make a reachable server password-less and
    `allow-no-auth` is off. This is a deliberate divergence from Redis (section 7.3).
13. AUTH throttling: per source (IPv4 address, IPv6 /64, Unix socket as one source), after 10 failed
    attempts within 60 s, every further AUTH or HELLO AUTH from that source waits for a token from a bucket
    that refills at 10 per second. The wait happens before the password is checked and outside all locks.
    Success never skips the wait. Replies are unchanged. `auth-throttle yes|no` (default yes) turns it off.
    The tracker holds at most 65,536 sources and drops the oldest.
14. MONITOR clients use the pubsub class's output limits. Redis counts them as normal clients, whose default
    limit is unlimited; their output is asynchronous here, like pub/sub, so it needs a bound.
15. `pubsub-max-queued-messages` stays as a second cap by count (DistCache extension).
16. Client output bytes are added to `used_memory`, and eviction ignores replica output buffers, as Redis
    does (`freeMemoryGetNotCountedMemory`).
17. Replica full sync is streamed to a temporary file in `dir` (mode 0600), validated while loading, with a
    hard sanity bound of 1 TiB and a check that the length is not negative.
18. A stream PEL entry that refers to an ID no longer in the stream is valid (Redis keeps PEL entries after
    `XDEL`), and so is a PEL ID above the group's last-delivered ID (`XGROUP SETID` backwards, `XCLAIM ...
    FORCE`). "Dangling" means a PEL entry whose consumer is not declared in its group. A dangling entry, a
    duplicate PEL ID, or PEL IDs that are not strictly ascending are rejected.
19. Data files (snapshot, AOF, their temp files, the generated password, the aclfile) are created 0600.
    Existing files keep their mode until they are next rewritten. CONFIG REWRITE keeps the existing config
    file's mode and creates new files 0600.
20. `tls-port` with a non-zero value becomes a startup error in part A ("TLS arrives in a later release"),
    until part C implements it.
21. ACL `%R~`/`%W~` are checked per command, not per key spec: a key of a `readonly` command needs read
    access, a key of a `write` command needs read and write access. For multi-key commands where Redis
    gives different keys different flags (`LMOVE`, `COPY`, `*STORE`), this is stricter than Redis, never
    looser. Plain `~pattern` (read and write) matches Redis exactly.
22. ACL categories per command come from Redis 8.4's `COMMAND INFO`, checked in as a generated table, with a
    differential test that compares it to a live Redis 8.4 when one is available.
23. `ACL LIST` and `ACL GETUSER` show the real SHA-256 hash (`#<64 hex>`), as Redis does, instead of today's
    `#<redacted>`.
24. When `DISTCACHE_USERNAME` is set, that user is (re)defined after the config and aclfile are loaded as
    `reset on #<hash> ~* &* +@all`, and `default` is turned off if it has no password. If `default` has a
    password, it is left alone.
25. `--init` writes the password to a separate file (`requirepass-file`), not into the config, so the
    config can be shared or diffed. Installed services bind loopback only by default; the operator opens
    them up.
26. Packages are built with nfpm run through `go run github.com/goreleaser/nfpm/v2/cmd/nfpm@<pinned>` in
    the release script, so it never enters `go.mod`. .deb starts the service after install; .rpm only
    enables it (each distribution's convention).
27. Homebrew: a separate tap repository `rabbicse/homebrew-distcache`; the formula template lives in this
    repo at `deploy/homebrew/distcache.rb.tmpl` and the release renders it with checksums.
28. Windows service support uses the Service Control Manager through `syscall` (advapi32), in a new
    `src/internal/winsvc` package, so no `golang.org/x/sys` dependency.
29. Release artifacts get buildx provenance and SBOM, and cosign keyless signatures for the image and
    `SHA256SUMS` (part D).
30. `SECURITY.md` asks for reports through GitHub private vulnerability reporting only (no email address),
    and supports the latest minor release line.
31. The work ships in four parts, each releasable: A (credentials, first-start password, output limits,
    audit hardening), B (ACL users), C (TLS), D (installers and signed releases).

### Review decisions (approved by the user 2026-12-04, "go with your picks")

1. The part A release is **2.0.0**, with an "Action needed" upgrade note.
2. The container image keeps `--protected-mode no` and relies on the generated password (call 2).
3. The stricter-than-Redis divergences in section 7.3 are accepted.
4. Homebrew uses the separate tap `rabbicse/homebrew-distcache` (call 27).
5. Vulnerability reports go through GitHub private vulnerability reporting only (call 30).
6. The release workflow's `publish` job gets `id-token: write` for cosign keyless signing (call 29).

## 5. What exists today (checked in the code)

- `cmdAuth`/`cmdHello` (`server/cmd_server.go`) accept only user `default`; `checkPassword` compares
  SHA-256 digests in constant time. `Client.authed`/`Client.user` are plain fields set at connect time from
  `cfg.RequirePassSet`. In-process sessions (`server/exec.go` `NewSession`) are always `default` and authed.
- `cmdACL` answers WHOAMI, USERS, LIST, CAT, LOG (always empty), GETUSER default, HELP; SETUSER and the rest
  reply with an error.
- Protected mode (`server/protected.go`) refuses non-loopback peers at accept time when no password is set.
- `config.Default()` binds `0.0.0.0` with protected mode on. `requirepass` and `masterauth` are plain
  strings; `client-output-buffer-limit` is stored as a string and never enforced; `tls-port` is in
  `ignoredParams`; `unixsocketperm` is ignored. `ParseArgs` loads the config file then applies arguments;
  nothing reads the environment. `Rewrite` writes 0644.
- Pub/sub, MONITOR and keyspace notifications go through `Client.push` into a channel capped by message
  count (`pubsub-max-queued-messages`, default 100,000). Replica output is capped at a constant 256 MiB
  (`replicaOutputLimit`). Normal replies are written synchronously.
- The replica (`server/replication.go`) parses `$<n>` and calls `resp.Reader.ReadRaw(n)`, which allocates
  `n` bytes without checks; `linkLoop` has no `recover`; the stream reader sets `MaxBulkLen` to `1<<62`.
- `storage/codec.go` `readValue` trusts zset scores, stream ID order and group uniqueness.
- `resp.Reader.ReadValue` recurses without a depth limit; distcache-cli sets unlimited lengths.
- Snapshot and AOF files are created 0666/0644 under the umask.
- The web console checks the password against `requirepass` and only for user `default`.
- CI has no `permissions:` block; actions and base images are pinned by tag; the release job holds write
  tokens while running the whole test suite.

## 6. Design

### 6.1 Credential sources

**Password for the default user** (part A; with part B the same sources feed the named user when
`DISTCACHE_USERNAME` is set):

| Source | Form | Rewritten by CONFIG REWRITE |
|---|---|---|
| Config file | `requirepass <pw>` | yes (as Redis) |
| Config file | `requirepass-file <path>` | the `requirepass-file` line only |
| Environment | `DISTCACHE_PASSWORD=<pw>` | no |
| Environment | `DISTCACHE_PASSWORD_FILE=<path>` | no |
| Implicit | `/run/secrets/distcache_password`, only if nothing above is set | no |
| Command line | `--requirepass <pw>` (warning logged) or `--requirepass-file <path>` | as the config file |
| Generated | section 6.2 | no |
| Runtime | `CONFIG SET requirepass <pw>` | yes (as Redis) |

**Master credentials**: `masterauth`, `masterauth-file`, `DISTCACHE_MASTERAUTH`, `DISTCACHE_MASTERAUTH_FILE`;
`masteruser` and `DISTCACHE_MASTERUSER` arrive in part B.

**Reading.** `config.Config.ParseArgsEnv(args, lookup)` applies the config file, then the environment, then
the arguments. `lookup` is `os.LookupEnv` in `main` and a map in tests. After reading a secret variable,
`main` calls `os.Unsetenv` on it. Both `X` and `X_FILE` set is an error naming both variables.

**Secret files** (`src/internal/secretfile`):
- `Read(path string) (string, error)`: resolve to an absolute path, resolve symlinks, stat, apply `Check`,
  read at most 4 KiB, strip one trailing `\n` or `\r\n`, reject empty contents, NUL, or any remaining `\r`
  or `\n`.
- `Check(resolved string, mode fs.FileMode, owner, euid int, secretsDir string) error`, pure: regular file;
  and either `mode&0o077 == 0` with `owner` equal to `euid` or 0, or `resolved` inside the resolved
  `secretsDir` (`/run/secrets`) with `mode&0o222 == 0`.
- The refusal names the path, the mode found and the fix (`chmod 600 <path>`, or a read-only mount under
  `/run/secrets`). On Windows only the regular-file and content checks run.
- This is the same rule as encryption-at-rest's key files (its spec section 7). Whichever branch merges
  second makes `atrest` call `secretfile.Check`, so there is one implementation.

**Source tracking.** `Config` records where the current `requirepass` and `masterauth` came from
(`SourceDefault`, `SourceConfigFile`, `SourceArgs`, `SourceEnv`, `SourceSecretFile`, `SourceGenerated`,
`SourceRuntime`). `Rewrite` skips the value when the source is env, secret file or generated, and writes
`requirepass-file`/`masterauth-file` lines as given. CONFIG SET switches the source to runtime.

**Startup log lines** (never the secret): "password for user default read from DISTCACHE_PASSWORD_FILE
(/run/secrets/x)", "DISTCACHE_PASSWORD ignored: --requirepass on the command line takes precedence",
"requirepass on the command line is visible in the process list; use requirepass-file or
DISTCACHE_PASSWORD_FILE".

### 6.2 Reachable without a password

Definitions at startup, after all sources are applied:
- *password-less*: the `default` user is enabled and has no password (part A: `requirepass` is empty).
- *exposed*: some `bind` address is not loopback. Loopback means an IP literal for which `IsLoopback()` is
  true, or `localhost`. `*`, `0.0.0.0`, `::`, hostnames and other IPs are exposed. Redis's leading `-`
  (optional address) is stripped first. The Unix socket is never exposed.

| password-less | exposed | protected-mode | allow-no-auth | Result |
|---|---|---|---|---|
| no | any | any | any | Normal start |
| yes | no | any | any | Today's behaviour: only local clients connect |
| yes | yes | yes | any | Today's behaviour: remote clients get `-DENIED`. Log (warning): "no password is set, so clients from other hosts are refused (protected mode). Set requirepass-file or DISTCACHE_PASSWORD_FILE to serve them." |
| yes | yes | no | yes | Start open. Warning at startup and every 10 minutes: "serving clients from other hosts without a password (allow-no-auth yes)" |
| yes | yes | no | no | Use the generated password (below) |

**Generated password.**
1. If `<dir>/distcache.password` exists, it is read with `secretfile.Read` (so a 0644 file is refused) and
   used. Log: "using the generated password in /data/distcache.password for user default".
2. Otherwise 32 bytes from `crypto/rand` become 64 hex characters, written with `O_CREATE|O_EXCL`, mode
   0600, then fsynced. The block below goes to standard error (not the log file), and the log gets
   "generated a password for user default and stored it in <path>; it was printed to standard error once".

```
------------------------------------------------------------------------
DistCache generated a password for the default user, because the
server is reachable from other hosts and no password was configured:

  <64 hex characters>

It is stored in /data/distcache.password (mode 0600) and is not shown
again. Clients: AUTH <password>, or redis-cli -a / REDISCLI_AUTH.
Set requirepass-file or DISTCACHE_PASSWORD_FILE to choose your own.
------------------------------------------------------------------------
```

3. When a password is configured and `<dir>/distcache.password` also exists, the file is ignored and the log
   says so, telling the operator it can be deleted.

**allow-no-auth.** `allow-no-auth yes|no` (immutable, default no), `--allow-no-auth yes`, and
`DISTCACHE_ALLOW_NO_AUTH=yes`. Any other value of the variable is a startup error.

**Runtime.** Call 12: a CONFIG SET or ACL SETUSER that would move the running server into the last row of
the table is refused with `ERR <param> would let clients from other hosts connect without a password; set
allow-no-auth yes at startup to allow it`. Before the change the reply is computed against the effective
state (bind, protected mode, users).

**Protected mode with users** (part B): protected mode refuses remote peers when the `default` user is
enabled with `nopass`, as in Redis 7+. With `DISTCACHE_USERNAME`, `default` is off, so protected mode does
not refuse anyone.

**Tests and helpers.** `testutil.StartServerOpts` binds 127.0.0.1, so it is never exposed. The e2e helpers
pass `--bind 127.0.0.1`. The benchmark scripts start servers without `--bind` but with protected mode on, so
they keep working for local clients. Tests of the generator bind `0.0.0.0` with protected mode off on
purpose.

### 6.3 Shipped deployment files

- **Dockerfile.** Usage line becomes `docker run --rm -p 127.0.0.1:6379:6379 -v distcache-data:/data image`
  followed by "the generated password is in `docker logs`", and a secret example. `CMD` stays
  `["--dir","/data","--protected-mode","no"]` (call 2) with a comment explaining why it is safe now. Base
  images pinned by digest (6.12).
- **Compose.** A file-backed `secrets:` entry `distcache_password` mounted at
  `/run/secrets/distcache_password` (implicit source, call 5); the replica also sets
  `DISTCACHE_MASTERAUTH_FILE=/run/secrets/distcache_password`. No secret in `command`. Keeps 127.0.0.1
  publishing, `read_only`, `cap_drop`, `no-new-privileges`; adds `ulimits: nofile`.
- **Kubernetes.** The `distcache-auth` Secret is mounted as a volume at `/run/secrets/distcache` with
  `defaultMode: 0440` and `fsGroup: 65532`; the ConfigMap sets `requirepass-file
  /run/secrets/distcache/password` (and `masterauth-file` for replicas). No `$(VAR)` in `args`.
  `automountServiceAccountToken: false`. A `NetworkPolicy` allows 6379 only from pods labelled
  `distcache-client: "true"` and from the replica pods (audit I6). Comments say traffic is cleartext until
  TLS is configured (part C adds a cert-manager example).
- **systemd.** The unit gains `LoadCredential=password:/etc/distcache/password` and the server accepts
  `DISTCACHE_PASSWORD_FILE=%d/password` via `Environment=` (systemd credentials are 0400 owned by the
  service user, which passes the rule). `UMask=0077`.
- **distcache.conf.** Commented `requirepass-file` and `allow-no-auth` lines;
  `client-output-buffer-limit` lines with the Redis defaults; a placeholder `maxmemory` comment; `timeout`
  advice for exposed deployments (audit I1).
- **CI smoke** runs the container twice: once with a 0444 secret file mounted at
  `/run/secrets/distcache_password`, once with no password, reading the generated password from
  `docker logs`.

### 6.4 Output buffer limits (H2)

**Config.** `client-output-buffer-limit` is parsed into three classes (`normal`, `replica` with alias
`slave`, `pubsub`), each `hard soft soft-seconds`, with memory units. Defaults are Redis's: `normal 0 0 0
slave 268435456 67108864 60 pubsub 33554432 8388608 60`. CONFIG SET accepts any number of `class hard soft
seconds` groups and changes only those classes; CONFIG GET returns all three in Redis's format. Errors match
Redis 8.4 (checked by a differential test). The parsed limits live behind an atomic pointer.

**Accounting.** Each `Client` gets `outBytes atomic.Int64` (bytes queued, not yet written) and
`outMsgs atomic.Int64`. `push` adds; the push writer goroutine subtracts after each write. A replica's
`replicaConn.buf` length is its output. A server-wide `clientOutput` tracker sums normal/pubsub and replica
bytes separately.

**Classes.** Replica connections use `replica`. Clients with subscriptions, and MONITOR clients (call 14),
use `pubsub`. Everyone else uses `normal`.

**Enforcement** (Redis's `checkClientOutputBufferLimits`):
- Hard: queued bytes above a non-zero hard limit closes the client.
- Soft: above a non-zero soft limit starts a timer; if still above after `soft-seconds`, the client is
  closed; dropping to or below the soft limit resets the timer.
- Checked whenever bytes are queued (push, replica enqueue) and, for normal clients, when a reply is
  flushed: a reply buffer above the normal hard limit closes the client instead of being written.
- Closing logs, at warning level, Redis's line: "Client <info> scheduled to be closed ASAP for overcoming of
  output buffer limits." and increments `client_output_buffer_limit_disconnections` (INFO stats, Redis 7.4+
  field) and `evicted_clients` stays as today.
- `replicaOutputLimit` is removed; replica limits come from the config.
- The message-count cap (`pubsub-max-queued-messages`) still applies.

**Visibility.** `used_memory` adds client output bytes; INFO memory gains `mem_clients_normal` and
`mem_clients_slaves`. Eviction subtracts replica output (call 16). `CLIENT LIST` and `CLIENT INFO` report
real `omem`, `oll` and `tot-mem`.

### 6.5 Replica link hardening (M1)

- The full-sync length must parse, be ≥ 0, and be ≤ 1 TiB; otherwise the sync fails with
  "bad full sync length".
- The payload is copied from the connection in 64 KiB chunks into `<dir>/temp-replsync-<pid>.dcs` (0600,
  removed afterwards), then loaded from the file with the validating decoder. Nothing allocates the declared
  length. `resp.Reader.ReadRaw` is removed (it has no other caller).
- The stream phase reader uses `proto-max-bulk-len` and the default multibulk limit instead of `1<<62`.
- `linkLoop` runs each `syncWithMaster` under a `recover` that logs the panic with a stack trace, closes the
  link, and retries after the usual delay. A loader error leaves the replica with an empty dataset (as
  Redis) and a log line, then it retries.
- `REPLICAOF` stays an admin command; part B lets operators keep it away from application users.

### 6.6 Value validation (M2)

`storage.readValue` rejects with `storage.ErrInvalidValue`, for RESTORE, snapshot load, AOF preamble and full
sync (RESTORE replies `ERR Bad data format`; `ErrBadSnapshot` stays for a bad length, version or checksum):
- zset: NaN score; duplicate member.
- set: duplicate member. hash: duplicate field; negative field expiry.
- stream: entry IDs not strictly increasing; `0-0` entry; odd or zero field count; `LastID` below the last
  entry; `MaxDeletedID` above `LastID`; `EntriesAdded` below the entry count; duplicate group; duplicate
  consumer in a group; PEL entry for an undeclared consumer, duplicate PEL ID, or PEL IDs not strictly
  ascending (call 18). A PEL ID above the group's last-delivered ID is valid.
- any unknown type code.

`readStream` stops calling `CreateGroup`/`Consumer` in ways that can return nil. Fuzz targets:
`storage.FuzzDecodeValue` (recomputes the CRC so the fuzzer reaches the decoder), `storage.FuzzDecode`
(snapshot stream with valid header and checksum), `server.FuzzLoadAOF` (bytes as an AOF file for an
in-process server that never listens), `server.FuzzReplicaSync` (a fake master over `net.Pipe` that sends
the handshake replies and then fuzz bytes), `resp.FuzzReadValue` (depth and lengths). Each target asserts
that the code returns an error or succeeds and never panics; allocation stays bounded by the input because
every length is checked against the remaining input. Seeds include the audit's reproductions. A CI job runs
each target for 30 s (`make fuzz`).

### 6.7 AUTH throttling and visibility (L3)

- `authThrottle` (server package) implements call 13. `processCommand` calls `wait(source)` before `call`
  for `AUTH` and for `HELLO` with an `AUTH` option, unless the client is the master link or the command is
  inside MULTI/EXEC or a script (where no wait happens, but failures still count). Waits honour client
  disconnects and server shutdown.
- Every failed AUTH/HELLO AUTH increments INFO stats `acl_access_denied_auth` (Redis field). Part B also
  adds an ACL LOG entry (`reason auth`, `context toplevel`, `object AUTH`), as Redis does.
- A sampled log line, at most one per 10 s: "N failed AUTH attempts from M sources in the last 10s; most
  recent from <addr> for user <name>".
- The web console lockout is unchanged; it keeps its own tracker.

### 6.8 File modes (L7) and small fixes

- Snapshot (`persistence.go`), AOF (`propagate.go` open, rewrite temp, swap), temp sync file, generated
  password and aclfile: created 0600.
- `Config.Rewrite` stats the existing file and gives the temp file the same mode (new file: 0600).
- On startup, an existing data file readable by group or others logs one warning per file with the
  `chmod` fix; nothing is changed automatically.
- `unixsocketperm` (audit I5) is implemented: parsed as octal, `os.Chmod` after `Listen`; removed from
  `ignoredParams`.
- `string.rep` overflow (audit I3): compare `n > limit/len(s)`.
- `tls-port` non-zero is a startup error in part A (call 20).

### 6.9 ACL users (part B)

**Package `src/internal/acl`** (no server dependency, unit-tested):
- `User`: name, enabled, `nopass`, password hashes (`[][32]byte`), compiled command permissions, key
  patterns split into read and write lists plus `allKeysRead`/`allKeysWrite`, channel patterns plus
  `allChannels`. Users are immutable values: SETUSER builds a new one and swaps it in.
- `ParseRules(base *User, rules []string, table CommandTable) (*User, error)`: the rules in decision 2, plus
  `resetkeys`, `resetchannels`, `nocommands`, `allkeys`, `+cmd|sub`, `-cmd|sub`, `!hash`, `sanitize-payload`
  and `skip-sanitize-payload` (accepted, stored, shown; DistCache always validates per 6.6). Unsupported:
  selectors `(...)` and `clearselectors` reply with Redis's syntax error. Errors use Redis 8.4's wording:
  `ERR Error in ACL SETUSER modifier '<rule>': <reason>`.
- `Describe(u)`: the `ACL LIST` line in Redis's order (`user <name> on|off [nopass] [sanitize-payload]
  #<hash>... ~pat %R~pat %W~pat resetchannels|&pat +@cat -cmd ...`).
- `Registry`: `map[string]*Handle` under a mutex for writes; each `Handle` has `atomic.Pointer[User]` and a
  deleted flag. Clients hold a `*Handle`, so SETUSER applies to connected clients at once and a check is one
  atomic load.
- Command permissions: every command and container subcommand (`config|get`, `client|kill`, ...) gets a
  dense index at registration; a user holds a bitset. Categories come from the generated table (call 22),
  stored per command as a bitmask.
- `CheckCommand(u, cmdIndex, subIndex)`, `CheckKey(u, key []byte, write bool)`, `CheckChannel(u, ch []byte,
  isPattern bool)`: pure functions. Fast path: a user with all commands, all keys and all channels returns
  after one flag test.

**Server integration** (`src/internal/server/acl.go`):
- `Client.user` becomes `*acl.Handle`; `Client.authed` stays.
- New connections: authenticated as `default` when it is on and `nopass`.
- `processCommand` checks after the NOAUTH check and before MULTI queueing: command bit, then keys from
  `keysOf(cmd, args)` plus `cmd.LockKeys` (the same positions that pick shard locks), then channels for
  pub/sub commands. A `KeysFunc` that returns `lockAll` (SORT with BY/GET) needs read access to all keys.
  `FlagGlobal` commands (KEYS, SCAN, RANDOMKEY) are not key-checked, as in Redis.
- MULTI: checked at queue time (a denial marks the transaction dirty, so EXEC replies EXECABORT) and again
  at EXEC for each command (a denial puts the NOPERM error in that slot), as Redis 7+.
- Scripts: `EVAL`'s declared keys at call time; each `redis.call`/`redis.pcall` checks the calling user;
  `redis.acl_check_cmd` (already registered) uses the same check.
- Errors (exact strings pinned by differential tests): `-NOPERM User <name> has no permissions to run the
  '<cmd>' command`, `-NOPERM No permissions to access a key`, `-NOPERM No permissions to access a channel`.
- `AUTH user pass` and `HELLO 3 AUTH user pass` look up the registry; disabled user or bad password →
  `WRONGPASS invalid username-password pair or user is disabled.`
- `ACL` subcommands implemented: SETUSER, DELUSER (the `default` user cannot be deleted; clients of deleted
  users are disconnected), GETUSER, LIST, USERS, WHOAMI, CAT, DRYRUN, GENPASS [bits], LOAD, SAVE, LOG [count
  | RESET], HELP.
- `ACL LOG`: ring buffer of `acllog-max-len` entries (default 128, Redis field names: `count`, `reason`,
  `context`, `object`, `username`, `age-seconds`, `client-info`, `entry-id`, `timestamp-created`,
  `timestamp-last-updated`); similar entries within 60 s are merged as Redis does.
- Pub/sub: when a user's channel permissions shrink, its clients subscribed to channels no longer allowed
  are disconnected, as Redis does.
- Config: `user <name> <rules...>` lines (repeatable), `aclfile <path>` (immutable; both set is Redis's
  startup error), `acl-pubsub-default resetchannels|allchannels` (default `resetchannels`), `acllog-max-len`
  (removed from `ignoredParams`), `masteruser`. CONFIG REWRITE writes `user` lines when there is no aclfile.
  `ACL SAVE` writes the aclfile atomically, mode 0600. `ACL LOAD` replaces all users only if every line is
  valid.
- `requirepass` keeps its Redis 6+ meaning: setting it resets the default user's passwords to that one.
- `DISTCACHE_USERNAME` (call 24); without a password it is a startup error.
- Redaction: the redaction helper from web-console-p3b (today `redactForMonitor` in `dispatch.go`) also
  covers `AUTH <user> <pass>`, `HELLO ... AUTH <user> <pass>`, `ACL SETUSER` rules starting with `>`, `<`,
  `#`, `!`, and `CONFIG SET masterauth`, for MONITOR and SLOWLOG.
- Replication: `masteruser` + `masterauth` → `AUTH <user> <pass>`. The docs show a minimal replication user
  (`+psync +replconf +ping`).
- Web console: the login form already has a username field; login calls a new `server.Authenticate(user,
  pass)` and opens the browser session with `server.NewSessionAs(user)`, so the console runs as that user
  and every page respects ACLs (a page the user cannot use shows the NOPERM error). The passwordless local
  console remains only when `default` is `on nopass`.
- distcache-sink (a later project) authenticates as its own ACL user; nothing in this project depends on it.

### 6.10 TLS (part C)

- Config (Redis 8.4 names): `tls-port`, `tls-cert-file`, `tls-key-file`, `tls-key-file-pass` (encrypted PEM
  keys: refused with a clear error, since Go's stdlib does not decrypt legacy PEM; documented),
  `tls-client-cert-file`, `tls-client-key-file`, `tls-ca-cert-file`, `tls-ca-cert-dir`, `tls-auth-clients
  yes|no|optional` (default `yes`, as Redis), `tls-replication no`, `tls-protocols` (default `"TLSv1.2
  TLSv1.3"`), `tls-ciphers` (TLS 1.2 OpenSSL names mapped to Go's suites; unknown names are an error),
  `tls-ciphersuites` (TLS 1.3; Go does not allow choosing them, so values must name Go's suites and are
  otherwise ignored with a log line), `tls-prefer-server-ciphers`, `tls-session-caching`,
  `tls-session-cache-size`, `tls-session-cache-timeout`. `tls-dh-params-file` and `tls-cluster` are accepted
  and ignored (Go has no finite-field DHE; no cluster).
- A second listener on `tls-port` for every `bind` address; `port 0` gives TLS only. Accept-time protected
  mode applies to both.
- Certificates load at startup and on CONFIG SET of any `tls-*` file setting; a bad file fails the SET and
  keeps the old config. `GetCertificate`/`GetConfigForClient` read the current config from an atomic
  pointer, so reloads need no restart.
- `tls-auth-clients yes` requires a client certificate signed by the CA; `optional` verifies one if sent.
- Replication: with `tls-replication yes`, the replica dials with TLS, verifies the master against the CA and
  host name, and presents `tls-client-cert-file` (or `tls-cert-file`). Masters accept replicas on the TLS
  port like any client.
- distcache-cli gains `--tls`, `--sni`, `--cacert`, `--cacertdir`, `--cert`, `--key`, `--insecure` (removed
  from the unsupported list). distcache-bench gains `--tls` and the same file options.
- The web console's certificate code (`web/tls.go`) is reused where it fits.

### 6.11 distcache-cli reply depth (L4)

`resp.Reader` gets `MaxDepth` (default 1000). `ReadValue` passes depth down and returns `ProtocolError
"too many nested levels"` above it. Server-side readers keep the default.

### 6.12 CI and release (L5)

- `ci.yml`: top-level `permissions: contents: read`; every action pinned by commit SHA with the tag in a
  comment; `persist-credentials: false` on checkout; `redis:8.4` service pinned by digest; a `fuzz` job.
- `release.yml`: three jobs. `test` (contents: read) runs the suites; `build` (contents: read) builds
  archives and uploads them as an artifact; `publish` (`needs: [test, build]`, contents: write, packages:
  write) downloads the artifact, creates the release and pushes the image. No job that runs tests holds a
  write token.
- Dockerfile base images pinned by digest with the tag in a comment.
- `.github/dependabot.yml` for `github-actions` and `docker`, so pins are updated by pull requests.
- Part D adds `id-token: write` to `publish` only, buildx `--provenance=mode=max --sbom=true`, and cosign
  keyless signatures (call 29).

### 6.13 `--init` and installers (part D)

**`distcache-server --init`** (new `src/internal/setup`):
- Flags: `--config <path>`, `--dir <path>`, `--owner <user>` (Unix; requires root unless it is the current
  user), `--bind <addrs>` (default `127.0.0.1 -::1`), `--port`, `--username <name>` (optional named admin
  user via an aclfile), `--force`.
- Per-OS defaults: Linux `/etc/distcache/distcache.conf`, `/var/lib/distcache`, owner `distcache`; macOS
  Homebrew `$(brew --prefix)/etc/distcache/...` and `$(brew --prefix)/var/lib/distcache`; Windows
  `%ProgramData%\DistCache\distcache.conf` and `%ProgramData%\DistCache\data`.
- Writes: the password file next to the config (`password`, 0600, owned by `--owner`), a short config
  (bind, port, dir, protected mode on, `requirepass-file`, `appendonly yes`, a pointer to the full sample),
  0640 `root:<owner>`; creates `dir` 0750 owned by `--owner`.
- Prints the password once with the same framed block as 6.2. With an existing config it changes nothing,
  prints "already initialized", and exits 0 (safe for package upgrades), unless `--force`.

**Linux.** `deploy/install/install.sh` (in the tarball; verifies it runs as root, creates the `distcache`
system user, installs binaries to `/usr/local/bin`, the unit, runs `--init`, enables the unit). Packages via
nfpm (`deploy/packaging/nfpm.yaml`, call 26) with `postinstall`/`preremove`/`postremove` scripts doing the
same; purge removes `/etc/distcache` but keeps `/var/lib/distcache`, with a message. The unit runs as
`distcache` with the existing sandboxing plus `UMask=0077` and the credential from 6.3.

**macOS.** Homebrew formula (call 27) installing the release binaries for the right arch, `post_install`
running `--init` with Homebrew paths, and a `service do` block (launchd via `brew services`). For tarball
users, `deploy/launchd/io.github.rabbicse.distcache.plist` as a per-user LaunchAgent with data under
`~/Library/Application Support/DistCache`.

**Windows (preview).** The zip gains `install.ps1`: copies binaries to `%ProgramFiles%\DistCache`, runs
`--init`, restricts `%ProgramData%\DistCache` with `icacls` to SYSTEM, Administrators and the service's
virtual account `NT SERVICE\DistCache`, and registers the service with `sc.exe` (`start= auto`). The server
gains `--service` handling through `src/internal/winsvc` (call 28): it reports SERVICE_RUNNING after
`Ready()`, and maps stop and shutdown to the same path as SIGTERM.

## 7. Migration and compatibility

### 7.1 Who is affected on upgrade

| Deployment today | After upgrade | What they see |
|---|---|---|
| Password set (any bind) | Unchanged | Nothing new, except a warning if the password is on the command line |
| No password, loopback bind | Unchanged | Nothing |
| No password, `0.0.0.0`, protected mode on (the default) | Unchanged for local clients | One warning line at startup |
| No password, exposed, protected mode off (the old image, `--protected-mode no` users) | Clients get `NOAUTH Authentication required.` | The framed password on stderr, a log line naming the file, and how to keep the old behaviour (`allow-no-auth yes`) |
| Replica of such a master | Replica logs "master requires authentication (set masterauth)" | Set `masterauth-file` or `DISTCACHE_MASTERAUTH_FILE` with the master's generated password |
| Scripts reading `ACL LIST` for `#<redacted>` | Now shows the real hash (part B) | Redis-compatible output |
| Anyone setting `tls-port` (was silently ignored) | Startup error in part A; works in part C | A clear error naming the setting |
| Backup tools reading data files as another user | Newly written files are 0600 | Startup warning about modes; release note |

The row with protected mode off is a deliberate break. The release that ships part A carries a release-notes
section "Action needed" with the exact commands, and the version number reflects it (see section 11).

### 7.2 Redis compatibility

- AUTH, HELLO, ACL replies and error strings follow Redis 8.4 and are checked by differential tests.
- `client-output-buffer-limit` CONFIG GET/SET replies match Redis 8.4.
- New directives are DistCache extensions and named so they cannot collide with Redis's:
  `requirepass-file`, `masterauth-file`, `allow-no-auth`, `auth-throttle`. A redis.conf without them loads
  unchanged.
- The generated password and environment variables have no Redis counterpart and are documented as
  extensions.

### 7.3 Deliberate divergences

1. Call 12: CONFIG SET / ACL SETUSER that would make a reachable server password-less is refused unless
   `allow-no-auth yes`.
2. Call 14: MONITOR output is limited by the pubsub class.
3. Call 21: `%R~`/`%W~` are checked per command, stricter than Redis for some multi-key commands.
4. AUTH may reply more slowly after repeated failures (call 13). The reply bytes are the same.

Each goes into `docs/redis-compatibility.md`.

## 8. Interactions with parallel work

- **web-console-p3b** adds redaction of AUTH/HELLO AUTH and CONFIG SET of sensitive params in SLOWLOG and
  MONITOR (audit L1/L2). This project treats it as merged and extends the same helper in part B. Its Config
  page should mask `requirepass` and `masterauth` values (audit I4); if it does not, part B adds that.
- **encryption-at-rest** defines the key-file permission rule and the `/run/secrets` exception. This project
  uses the same rule through `secretfile` (call 7), and the same "read once, unset the variable" handling.
- **distcache-sink** will authenticate as its own ACL user (part B provides it).

## 9. Deferred

| Item | Reason |
|---|---|
| ACL selectors `(...)` | Rarely used; large parser and check changes; Redis syntax error reply until then |
| Per-key-spec `%R`/`%W` flags | Needs Redis's key specs per command; the per-command check is safe (stricter) |
| Lua memory budget and killing write scripts (I2) | Same as Redis; a separate VM project |
| MSI installer | Zip plus `install.ps1` covers the preview |
| `requirepass-file` hot reload | Restart or CONFIG SET covers rotation; a watcher adds failure modes |
| Encrypted PEM private keys (`tls-key-file-pass`) | Go's stdlib has no supported legacy PEM decryption |
| TLS session tickets across restarts | In-memory cache only, as Redis |
| OCSP stapling, CRLs | Not in Redis either; use short-lived certificates |
| Client certificate to ACL user mapping | Redis does not have it |
| Write deadlines on push writes | The byte limits bound memory; a deadline can come later if needed |

## 10. Testing

Every part is covered by all six suites. Tests that use `REDIS_SERVER_ADDR` or `t.Setenv` do not call
`t.Parallel`.

**Unit**
- `secretfile.Check`: 0600 and 0400 owned by euid or root pass; 0640, 0644, 0604 and another owner fail;
  under a stand-in secrets directory 0444 and 0440 pass with any owner and 0644 fails; a symlink into the
  secrets directory is judged by its target; a directory fails. `Read`: trailing `\n` and `\r\n`, two
  newlines, empty, NUL, 4 KiB + 1.
- Config: `ParseArgsEnv` precedence, `X` with `X_FILE` error, source tracking and REWRITE omission, mode
  preservation, `client-output-buffer-limit` parsing and formatting, `allow-no-auth` values,
  `unixsocketperm`.
- Exposure classification of bind lists.
- Output limit state machine (hard, soft with timer, reset).
- AUTH throttle (fake clock): free failures, pacing, window expiry, table cap.
- `storage.readValue` rejection table; fuzz seeds; `resp` depth limit.
- Part B: `acl.ParseRules` for every rule and error; `Describe` round-trips; `CheckKey`/`CheckChannel`
  tables; registry swap semantics.
- Part C: cipher and protocol name mapping; cert reload keeps old config on error.

**Integration** (`src/internal/server` via `testutil`)
- Generated password: bind `0.0.0.0`, protected mode off → file exists 0600, NOAUTH without it, AUTH works,
  restart reuses it and prints nothing; `allow-no-auth` keeps it open; protected mode on → DENIED for a
  remote-looking client.
- Runtime refusal of call 12.
- Output limits: a subscriber that never reads is closed at the hard limit, RSS-independent check on
  `client_output_buffer_limit_disconnections` and `used_memory`; soft limit after the configured seconds;
  replica limits; MONITOR limits.
- Replica: a fake master sending negative, huge and truncated lengths, garbage snapshot bytes and a panicking
  payload; the server stays up and retries.
- RESTORE of each invalid value from 6.6 returns `ERR Bad data format`.
- **Differential vs Redis 8.4** (`testutil.StartRedis`, `Render`/`DoS`): AUTH (one and two arguments, wrong
  password, no password configured), HELLO AUTH, `CONFIG GET/SET client-output-buffer-limit`, and in part B
  every ACL subcommand, NOPERM for commands, keys and channels, MULTI/EXEC with denials, scripts, ACL LOG
  shape (values exempt), `ACL CAT` (module categories filtered), the category table; in part C `CONFIG GET
  tls-*` defaults.
- Web console: login with username and password (part B), pages honour ACLs.

**Functional** (`src/test/functional`): an application user limited to `app:*` keys and read-only
commands; a replica that authenticates with its own user; a slow subscriber does not take the server down
while other clients keep working; a TLS client and replica (part C).

**E2E** (process level, go-redis): `DISTCACHE_PASSWORD_FILE` with 0644 exits non-zero naming the fix;
`DISTCACHE_PASSWORD` works; both `X` and `X_FILE` → exit non-zero; generated password flow across a restart;
`allow-no-auth`; `--init` in a temp root (part D); go-redis with an ACL user (part B); go-redis over TLS and
mutual TLS, replication over TLS (part C).

**Load** (`//go:build load`): a publisher flood with one stalled subscriber (invariants: the stalled client
is closed, others receive every message, the server stays below a memory bound); an AUTH-failure flood from
one source while authenticated clients run normally (invariants: their error count is zero, failed attempts
are paced); a restricted ACL user under load (zero errors, NOPERM only where expected); TLS clients (zero
errors, exact counts).

**Smoke** (`//go:build smoke`): CI runs the image with a 0444 secret at `/run/secrets/distcache_password`
and once with no password, taking the generated one from `docker logs`; `SMOKE_USERNAME` (part B);
`SMOKE_TLS=1` with `SMOKE_CACERT` (part C).

**Fuzz**: the five targets of 6.6, run for 30 s each in CI and longer on demand (`make fuzz FUZZTIME=10m`).

**Benchmarks**, reported exactly as measured on the remote test server by the controller: AUTH-free
command path before and after part A (output accounting overhead); ACL check overhead for a full-access user
and a user with 10 key patterns (part B, `BenchmarkACLCheck` and `bench-compare.sh` with `--user`); TLS
versus plain throughput at P1 and P16 (part C).

## 11. Docs

- `SECURITY.md` (root): how to report (GitHub private vulnerability reporting only; no email address), what to
  include, response targets, supported versions (latest minor release line), what counts as a
  vulnerability, coordinated disclosure.
- `docs/threat-model.md`: section 2 of this spec expanded, plus the trust boundaries diagram.
- `docs/guides/05-security.md`: authentication sources, generated password, ACL users (part B), TLS (part
  C), output limits, a hardening checklist (`timeout`, `maxclients`, `rename-command`, NetworkPolicy).
- `docs/guides/03-deployment.md`: secrets for Docker, Compose, Kubernetes and systemd; cleartext warning
  until TLS; installers (part D).
- `docs/redis-compatibility.md`: rows for ACL users, TLS, output limits; section 7.3 divergences; remove ACL
  subcommands from "reply with an error" as they arrive.
- `README.md`: quick start shows the generated password step and the secret example.
- Release notes for the part A release: "Action needed" for the protected-mode-off case. That release is
  2.0.0 (user decision, see "Review decisions" in section 4).
