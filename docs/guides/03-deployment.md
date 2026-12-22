# Guide 3 — Installing and deploying DistCache

DistCache is one static binary with no dependencies. This guide covers the
ways to run it: a release archive on Linux, macOS or Windows, a container, a
Compose stack, and Kubernetes. It ends with a checklist for production.

| Target | What you use | Status |
|---|---|---|
| Linux (amd64, arm64) | `distcache-<version>-linux-<arch>.tar.gz` | tested in CI |
| macOS (Intel, Apple silicon) | `distcache-<version>-darwin-<arch>.tar.gz` | tested in CI |
| Windows (amd64, arm64) | `distcache-<version>-windows-<arch>.zip` | preview: it builds and is expected to work, but the test suite does not gate on Windows yet |
| Debian, Ubuntu (amd64, arm64) | `distcache_<version>_<arch>.deb`, `distcache-cli_<version>_<arch>.deb` | built at release, installed and removed in CI |
| Fedora, RHEL and derivatives (x86_64, aarch64) | `distcache-<version>-1.<arch>.rpm`, `distcache-cli-<version>-1.<arch>.rpm` | built at release, installed in a Fedora container in CI |
| Client only, any of the above | `distcache-cli-<version>-<os>-<arch>.tar.gz` (`.zip` on Windows) | the same `distcache-cli` binary as in the full archive |
| Homebrew (macOS, Linux) | `distcache.rb`, `distcache-cli.rb` release assets | generated at release; needs a tap, see below |
| Scoop (Windows) | `distcache.json`, `distcache-cli.json` release assets | generated at release; installable from the asset URL |
| winget (Windows) | `rabbicse.DistCache*.yaml` release assets | generated at release; not submitted to winget-pkgs, install with `--manifest` |
| Install scripts | `scripts/install.sh` (Linux, macOS), `scripts/install.ps1` (Windows) | run in CI against a local copy of the release |
| Docker | `deploy/docker/Dockerfile`, `docker-compose.yml` | built and smoke-tested in CI |
| Docker with GPU vector search | `deploy/docker/Dockerfile.gpu` | built locally only, see [guide 12](12-gpu.md) |
| Kubernetes | `deploy/kubernetes` (kustomize) | manifests render in CI; apply them to a test cluster before production |

## 1. Get the binaries

Tagged releases attach the archives and a `SHA256SUMS` file to the GitHub
release. To build them yourself you need only Go 1.27:

```sh
make dist              # six full, six CLI-only and six gateway archives, in dist/
TARGETS="linux/amd64" make dist
GATEWAY=0 make dist    # without the gateway (its build downloads quic-go)
```

Each archive holds `distcache-server`, `distcache-cli` (the command-line
client, see [guide 4](04-cli.md)), `distcache-bench` (the load tool), a
commented `distcache.conf`, and on Linux a systemd unit. Next to each one,
`distcache-cli-<version>-<os>-<arch>` holds only `distcache-cli`, the
LICENSE, NOTICE and a short README, for machines that only need the client,
and `distcache-gateway-<version>-<os>-<arch>` holds the
[HTTP gateway](09-gateway.md).

Check a download before you run it:

```sh
sha256sum -c SHA256SUMS --ignore-missing      # macOS: shasum -a 256 -c SHA256SUMS --ignore-missing
```

### Install script (Linux, macOS)

[scripts/install.sh](../../scripts/install.sh) does the download, the
checksum check and the copy for you. It is plain POSIX `sh` and needs `curl`
or `wget`, `tar`, and `sha256sum` or `shasum`:

```sh
curl -fsSL https://raw.githubusercontent.com/rabbicse/distcache/master/scripts/install.sh | sh
curl -fsSL https://raw.githubusercontent.com/rabbicse/distcache/master/scripts/install.sh | sh -s -- --version 2.1.0 --cli-only
```

| Option | Effect |
|---|---|
| `--version X.Y.Z` | That release instead of the latest. |
| `--prefix DIR` | Binaries go to `DIR/bin` (default `/usr/local/bin`). `--prefix "$HOME/.local"` needs no root. |
| `--cli-only` | Only `distcache-cli`, from the CLI-only archive. |
| `--systemd` | Linux: also what the header of `deploy/systemd/distcache.service` lists: the `distcache` user, `/var/lib/distcache`, `/etc/distcache/distcache.conf` (loopback, data in `/var/lib/distcache`), a generated `/etc/distcache/password`, the unit, and `systemctl enable --now distcache`. An existing config or password is kept. |

It runs `sudo` only for what the current user cannot write, and installs
nothing if the checksum does not match. `DISTCACHE_BASE_URL` points it at
another copy of a release (the directory with `SHA256SUMS` and the
archives), for example `http://127.0.0.1:8000` or `file:///tmp/dist`. To
read it before running it, download it first and run `sh install.sh`.

