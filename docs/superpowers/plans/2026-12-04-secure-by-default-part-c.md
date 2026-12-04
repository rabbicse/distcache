# Secure by Default, Part C: TLS

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** TLS on a `tls-port` and for replication, with optional mutual TLS, using Redis 8.4 config names,
plus TLS options in distcache-cli and distcache-bench.

**Architecture:** A new stdlib-only package `src/internal/tlsconf` turns `tls-*` settings into a
`*tls.Config` held in an atomic pointer, so CONFIG SET reloads certificates without a restart. The server
opens a TLS listener per `bind` address next to (or instead of) the plain one; the replica dials with TLS
when `tls-replication yes`. Test certificates are generated in-process with `crypto/x509`.

**Tech Stack:** Go 1.27 standard library only (`crypto/tls`, `crypto/x509`, `crypto/ecdsa`, `encoding/pem`).

**Spec:** `docs/superpowers/specs/2026-12-04-secure-by-default-design.md`, sections 4 (call 20), 6.10, 9, 10.
Parts A and B must be merged first.

## Global Constraints

- Everything in part A's Global Constraints applies.
- Config names and defaults (Redis 8.4): `tls-port 0`, `tls-cert-file ""`, `tls-key-file ""`,
  `tls-key-file-pass ""`, `tls-client-cert-file ""`, `tls-client-key-file ""`, `tls-client-key-file-pass
  ""`, `tls-ca-cert-file ""`, `tls-ca-cert-dir ""`, `tls-auth-clients yes` (`yes|no|optional`),
  `tls-replication no`, `tls-protocols ""` (meaning TLSv1.2 and TLSv1.3), `tls-ciphers ""`,
  `tls-ciphersuites ""`, `tls-prefer-server-ciphers no`, `tls-session-caching yes`,
  `tls-session-cache-size 20480`, `tls-session-cache-timeout 300`, `tls-dh-params-file ""` and `tls-cluster
  no` accepted and ignored. CONFIG GET replies for all of them match Redis 8.4 (differential test in Task 1;
  the `redis:8.4` image is built with TLS).
- A non-empty `tls-key-file-pass` is an error: "encrypted private keys are not supported; decrypt the key
  file and protect it with file permissions".
- Minimum protocol TLS 1.2. `TLSv1` and `TLSv1.1` in `tls-protocols` are an error.
- Part A's `tls-port` refusal is removed in Task 1.

## Review Focus

1. A client that opens a TCP connection to the TLS port and never sends a ClientHello: it must not hold a
   goroutine or slot forever. The handshake has a deadline (10 s) and counts toward `maxclients`. Pinned in
   Task 3 (`TestTLSHandshakeTimeout`).
2. A plain-text RESP client connecting to the TLS port: the connection closes after the failed handshake and
   the server logs at debug level only (no log flood). Pinned in Task 3 (`TestPlainClientOnTLSPort`).
3. CONFIG SET of `tls-cert-file` to a certificate that does not match `tls-key-file`: the SET fails, the old
   certificate stays in use for new connections. Pinned in Task 2 (`TestReloadKeepsOldOnMismatch`).
4. A certificate that expires while the server runs: new handshakes fail cleanly with a log line naming the
   expiry; existing connections continue. Pinned in Task 3 (`TestExpiredCertLogged`).
5. Protected mode on a TLS-only server (`port 0`) without a password: remote TLS clients get `-DENIED` after
   the handshake, like plain ones. Pinned in Task 3 (`TestProtectedModeOnTLSPort`).

---

### Task 1: TLS settings

**Files:**
- Create: `src/internal/config/tls.go`, `src/internal/config/tls_test.go`,
  `src/internal/server/tls_config_differential_test.go`
