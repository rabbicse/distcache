# Secure by Default, Part D: Installers and Signed Releases

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** One `distcache-server --init` step that writes a secure config and prints the password once, used
by a Linux install script, .deb/.rpm packages, a Homebrew formula, a launchd plist and a Windows service
installer; release artifacts with provenance, SBOM and signatures.

**Architecture:** A new package `src/internal/setup` implements `--init` per OS. Packaging files live under
`deploy/` and are built by `scripts/release.sh` (nfpm via `go run ...@<pinned version>`, never in `go.mod`).
Windows service support talks to the Service Control Manager through `syscall` in `src/internal/winsvc`.
The release workflow's `publish` job alone gets `id-token: write` for keyless signing.

**Tech Stack:** Go 1.27 standard library only in the root module (`os/user`, `syscall`, `embed`); CI tools:
nfpm (pinned), cosign (pinned action by SHA), docker buildx.

**Spec:** `docs/superpowers/specs/2026-12-04-secure-by-default-design.md`, sections 4 (calls 25-29), 6.3,
6.12, 6.13, 10, 11. Parts A-C must be merged first (part A at minimum: `requirepass-file`, `secretfile`).

## Global Constraints

- Everything in part A's Global Constraints applies.
- Paths (exact): Linux config `/etc/distcache/distcache.conf`, password `/etc/distcache/password`, data
  `/var/lib/distcache`, user and group `distcache`, binaries `/usr/bin` for packages and `/usr/local/bin` for
  `install.sh`, unit `/lib/systemd/system/distcache.service` (packages) or `/etc/systemd/system/` (script).
  Windows `%ProgramFiles%\DistCache`, `%ProgramData%\DistCache\distcache.conf`, `%ProgramData%\DistCache\password`,
  `%ProgramData%\DistCache\data`, service name `DistCache`, account `NT SERVICE\DistCache`. Homebrew:
  `#{etc}/distcache/distcache.conf`, `#{etc}/distcache/password`, `#{var}/lib/distcache`.
- Modes: password file 0600 owned by the service user; config 0640 `root:distcache` (Unix); data dir 0750
  owned by the service user.
- `--init` binds `127.0.0.1 -::1` unless `--bind` is given (call 25), and never prints the password twice.
- Windows stays a preview: its CI steps are informational (`continue-on-error: true`).
- nfpm version pinned in `scripts/release.sh` (`NFPM_VERSION`), run as
  `go run github.com/goreleaser/nfpm/v2/cmd/nfpm@$NFPM_VERSION`; `go.mod` must not change
  (`git diff --exit-code go.mod go.sum` in CI).

## Review Focus

1. Upgrading a package over an existing install: `--init` sees the config, prints "already initialized",
   changes nothing, and never prints or rotates the password. Pinned in Task 1 (`TestInitIsIdempotent`) and
   Task 3 (the package test installs twice).
2. `--init --owner distcache` run as a non-root user: fails before writing anything, with a message saying
   it needs root, and leaves no partial files. Pinned in Task 1 (`TestInitOwnerNeedsRoot`).
3. A config directory that already exists with loose permissions (0777): `--init` tightens only what it
   creates and warns about the directory. Pinned in Task 1 (`TestInitWarnsLooseConfigDir`).
4. The Windows service stops while a BGSAVE runs: SERVICE_STOP_PENDING is reported with a wait hint and the
   save completes before SERVICE_STOPPED. Pinned in Task 5 (`TestServiceStopWaitsForShutdown`, using the
   handler with a fake status reporter on every OS).
5. `brew reinstall distcache` keeps the data directory and the password. Pinned in Task 4 (formula
   `post_install` calls `--init` without `--force`; `brew test` block checks it).

---

### Task 1: `distcache-server --init`

**Files:**
- Create: `src/internal/setup/doc.go`, `init.go`, `paths_linux.go`, `paths_darwin.go`, `paths_windows.go`,
  `paths_other.go`, `owner_unix.go`, `owner_windows.go`, `init_test.go`
- Modify: `src/cmd/distcache-server/main.go` (`--init` as the first argument dispatches to `setup.Run`)
- Modify: `src/internal/server/startup_auth.go` (export the banner as `server.PasswordBanner(pw, path string) string`
  so `--init` prints the same block, with "Clients:" lines unchanged)

**Interfaces:**
- Produces:
  - `type Options struct{ Config, Dir, Owner string; Bind []string; Port int; Username string; Force bool }`
  - `func DefaultOptions() Options` (per-OS paths above)
  - `func ParseFlags(args []string) (Options, error)`
  - `func Run(o Options, out io.Writer) error`
  - `func render(o Options, passwordFile string) []byte` (the config text: bind, port, dir, `protected-mode
    yes`, `requirepass-file`, `appendonly yes`, `aclfile` when `Username` is set, a comment pointing at the
    full sample)
  - test seam: `var chown = os.Chown`, `var lookupUser = user.Lookup`, `var euid = os.Geteuid`