### Homebrew (macOS, Linux)

Each release carries two bottle-free formulae that download the prebuilt
archives above: `distcache.rb` (server, client and bench, a config in
`$(brew --prefix)/etc/distcache.conf` and a `brew services` entry) and
`distcache-cli.rb` (the client only). They conflict with each other, since
both install `distcache-cli`.

Homebrew installs formulae only from taps. Current Homebrew (checked with
7.0) refuses a formula given as a URL or a file path, `brew install
https://.../distcache.rb` and `brew install ./distcache.rb` alike, with
"Loading formulae from paths or URLs is not supported; use a formula name".
There is no `rabbicse/tap` yet. Until there is, put the release's formula in
a local tap of your own:

```sh
VERSION=2.1.0
brew tap-new --no-git "$USER/local"
curl -fsSL -o "$(brew --repository "$USER/local")/Formula/distcache.rb" \
  "https://github.com/rabbicse/distcache/releases/download/v$VERSION/distcache.rb"
brew install "$USER/local/distcache"
brew services start distcache       # 127.0.0.1:7390, web console on 127.0.0.1:7380
distcache-cli PING
```

Use `distcache-cli.rb` and `"$USER/local/distcache-cli"` for the client
alone. Upgrades work the same way: fetch the newer formula over the old one
and run `brew upgrade`. Under Homebrew the server listens on 127.0.0.1 and
keeps its data in `$(brew --prefix)/var/distcache`; the log is
`$(brew --prefix)/var/log/distcache.log`.

Once the tap exists, this becomes `brew install rabbicse/tap/distcache` (or
`rabbicse/tap/distcache-cli`).

### Scoop (Windows)

Scoop installs straight from a manifest URL, so the release assets work
today:

```powershell
$v = "2.1.0"
scoop install "https://github.com/rabbicse/distcache/releases/download/v$v/distcache.json"
# or, the client alone:
scoop install "https://github.com/rabbicse/distcache/releases/download/v$v/distcache-cli.json"
```

A manifest installed from a URL stays at that version; `scoop update`
follows new releases only once it comes from a bucket. The full manifest
keeps `distcache.conf` in Scoop's persist folder across updates; start the
server with a data folder of its own, for example
`distcache-server "$(scoop prefix distcache)\distcache.conf" --dir C:\distcache-data`
(create the folder first). It listens on port 7390.

### Linux packages (.deb, .rpm)

Each release attaches, for amd64 and arm64, two packages per format, listed
in `SHA256SUMS`:

- `distcache`: `distcache-server`, `distcache-cli` and `distcache-bench` in
  `/usr/bin`, the systemd unit, `/etc/distcache/distcache.conf` (listens on
  127.0.0.1, data in `/var/lib/distcache`) and `/var/lib/distcache`.
- `distcache-cli`: only `/usr/bin/distcache-cli`. The two packages conflict,
  since both install it.

```sh
VERSION=2.1.0
curl -fsSLO "https://github.com/rabbicse/distcache/releases/download/v$VERSION/distcache_${VERSION}_amd64.deb"
sudo apt install "./distcache_${VERSION}_amd64.deb"          # Debian, Ubuntu
sudo dnf install "./distcache-$VERSION-1.x86_64.rpm"         # Fedora, RHEL (after downloading it)
sudo systemctl enable --now distcache
REDISCLI_AUTH="$(sudo cat /etc/distcache/password)" distcache-cli PING
```

What installing does: it creates the `distcache` system user, gives it
`/var/lib/distcache` (0750) and read access to the config (0640, group
`distcache`), and generates `/etc/distcache/password` (root, 0600, 64 hex
digits from `/dev/urandom`) unless the file exists. The unit hands that file
to the server with `LoadCredential`, as in section 3. **The service is not
enabled or started**; the install prints the command above. An edited
config is kept on upgrade (dpkg asks; rpm writes `distcache.conf.rpmnew`),
and an upgrade does not restart a running server. Removing the package
stops and disables the service, which saves on the way out; nothing is
deleted, not even by `dpkg --purge`: the data, the password file and the
user stay.