- Modify: `src/internal/config/config.go` (remove part A's `tls-port` refusal; register params)

**Interfaces:**
- Produces: `type TLSSettings struct{ Port int; CertFile, KeyFile, KeyFilePass, ClientCertFile, ClientKeyFile, ClientKeyFilePass, CAFile, CADir string; AuthClients string; Replication bool; Protocols, Ciphers, Ciphersuites string; PreferServer, SessionCaching bool; SessionCacheSize, SessionCacheTimeout int }`,
  `func (c *Config) TLS() TLSSettings` (copy under the read lock), and a change hook
  `func (c *Config) OnTLSChange(fn func(TLSSettings) error)` called by CONFIG SET before it commits; an error
  from the hook fails the SET and keeps the old values.
- [ ] **Step 1: Failing tests**: defaults; `tls-auth-clients maybe` fails; `tls-protocols "TLSv1.1"` fails;
  `tls-key-file-pass x` fails with the text above; a hook error keeps the old value. Differential test:
  `CONFIG GET tls-*` on both servers (sorted), and `CONFIG SET tls-auth-clients optional` then GET.
- [ ] **Step 2:** Run — `go test ./src/internal/config/ -run TLS && go test ./src/internal/server/ -run TLSConfigDifferential` — Expected: FAIL; implement; run — Expected: PASS.
- [ ] **Step 3: Commit** — `git commit -m "feat(config): Redis tls-* settings"`

---

### Task 2: `tlsconf` package

**Files:**
- Create: `src/internal/tlsconf/doc.go`, `tlsconf.go`, `ciphers.go`, `tlsconf_test.go`,
  `src/internal/testutil/certs.go` (test CA, server and client certificates)

**Interfaces:**
- Consumes: `config.TLSSettings`.
- Produces:
  - `type Holder struct`; `func NewHolder(s config.TLSSettings) (*Holder, error)`; `func (h *Holder) Reload(s config.TLSSettings) error`
    (builds everything first, swaps only on success)
  - `func (h *Holder) ServerConfig() *tls.Config` (stable value whose `GetConfigForClient` returns the
    current config)
  - `func (h *Holder) ClientConfig(serverName string) *tls.Config` (replication: CA, client certificate
    from `tls-client-cert-file` or else `tls-cert-file`)
  - `func ParseProtocols(s string) (min, max uint16, err error)`, `func ParseCiphers(s string) ([]uint16, error)`
    (OpenSSL names for TLS 1.2 suites Go supports, e.g. `ECDHE-RSA-AES128-GCM-SHA256`), `func CheckCiphersuites(s string) (note string, err error)`
    (TLS 1.3 names; Go's set only; returns a log note that order is not configurable)
  - `testutil.Certs(t) (dir string, ca, serverCert, serverKey, clientCert, clientKey string)`: files with
    mode 0600, ECDSA P-256, server SAN `127.0.0.1` and `localhost`
- [ ] **Step 1: Failing tests**: protocol and cipher name tables; `tls-auth-clients yes|optional|no` map to
  `RequireAndVerifyClientCert|VerifyClientCertIfGiven|NoClientCert`; `TestReloadKeepsOldOnMismatch` (Review
  Focus 3); CA dir with two PEM files loads both.
- [ ] **Step 2:** Run — `go test ./src/internal/tlsconf/` — Expected: FAIL; implement; run — Expected: PASS.
- [ ] **Step 3: Commit** — `git commit -m "feat(tlsconf): reloadable TLS configuration from Redis settings"`

---

### Task 3: TLS listener

**Files:**
- Modify: `src/internal/server/server.go` (listeners), `src/internal/server/protected.go` (works on the TLS
  conn), `src/internal/server/client.go` (`addr`/`laddr` from the TLS conn)
- Create: `src/internal/server/tls_test.go`

**Interfaces:**
- Consumes: `tlsconf.Holder`, `config.OnTLSChange`.
- Produces: `const tlsHandshakeTimeout = 10 * time.Second`; `func (s *Server) TLSAddr() string` (first TLS
  listener, for tests); the handshake runs in the per-connection goroutine before `serveClient`.
- [ ] **Step 1: Failing tests**: `TestTLSPing` (crypto/tls client with the test CA and client certificate:
  `PING` → `+PONG`); `TestTLSAuthClientsYesNeedsCert` (no client cert → handshake error);
  `TestTLSAuthClientsOptional`; `TestTLSOnlyPortZero` (`port 0`, `tls-port` set: only the TLS listener
  exists); `TestTLSHandshakeTimeout` (Review Focus 1, with the timeout shortened through an unexported
  test hook); `TestPlainClientOnTLSPort` (Review Focus 2); `TestExpiredCertLogged` (Review Focus 4: a
  certificate valid for 2 s); `TestProtectedModeOnTLSPort` (Review Focus 5, through the part B
  `protectedModeDenies` unit seam with a remote address); `TestTLSCertReload` (CONFIG SET `tls-cert-file`
  to a new certificate: new connections see the new serial, old connection keeps working).
- [ ] **Step 2:** Run — `go test ./src/internal/server/ -run 'TLS|PlainClientOnTLSPort|ExpiredCertLogged|ProtectedModeOnTLSPort'` — Expected: FAIL; implement; run — Expected: PASS.
- [ ] **Step 3: Commit** — `git commit -m "feat(server): TLS listener on tls-port with optional client certificates"`

---

### Task 4: Replication over TLS

**Files:**
- Modify: `src/internal/server/replication.go` (`syncWithMaster` dials through a `dialMaster` func)
- Create: `src/internal/server/replication_tls_test.go`

**Interfaces:**
- Produces: `func (r *replication) dialMaster(host, port string) (net.Conn, error)` (plain, or `tls.Dialer`
  with `Holder.ClientConfig(host)` when `tls-replication yes`; the handshake deadline is the existing 5 s
  dial timeout plus the 60 s handshake deadline already set).
- [ ] **Step 1: Failing tests**: `TestReplicationOverTLS` (master with `tls-port` and `port 0`; replica with
  `tls-replication yes`, the CA and a client cert: data written on the master appears on the replica);
  `TestReplicationTLSWrongCA` (replica with another CA: `master_link_status:down`, log names the
  certificate error); `TestReplicationTLSWithMasterUser` (part B user plus TLS).
- [ ] **Step 2:** Run, implement, run (`-run ReplicationOverTLS|ReplicationTLS`). Expected: FAIL then PASS.
- [ ] **Step 3: Commit** — `git commit -m "feat(replication): tls-replication"`

---

### Task 5: distcache-cli and distcache-bench TLS options

**Files:**
- Modify: `src/internal/cli/options.go` (remove TLS entries from `unsupported`; parse `--tls`, `--sni`,
  `--cacert`, `--cacertdir`, `--cert`, `--key`, `--insecure`, `--tls-ciphers`, `--tls-ciphersuites`),
  `src/internal/cli/conn.go` (dial with TLS), `src/cmd/distcache-bench/main.go` (`--tls` and the same file
  flags)
- Test: `src/internal/cli/tls_test.go`, `src/internal/cli/options_test.go`

**Interfaces:**
- Produces: `cli.Options.TLS *TLSOptions` with `SNI, CACert, CACertDir, Cert, Key string; Insecure bool;
  Ciphers, Ciphersuites string`; `func (o *TLSOptions) Config(host string) (*tls.Config, error)`.
  Errors and help text match redis-cli 8.4 (copy from `redis-cli --help`).
- [ ] **Step 1: Failing tests**: option parsing table (including `--cert` without `--key` → redis-cli's
  error); `TestCLIOverTLS` against an in-process TLS server; `--insecure` against a self-signed cert;
  `TestBenchTLS` runs `-t ping -n 1000` over TLS with zero errors.
- [ ] **Step 2:** Run, implement, run (`go test ./src/internal/cli/ ./src/cmd/... -run TLS`). Expected: FAIL then PASS.
- [ ] **Step 3: Commit** — `git commit -m "feat(cli,bench): TLS connection options"`

---

### Task 6: Suites, deployment examples and docs

**Files:**
- Create: `src/test/e2e/tls_test.go`, `src/test/functional/tls_test.go`, `src/test/load/tls_test.go`
  (`//go:build load`), `deploy/kubernetes/overlays/tls/` (cert-manager `Certificate` + `Issuer` example,
  a patch mounting the secret at `/run/secrets/distcache-tls` and setting `tls-*`), `deploy/docker/docker-compose.tls.yml`
  (override file mounting certs)
- Modify: `src/test/smoke/smoke_test.go` (`SMOKE_TLS=1`, `SMOKE_CACERT`, `SMOKE_CERT`, `SMOKE_KEY`),
  `.github/workflows/ci.yml` (one smoke run with TLS; the job makes a CA, server and client certificate with
  `openssl req`/`openssl x509` and mounts them read-only), `scripts/bench-compare.sh` (`--tls`),
  `docs/guides/05-security.md` (TLS section), `docs/guides/03-deployment.md`, `docs/redis-compatibility.md`
  (TLS row: yes), `deploy/distcache.conf` (commented `tls-*` block), `CLAUDE.md`
- [ ] **Step 1: Tests**: e2e go-redis with `TLSConfig` (server cert only, then mutual TLS) and a TLS replica
  pair as processes; functional `TestCacheOverTLS`; load `TestLoadTLS` (zero errors, exact counts); smoke over
  TLS.
- [ ] **Step 2:** Run — `make test`, `make test-e2e`, `make test-load LOAD_DURATION=5s`, and
  `kubectl kustomize deploy/kubernetes/overlays/tls` — Expected: PASS.
- [ ] **Step 3: Commit** — `git commit -m "test,docs,deploy: TLS across suites, cert-manager and Compose examples"`

### Benchmarks (controller, after Task 6)

On the remote test server, report as measured: plain versus TLS throughput for `set,get` at P1 c50 and P16
c50 with `scripts/bench-compare.sh --tls`, and handshake rate (new connection per request, `-c 50 -n 20000
--tls` with keepalive off).