- [ ] **Step 1: Failing tests** (temp root; `chown` and `lookupUser` replaced): writes config 0640,
  password 0600, data dir 0750 with the owner passed to `chown`; the output contains the 64-hex password
  once and the paths; the server parses the written config (`config.Default().ParseArgsEnv([]string{path},
  nil)`) and ends with the password from the file; `TestInitIsIdempotent` (Review Focus 1);
  `--force` rewrites and prints a new password; `TestInitOwnerNeedsRoot` (Review Focus 2);
  `TestInitWarnsLooseConfigDir` (Review Focus 3); `--username admin` writes an aclfile 0600 with
  `user admin on #<hash> ~* &* +@all` and `user default off`, and prints the admin password.
- [ ] **Step 2:** Run — `go test ./src/internal/setup/` — Expected: FAIL; implement (files created with
  `O_EXCL`; on any error remove what this run created); run — Expected: PASS.
- [ ] **Step 3: Commit** — `git commit -m "feat(setup): distcache-server --init writes a secure config and password"`

---

### Task 2: Linux install script and unit

**Files:**
- Create: `deploy/install/install.sh`, `deploy/install/uninstall.sh`, `deploy/install/test-install.sh`
  (run as root inside a throwaway container by CI)
- Modify: `deploy/systemd/distcache.service` (`ExecStart=/usr/local/bin/distcache-server /etc/distcache/distcache.conf`,
  `LoadCredential=` line from part A stays, `ReadWritePaths=/var/lib/distcache`, `UMask=0077`), `scripts/release.sh`
  (Linux archives include `install.sh`, `uninstall.sh`)
- [ ] **Step 1:** `install.sh` (POSIX sh, `set -eu`): refuse unless root; create the system user with
  `useradd --system --home /var/lib/distcache --shell /usr/sbin/nologin distcache` if missing (`adduser
  --system` fallback); `install -m 0755` the three binaries; install the unit 0644; run
  `distcache-server --init --owner distcache`; `systemctl daemon-reload && systemctl enable --now distcache`
  unless `--no-start`. `uninstall.sh` stops and removes binaries and the unit, keeps `/etc/distcache` and
  `/var/lib/distcache` unless `--purge`.
- [ ] **Step 2: Test** with `test-install.sh`, run in a throwaway `debian:12` container from CI (Task 6),
  never on the developer host: run `install.sh --no-start`, check user, modes, owners, and that
  `distcache-server /etc/distcache/distcache.conf --daemonize no` starts as `distcache` (via `runuser`) and
  answers `AUTH <password>` / `PING`.
- [ ] **Step 3: Commit** — `git commit -m "feat(deploy): Linux install script"`

---

### Task 3: .deb and .rpm packages

**Files:**
- Create: `deploy/packaging/nfpm.yaml`, `deploy/packaging/postinstall.sh`, `deploy/packaging/preremove.sh`,
  `deploy/packaging/postremove.sh`
- Modify: `scripts/release.sh` (`PACKAGES=1` builds `distcache_<ver>_<arch>.deb` and
  `distcache-<ver>.<arch>.rpm` for linux/amd64 and linux/arm64 into `dist/`, and adds them to `SHA256SUMS`),
  `Makefile` (`packages` target)
- [ ] **Step 1:** nfpm config: binaries to `/usr/bin`, unit to `/lib/systemd/system`, sample conf to
  `/usr/share/doc/distcache/distcache.conf.example`, `deb` and `rpm` overrides for scripts.
  `postinstall.sh`: create user (as Task 2), `distcache-server --init --owner distcache` (idempotent),
  `systemctl daemon-reload`; on deb `systemctl enable --now distcache`, on rpm `systemctl enable distcache`
  and print how to start (call 26). `preremove.sh`: stop on removal, not on upgrade. `postremove.sh`: on
  deb `purge` remove `/etc/distcache` and the user, keep `/var/lib/distcache`, print where the data is.
- [ ] **Step 2: Test** in CI (Task 6): `debian:12` installs the .deb twice (second time an upgrade: no new
  password printed, Review Focus 1), `rockylinux:9` installs the .rpm; both check files, modes and a
  `PING` with the password. Locally: `PACKAGES=1 TARGETS=linux/amd64 scripts/release.sh` produces both files.
- [ ] **Step 3: Commit** — `git commit -m "feat(release): .deb and .rpm packages built with nfpm"`

---

### Task 4: Homebrew formula and launchd

**Files:**
- Create: `deploy/homebrew/distcache.rb.tmpl`, `deploy/launchd/io.github.rabbicse.distcache.plist`,
  `deploy/launchd/README.md`
- Modify: `scripts/release.sh` (render `dist/distcache.rb` with version and the darwin/linux archive
  SHA-256s), darwin archives include the plist
- [ ] **Step 1:** Formula: `url`/`sha256` per `on_arm`/`on_intel` (macOS) and Linux; installs binaries;
  `post_install` runs `bin/"distcache-server", "--init", "--config", etc/"distcache/distcache.conf",
  "--dir", var/"lib/distcache"` (no `--owner`: Homebrew runs as the user); `service do` runs
  `distcache-server #{etc}/distcache/distcache.conf` with `keep_alive true` and logs under `var/log`;
  `caveats` say the password was printed during install and is in `#{etc}/distcache/password`; `test do`
  starts the server on a free port with a temp config and checks `PING` after `AUTH`.