The packages are not in any apt or yum repository, so `apt upgrade` and
`dnf upgrade` do not see new versions; install the next release's file the
same way. Build them yourself with `make dist` and
`scripts/gen-packages.sh <version>` (it runs a pinned
[nfpm](https://nfpm.goreleaser.com) with `go run`, so it needs network
access the first time; the root module stays dependency-free). They land in
`dist/packages/`.

### Windows: install.ps1 and winget

[scripts/install.ps1](../../scripts/install.ps1) downloads the zip for this
machine, checks it against `SHA256SUMS`, copies the executables to
`%LOCALAPPDATA%\Programs\distcache` and adds that folder to your user
`PATH`. It needs no administrator rights:

```powershell
irm https://raw.githubusercontent.com/rabbicse/distcache/master/scripts/install.ps1 | iex
# a version, or the client alone:
& ([scriptblock]::Create((irm https://raw.githubusercontent.com/rabbicse/distcache/master/scripts/install.ps1))) -Version 2.1.0 -CliOnly
```

`-InstallDir` changes the folder, `-NoPath` leaves `PATH` alone, and
`-BaseUrl` (or `DISTCACHE_BASE_URL`) points it at another copy of a release.

Each release also carries winget manifests, generated by
`scripts/gen-winget.sh` from `SHA256SUMS`: `rabbicse.DistCache.*.yaml` (server,
client and bench) and `rabbicse.DistCache.CLI.*.yaml` (the client only),
three files each. They are **not in winget-pkgs**, so `winget install
distcache` finds nothing. To use them, put one package's three files in a
folder and, from an administrator prompt once,
`winget settings --enable LocalManifestFiles`; then
`winget install --manifest .\folder`. winget unpacks the zip and puts
`distcache-server`, `distcache-cli` and `distcache-bench` on `PATH`. The two
packages both provide `distcache-cli`; install one of them.

### Publishing a tap or bucket (maintainers)

`.github/workflows/release.yml` runs `scripts/gen-homebrew.sh <version>
dist/SHA256SUMS` and `scripts/gen-scoop.sh <version> dist/SHA256SUMS` after
`make dist` and attaches the four files to the release. It pushes nothing
to any other repository. To publish them:

- **Homebrew tap.** Create the repository `rabbicse/homebrew-tap` (the
  `homebrew-` prefix is what makes `brew install rabbicse/tap/...` work) with
  a `Formula/` directory. For each release, download `distcache.rb` and
  `distcache-cli.rb` from the release into `Formula/` and commit. This can be
  automated in the tap repository itself: a workflow on a schedule or a
  `repository_dispatch` that runs
  `gh release download --repo rabbicse/distcache --pattern '*.rb' --dir Formula --clobber`
  and commits the result. Pushing from this repository's release workflow
  instead would need a token with write access to the tap.
- **Scoop bucket.** Create a repository such as `rabbicse/scoop-bucket` with
  a `bucket/` directory and copy `distcache.json` and `distcache-cli.json`
  into it once. After that the manifests' `checkver` and `autoupdate`
  sections let the bucket update itself: Scoop's bucket template runs
  `checkver.ps1 -Update` on a schedule, which reads the latest GitHub release,
  rewrites the URLs and takes the hashes from the release's `SHA256SUMS`.
  Users then run `scoop bucket add rabbicse https://github.com/rabbicse/scoop-bucket`
  and `scoop install rabbicse/distcache`.

The generators read only `SHA256SUMS`, so they can be run by hand against a
published release too:

```sh
gh release download v2.1.0 --repo rabbicse/distcache --pattern SHA256SUMS --dir /tmp/dc
scripts/gen-homebrew.sh 2.1.0 /tmp/dc/SHA256SUMS     # dist/homebrew/
scripts/gen-scoop.sh 2.1.0 /tmp/dc/SHA256SUMS        # dist/scoop/
```

## 2. Settings that matter everywhere

DistCache reads a `redis.conf`-style file and `--name value` arguments;
arguments win. `deploy/distcache.conf` documents each setting.

| Setting | Default | Why you care |
|---|---|---|
| `bind`, `port` | `0.0.0.0`, `7390` | Where clients connect. |
| `requirepass`, `requirepass-file` | unset | The password, or the file that holds it (see [the security guide](05-security.md)). Without one, protected mode serves only clients on the same machine, and a server that is reachable from other hosts with protected mode off generates one. |
| `protected-mode` | `yes` | Leave it on unless the network itself is the access control (a container port, a private subnet). |
| `dir` | `.` | Where `dump.dcs` and `appendonly.aof` live. Put it on a persistent disk. |
| `appendonly`, `appendfsync` | `no`, `everysec` | Turn `appendonly` on to keep every acknowledged write. With `everysec` and `no`, every write a client was told succeeded survives a crash of the process alone (`kill -9`, OOM killer). One difference from Redis: another client can read a new value a few microseconds before its AOF bytes reach the kernel, and if the process dies in that window the value is lost even though someone saw it (Redis writes the AOF before any reply). A write that depends on a value it read is acknowledged only after both are written. On a power loss `everysec` can lose about the last second and `no` whatever the OS had not flushed. `always` loses nothing and is slower. Turning `appendonly` on over an existing `dump.dcs` keeps its data: the first start writes the AOF from it. |
| `save` | `3600 1 300 100 60 10000` | Automatic snapshots. They are also what a server without the AOF restarts from. |
| `maxmemory`, `maxmemory-policy` | `0`, `noeviction` | Cap the data set, for example `4gb`. Leave room for client buffers and Go's own overhead: about 60% of the machine or container limit is a safe start. |
| `gc-heap-floor` | `auto` | Garbage the heap may gather between collections while the data is small: half of `maxmemory`, else a sixteenth of the machine's or container's memory (or `GOMEMLIMIT`), at most 2 GB and an eighth of that memory. Fewer collections are expected to make writes faster, at the cost of up to that much extra memory; once the data is larger, Go's default applies. Set a size for a fixed floor, or `0` to turn it off and keep memory lowest. `INFO memory` shows `gc_heap_floor_effective`. |
| `gc-memory-limit` | `auto` | A soft memory limit for the Go runtime: near it, garbage is collected sooner, so memory stays near the limit instead of about twice the data. Auto takes 90% of a container's memory limit, or `maxmemory` plus half of it (at least 64 MB more) and about 24 KB per connection for Go's own overhead, whichever is smaller; with neither, or with `GOMEMLIMIT` in the environment, it sets none. A size (at least 32 MB) sets that limit, `0` leaves the runtime's alone. When what the runtime uses comes within 10% of the limit, the limit is raised to 1.25x of it so the collector does not run constantly, but never above 98% of a container's memory limit. `GOGC` in the environment turns `gc-heap-floor` off, not this. `INFO memory` shows `gc_memory_limit_effective` and `gc_heap_goal`. |
| `shards` | `256` | Number of keyspace shards. Fixed at startup; the default suits up to a few dozen cores. |
| `threads` | `0` (automatic) | Threads that run requests (`GOMAXPROCS`). Automatic uses the CPUs the process may run on (its affinity mask, for example from `taskset`) capped by a container CPU limit. Set it when several servers share a host (see below). Fixed at startup; `io-threads` is accepted as an alias. |

### Several servers on one host

Each server sizes itself to the whole machine by default. Several of them on
one host (cluster nodes, a primary with its replicas) then run more threads
than there are CPUs, and they slow each other down through context switches
and cache misses. Give each one its share: `threads` = CPUs ÷ servers,
rounded up, for example `--threads 2` for six nodes on twelve cores. Or pin
each one to its own CPUs with `taskset -c 0,1 distcache-server ...` (or
`cpuset` in a container): automatic sizing then counts only those CPUs.
Pinning is the better of the two, since each server then also keeps its own
caches. A container CPU limit (cgroup `cpu.max`, for example
`docker run --cpus 2`) needs nothing: with `threads 0` Go sizes to the limit
and follows it, and the affinity mask, when either changes at run time. An
explicit `threads` (or the `GOMAXPROCS` environment variable) stops that
following. `INFO server` shows the result in `gomaxprocs` (and the setting
in `threads`).

On `SIGTERM` or Ctrl-C the server stops taking commands, writes its data and
exits. Give it time to finish: a large data set can take tens of seconds.

### Compressed snapshots

`rdbcompression yes` compresses snapshots with DEFLATE at its fastest level:
the files `SAVE` and `BGSAVE` write, the preamble `BGREWRITEAOF` writes at the
start of the AOF, and the full sync sent to a replica. It is `no` by default,
unlike Redis. Set it in the config file, as `--rdbcompression yes`, or with
`CONFIG SET` while the server runs. Commands appended to the AOF and `DUMP`
payloads are never compressed.

The trade-off is disk space and replication traffic against CPU and time.
Measured on one machine (Apple M1, 8 cores, busy with other work, so treat the
times as rough; best of 10 runs) with 100,000 keys holding 1 KB JSON values:

| | `rdbcompression no` | `rdbcompression yes` |
|---|---|---|
| Snapshot file | 104 MB | 29 MB |
| `SAVE` | 0.31 s | 1.07 s |
| Load at startup | 0.23 s | 1.46 s |

Your ratio depends on your data: values that are already compressed or random
do not shrink, and still cost time. Run it yourself with
`go test ./src/internal/server -run '^$' -bench BenchmarkSnapshot_`.

Compression does not slow down ordinary commands directly: it runs without
shard locks, and nothing on the command path changes. But a snapshot that takes
longer makes `FLUSHALL`, `SWAPDB` and writing scripts, which wait for a
running snapshot to finish, wait longer, and it competes with clients for CPU.
A replica's full sync and a restart take longer too, unless the network or the
disk is the slower part.

Compatibility:

- **A `redis.conf` that contains `rdbcompression yes`, as Redis's sample file
  does, now turns compression on.** Earlier DistCache releases accepted the
  line and ignored it. Set it to `no` if you do not want compression.
- A server loads compressed and uncompressed files, whatever its own setting.
- A master compresses a full sync only for a replica that says it can read it
  (`REPLCONF capa dcsnap-compression`). An older DistCache replica does not, so
  it is sent an uncompressed snapshot; upgrade order does not matter.
- While a master builds a snapshot for such a replica, it sends a blank line
  every second, so a large data set does not run into the replica's 60 s
  timeout. This needs both ends upgraded: with an older replica or master, a
  snapshot that takes more than 60 s to build still fails the sync.
- Older DistCache releases refuse a compressed `dump.dcs` or AOF at startup
  (`snapshot: unsupported version 2`). Before you downgrade, run
  `CONFIG SET rdbcompression no`, then `SAVE`, and `BGREWRITEAOF` if the AOF is
  on.

An application with large values can also compress or protobuf-encode them
itself before it sends them. That costs the server nothing, and it saves memory
and network traffic as well as disk space.

## 3. Linux

```sh
tar -xzf distcache-2.1.0-linux-amd64.tar.gz && cd distcache-2.1.0-linux-amd64
./distcache-server distcache.conf            # foreground, Ctrl-C to stop
```

The `.deb` and `.rpm` packages (section 1) set all of this up. By hand, as a
service:

```sh
sudo useradd --system --home /var/lib/distcache --shell /usr/sbin/nologin distcache
sudo install -m 0755 distcache-server /usr/local/bin/
sudo install -d -o distcache -g distcache -m 0750 /var/lib/distcache
sudo install -D -m 0640 -o root -g distcache distcache.conf /etc/distcache/distcache.conf
sudo sed -i 's|^dir .*|dir /var/lib/distcache|' /etc/distcache/distcache.conf
openssl rand -hex 32 | sudo install -m 0600 -o root -g root /dev/stdin /etc/distcache/password
sudo install -m 0644 distcache.service /etc/systemd/system/
sudo systemctl daemon-reload && sudo systemctl enable --now distcache
journalctl -u distcache -f
```

Set `appendonly yes` in `/etc/distcache/distcache.conf` before you start it.
The unit runs as an unprivileged user that can write only to
`/var/lib/distcache`.

The password lives in `/etc/distcache/password`. The unit's
`LoadCredential=password:/etc/distcache/password` copies it into a private
directory owned by the service user, and `DISTCACHE_PASSWORD_FILE=%d/password`
points the server at it. The password is not on the command line or in the
config file, and the unit sets `UMask=0077`.

## 4. macOS

```sh
tar -xzf distcache-2.1.0-darwin-arm64.tar.gz && cd distcache-2.1.0-darwin-arm64
xattr -d com.apple.quarantine distcache-server distcache-cli distcache-bench 2>/dev/null   # downloaded binaries are not notarized
./distcache-server distcache.conf
```

## 5. Windows (preview)

Install with `scripts/install.ps1`, Scoop or winget (section 1), or unzip
the archive, then in PowerShell:

```powershell
cd distcache-2.1.0-windows-amd64
.\distcache-server.exe distcache.conf --dir C:\distcache-data
```

Create the data folder first. Stop the server with Ctrl-C so it can save.
Unix sockets and the systemd unit do not apply.

The server cannot run as a Windows service yet: it does not speak the
service control protocol, so `sc.exe create` alone gives error 1053
([the design for it](../design/windows-service.md)). Meanwhile:

- **Docker (recommended).** Run the Linux image (section 6) under Docker
  Desktop or WSL 2. That is the tested setup, with health checks and a
  restart policy.
- **Task Scheduler**, to start it when you log on:

  ```powershell
  $dir = "$env:LOCALAPPDATA\Programs\distcache"      # where install.ps1 puts it
  New-Item -ItemType Directory -Force C:\distcache-data | Out-Null
  $action = New-ScheduledTaskAction -Execute "$dir\distcache-server.exe" `
    -Argument "`"$dir\distcache.conf`" --dir C:\distcache-data --appendonly yes" -WorkingDirectory C:\distcache-data
  $settings = New-ScheduledTaskSettingsSet -ExecutionTimeLimit ([TimeSpan]::Zero) -RestartCount 3 -RestartInterval (New-TimeSpan -Minutes 1)
  Register-ScheduledTask -TaskName DistCache -Action $action -Trigger (New-ScheduledTaskTrigger -AtLogOn) -Settings $settings
  Start-ScheduledTask -TaskName DistCache
  ```

  Ending the task kills the process without a chance to save, which is why
  the example turns on `appendonly`: at most about the last second of
  writes is lost. With the sample config the server listens on every
  interface but, in protected mode without a password, answers only this
  machine; set `requirepass-file` before you let others in.

## 6. Docker

```sh
make docker                                   # builds distcache:dev
docker run -d --name distcache -p 127.0.0.1:7390:7390 -v distcache-data:/data distcache:dev
docker logs distcache                         # the generated password is here
```

With no password configured, the server generates one at first start, prints
it once to standard error (so it is in `docker logs`) and saves it in
`/data/distcache.password`. It reuses the file on later starts. To choose the
password yourself, mount it as a secret file with mode 0444. The image runs
as uid 65532, so the file must be readable by others; keep it in a private
directory. A 0400 file owned by your host user cannot be read in the
container, and the server refuses to start.

```sh
openssl rand -hex 32 > pw && chmod 444 pw
docker run -d --name distcache -p 127.0.0.1:7390:7390 -v distcache-data:/data \
  -v "$PWD/pw:/run/secrets/distcache_password:ro" distcache:dev --dir /data --appendonly yes
```

The server reads `/run/secrets/distcache_password` with no flag. You can also
point `DISTCACHE_PASSWORD_FILE` at another path. `DISTCACHE_PASSWORD` works
but shows in `docker inspect`. To run with no password on purpose, set
`DISTCACHE_ALLOW_NO_AUTH=yes`.

The image is the static server and `distcache-cli` on a distroless base,
running as uid 65532 with `/data` as its only writable path. It has no
shell. Run the client inside a container, or from the image against any
server:

```sh
docker exec -it distcache /distcache-cli          # then AUTH <password>
docker run --rm -it --network host --entrypoint /distcache-cli ghcr.io/rabbicse/distcache -p 7390
```

**Health check.** The image's `HEALTHCHECK` runs
`/distcache-cli -t 3 --server-auth /data -e PING` every 30 s (every 2 s
during the first minute on Docker Engine 25 and later), so `docker ps` shows
`healthy` and Compose can wait for it (`depends_on: condition:
service_healthy`). `--server-auth` looks for the password the way the
server does: `DISTCACHE_PASSWORD`, the file in `DISTCACHE_PASSWORD_FILE`,
`/run/secrets/distcache_password`, then the password the server generated in
`/data/distcache.password`. That covers the default command, a secret file
and the environment. A server on another port or data directory, or with
its password in a config file or argument, needs its own check, for example
`--health-cmd '["/distcache-cli","-p","7000","--pass-file","/run/secrets/other","-e","PING"]'`
or a Compose `healthcheck: test:` (as `deploy/docker/cluster/compose.yaml`
does).

Arguments after the image name replace the default command, so pass `--dir
/data` yourself, as above. With no arguments the container runs with
`--protected-mode no`, because every client of a container arrives from a
non-loopback address. That is safe now: without a password the server
generates one. Publish the port on `127.0.0.1` unless other hosts need it.

The web console listens on loopback inside the container, so it is not
reachable from the host by default. To use it, bind it to all container
addresses, set a password and publish port 7380 on the host's loopback only:

```sh
docker run -d --name distcache -p 127.0.0.1:7390:7390 -p 127.0.0.1:7380:7380 \
  -v distcache-data:/data -v "$PWD/pw:/run/secrets/distcache_password:ro" \
  distcache:dev --dir /data --appendonly yes --web-bind 0.0.0.0
```

It then serves HTTPS with a generated certificate (the browser will warn). See
[the web console guide](02-web-console.md).

For several CPU architectures in one image:

```sh
make docker-multiarch IMAGE=registry.example.com/distcache:2.1.0 DOCKER_FLAGS=--push
```

Pushing a tag such as `v2.1.0` to GitHub runs `.github/workflows/release.yml`,
which publishes `ghcr.io/rabbicse/distcache:<version>` and
`ghcr.io/rabbicse/distcache-gateway:<version>` (the [HTTP gateway](09-gateway.md),
from `deploy/docker/gateway/Dockerfile`) for amd64 and arm64, each with an
SBOM and SLSA provenance attestation (`docker buildx imagetools inspect
<image> --format '{{json .SBOM}}'`). Nothing is pushed to Docker Hub.

### Compose

```sh
cd deploy/docker
mkdir -p secrets && openssl rand -hex 32 > secrets/distcache_password && chmod 444 secrets/distcache_password
docker compose up -d                      # one node on 127.0.0.1:7390
docker compose --profile replica up -d    # plus a read-only replica on :6380
```

The password file is a Compose secret named `distcache_password`, mounted at
`/run/secrets/distcache_password`. The replica also sets
`DISTCACHE_MASTERAUTH_FILE` to that path. No password is in a command line.
Both services keep their data in named volumes, run with a read-only root
filesystem and get two minutes to shut down cleanly. The replica starts once
the primary's health check passes.

### Compose with the gateway

`deploy/docker/gateway/compose.yaml` puts DistCache on an internal network
that only the [HTTP gateway](09-gateway.md) reaches; browsers and apps talk
HTTPS (and HTTP/3) to the gateway on port 8443. With the published images:

```sh
cd deploy/docker
mkdir -p secrets && openssl rand -hex 32 > secrets/distcache_password && chmod 444 secrets/distcache_password
cd gateway
export DISTCACHE_IMAGE=ghcr.io/rabbicse/distcache:2.1.0 GATEWAY_IMAGE=ghcr.io/rabbicse/distcache-gateway:2.1.0
docker run --rm "$GATEWAY_IMAGE" gen-token          # keep the token; its sha256 goes into tokens.json
cp tokens.example.json tokens.json                  # then replace the example entries
mkdir -p tls                                        # cert.pem and key.pem, readable by uid 65532
docker compose up -d --no-build
curl https://<host>:8443/healthz
```

For a local try without a certificate, replace the `--tls-cert` and
`--tls-key` lines in `compose.yaml` with `--dev-self-signed` and use
`curl -k`. The gateway waits for DistCache's health check, and both read the
password from the same Compose secret. Without the two variables Compose
builds `distcache:dev` and `distcache-gateway:dev` from the source tree.

### What is generated and what is published

A tagged release publishes exactly two things: the GitHub release (archives,
`SHA256SUMS`, `.deb` and `.rpm` packages, Homebrew formulae, Scoop and
winget manifests) and the two images on ghcr.io. Nothing goes to an apt or
yum repository, a Homebrew tap, a Scoop bucket, winget-pkgs or Docker Hub;
each of those needs the owner to set it up (section 1 describes how for the
tap and bucket).

## 7. Kubernetes

`deploy/kubernetes/base` is one DistCache pod in a StatefulSet with a 10 Gi
volume, a ClusterIP Service `distcache:7390`, and its configuration in a
ConfigMap.

```sh
kubectl create namespace distcache
kubectl -n distcache create secret generic distcache-auth \
  --from-literal=password="$(openssl rand -base64 32)"
kubectl apply -k deploy/kubernetes/base
kubectl -n distcache rollout status statefulset/distcache
```

The pod will not start until the `distcache-auth` Secret exists. That is on
purpose: there is no way to deploy it without a password. The Secret is
mounted as a volume at `/run/secrets/distcache` (mode 0440, `fsGroup`
65532), and the ConfigMap sets `requirepass-file
/run/secrets/distcache/password`. Replicas also set `masterauth-file`. No
password is in `args` or in an environment variable.

Before you apply it, set three things:

1. **The image.** `kustomization.yaml` points at
   `ghcr.io/rabbicse/distcache:2.1.0`. Change `newName` and `newTag` to an
   image you have pushed.
2. **Memory.** The container limit is 2 Gi, `GOMEMLIMIT` is 1800 MiB and
   `maxmemory` is 1 GB. Raise all three together and keep the same
   proportions.
3. **Storage.** `volumeClaimTemplates` asks for 10 Gi from the default
   storage class.

Try it from inside the cluster:

```sh
kubectl -n distcache run cli --rm -it --image=redis:8.4 -- \
  redis-cli -h distcache -p 7390 -a "$(kubectl -n distcache get secret distcache-auth -o jsonpath='{.data.password}' | base64 -d)" ping
```

### Primary and replicas

```sh
kubectl apply -k deploy/kubernetes/overlays/replication
```

This adds a second StatefulSet with two read-only replicas and a Service
`distcache-replica:7390` for reads. Writes still go to `distcache:7390`.

Replication is asynchronous and, outside cluster mode, DistCache has **no
automatic failover**. If
the primary pod dies, Kubernetes restarts it on the same volume and it
reloads its own data; the replicas reconnect by themselves. Clients cannot
write during that time. A replica is not promoted for you, but you can move
the primary role on purpose with `FAILOVER` (see below). If you need a
primary that survives the loss of a node without waiting for the restart,
use [cluster mode](07-cluster.md), where a replica takes over automatically.
These manifests do not set up a cluster.

`FAILOVER [TO host port [FORCE]] [TIMEOUT ms]` runs a planned switch: the
primary pauses writes, waits until the replica has acknowledged everything,
becomes a replica of it and tells it to take over (`PSYNC ... FAILOVER`).
`FAILOVER ABORT` cancels it; `INFO replication` shows `master_failover_state`
(`no-failover`, `waiting-for-sync`, `failover-in-progress`). Without
`TIMEOUT` it waits until you abort. `FORCE` (needs `TO` and `TIMEOUT`) fails
over after the timeout even if the replica is behind, which can lose the
writes it has not received. Point clients at the new primary yourself.

While a failover is in progress the old primary refuses `REPLICAOF`; use
`FAILOVER ABORT` to leave it. One window exists, as in Redis: if the new
primary takes over but its `+CONTINUE` reply is lost, the old primary's retry
is refused ("PSYNC FAILOVER can't be sent to a master") and it aborts, going
back to primary while the target is also a primary. If a failover ends with a
lost connection at that moment, check `ROLE` on both nodes before sending
traffic. Writes, eviction and active expiry are held while it waits; clients
blocked on keys are disconnected with `-UNBLOCKED` when the old primary
becomes a replica.

Before it looks at the replica's offset, the primary waits for writes that
were already running when the pause began (from clients, the console and
embedded sessions, including blocking pops). That wait is bounded only by
`TIMEOUT` and by `FAILOVER ABORT`, so a write that runs for a very long
time delays the failover, or times it out, instead of being skipped.

A blocking command that arrives during the pause and was held before it first
looked for data counts its `BLOCK` timeout from the end of the pause, and
`CLIENT UNBLOCK` cannot release it while it is held (it returns 0). Waiters
that were woken and are held by the pause honour both.

#### Faster apply on replicas with more CPUs

A replica applies its master's stream in the master's exact order, one
command at a time, like Redis. A replica with two or more CPUs that falls
behind its master can apply in parallel:

```sh
redis-cli -h distcache-replica -p 7390 CONFIG SET replica-apply-workers 4
```

or `replica-apply-workers 4` in the replica's config file. The value is 1 to
64 (default 1) and takes effect at the next batch. Writes to a single key (or
to keys on one shard) then run on per-shard workers; everything else
(`SELECT`, transactions, scripts, `FLUSHDB`, commands on keys of several
shards) runs alone once the workers have finished. What this changes for
readers of the replica:

- Each key still changes in the master's order.
- At the end of every batch (about 256 KiB of stream) the replica's data is
  the master's at that offset, and offsets, `WAIT` and the replica's own
  replicas and AOF only ever see whole batches.
- Within a batch, a later write to one key may land before an earlier write
  to another key. Anything on the replica that looks at several keys can see
  that in-between state, not only plain reads:
  - keyspace notifications from the replica, which can arrive in a different
    order across keys than on the master;
  - blocking reads on several keys (`BLPOP`, `XREAD` with several streams);
  - multi-key reads (`MGET`, `SUNION`, ...) and `WATCH`/`MULTI` on the
    replica;
  - a `SAVE` or `BGSAVE` taken on the replica, which can capture a mid-batch
    state across keys. (Snapshots store no replication offset, so a restarted
    replica does a full sync from its master anyway.)

  Keep 1 if anything depends on the order of writes across keys, for example
  a flag key set after the data it guards.
- If applying a command panics on a worker, the replica drops the link and
  does a full resync, since some later commands may already have been
  applied. If the node is promoted (`REPLICAOF NO ONE`) after such a panic
  and before that full resync, it keeps the commands applied past its offset,
  and its own replicas may diverge from it: let it resync first.

The base includes a NetworkPolicy: only pods labelled
`distcache-client: "true"` and the replica pods may reach port 7390. Label
your application pods, and use a network plugin that enforces NetworkPolicy.
Traffic on port 7390 is cleartext: use a private network or a mesh, or
configure `tls-port` ([the security guide](05-security.md#7-tls)).
The pods do not mount a service-account token.

Not in the manifests, and worth adding for your cluster: a
PodDisruptionBudget and backups of the volume.

## 8. Checklist before production

- [ ] A password is set from a file or secret, not the command line, and the
      port is reachable only from the hosts that need it. Outside a private
      network, serve clients on `tls-port` (section 7 of
      [the security guide](05-security.md#7-tls)).
- [ ] `appendonly yes`, on a persistent disk. Schedule `BGREWRITEAOF` (for
      example nightly): the log is not compacted automatically.
- [ ] `maxmemory` is set, with a policy that fits: `noeviction` for a
      database, `allkeys-lru` or `allkeys-lfu` for a cache.
- [ ] `enable-debug-command` and `enable-protected-configs` are left at `no`.
- [ ] You back up `dump.dcs` and `appendonly.aof`. A copy of the data
      directory taken after `BGSAVE` is a consistent backup.
- [ ] You have restarted the server on a copy of production data and checked
      that it comes back with the same `DBSIZE`.
- [ ] You know what these manifests do not give you: automatic failover
      (that needs [cluster mode](07-cluster.md)) and TLS (add the `tls-*`
      settings and certificates yourself).
      [redis-compatibility.md](../redis-compatibility.md) has the full list.