- [ ] **Step 2:** plist: per-user LaunchAgent, `ProgramArguments` with
  `~/Library/Application Support/DistCache/distcache.conf`, `RunAtLoad`, `KeepAlive`; README shows
  `distcache-server --init --config ... --dir ...` then `launchctl bootstrap gui/$(id -u) <plist>`.
- [ ] **Step 3: Verify**: `ruby -c dist/distcache.rb` on the rendered file; `plutil -lint` on the plist
  (macOS CI); a macOS CI step runs `brew install --formula ./dist/distcache.rb` and `brew test distcache`
  (informational until the tap exists).
- [ ] **Step 4: Commit** — `git commit -m "feat(release): Homebrew formula template and launchd agent"`

---

### Task 5: Windows service (preview)

**Files:**
- Create: `src/internal/winsvc/doc.go`, `winsvc_windows.go`, `handler.go` (OS-independent state machine),
  `handler_test.go`, `deploy/windows/install.ps1`, `deploy/windows/uninstall.ps1`
- Modify: `src/cmd/distcache-server/main.go` (`--service <config>` on Windows runs under the SCM),
  `scripts/release.sh` (Windows zips include the two scripts)

**Interfaces:**
- Produces:
  - `type StatusReporter interface{ Report(state State, waitHint time.Duration) error }`
  - `type Handler struct{ Start func() error; Stop func() error; Ready <-chan struct{} }`
  - `func (h *Handler) Run(r StatusReporter, ctl <-chan Control) error` (StartPending → Running after
    `Ready`; on Stop/Shutdown: StopPending with a 30 s wait hint refreshed every 10 s until `Stop` returns;
    then Stopped)
  - `func RunService(name string, h *Handler) error` (windows only: `StartServiceCtrlDispatcherW`,
    `RegisterServiceCtrlHandlerExW`, `SetServiceStatus` through `syscall.NewLazyDLL("advapi32.dll")`)
- [ ] **Step 1: Failing tests** (all OSes, fake reporter): state sequence on start; stop while `Stop`
  blocks for 25 s of fake time keeps reporting StopPending (`TestServiceStopWaitsForShutdown`, Review
  Focus 4); `Start` error → Stopped with the error.
- [ ] **Step 2:** Run — `go test ./src/internal/winsvc/` — Expected: FAIL; implement; run — Expected: PASS;
  `GOOS=windows go build ./...` and `GOOS=windows go vet ./src/internal/winsvc/`.
- [ ] **Step 3:** `install.ps1` (requires elevation): copy binaries to `%ProgramFiles%\DistCache`; run
  `--init --config ... --dir ...`; `icacls` on `%ProgramData%\DistCache`: remove inheritance, grant SYSTEM and
  Administrators full, `NT SERVICE\DistCache` modify; `sc.exe create DistCache binPath= "...\distcache-server.exe
  --service %ProgramData%\DistCache\distcache.conf" start= auto obj= "NT SERVICE\DistCache"`; `sc.exe
  failure` restart policy; start it. `uninstall.ps1` stops and deletes the service, keeps data unless
  `-Purge`.
- [ ] **Step 4: Verify** on the Windows CI runner (informational): run `install.ps1`, `PING` with the
  password, `uninstall.ps1`.
- [ ] **Step 5: Commit** — `git commit -m "feat(windows): service support and installer (preview)"`

---

### Task 6: Signed releases and package CI

**Files:**
- Modify: `.github/workflows/release.yml` (`publish` gains `id-token: write`; buildx
  `--provenance=mode=max --sbom=true`; `sigstore/cosign-installer` pinned by SHA; `cosign sign --yes
  <image>@<digest>`; `cosign sign-blob --yes --bundle SHA256SUMS.sigstore.json SHA256SUMS`; uploads the
  bundle and `distcache.rb`), `.github/workflows/ci.yml` (job `packages`: `PACKAGES=1` dist for
  linux/amd64, then the Task 2 and Task 3 container tests; `git diff --exit-code go.mod go.sum`),
  `SECURITY.md` (how to verify signatures), `docs/guides/03-deployment.md` (installers per OS, verifying a
  download with `sha256sum -c` and `cosign verify-blob`), `README.md` (install section), `CLAUDE.md`
  (`setup`, `winsvc`, packaging layout)
- [ ] **Step 1:** Write the workflow changes and docs.
- [ ] **Step 2: Verify**: YAML loads; `grep -E 'uses: [^@]+@v[0-9]'` prints nothing; the `packages` job
  passes on a branch push; a dry run of the release on a fork or with `workflow_dispatch` and a `-rc` tag
  produces signed artifacts (`cosign verify ghcr.io/...@<digest> --certificate-identity-regexp ...`).
- [ ] **Step 3: Commit** — `git commit -m "ci: signed release artifacts, SBOM and provenance; package tests"`

### Benchmarks

None: this part does not touch the request path.
