<p align="center"><img src="docs/assets/logo.svg" alt="DistCache" width="320"></p>

<p align="center">
  <b>A multi-threaded, Redis-compatible in-memory server, built in Go.</b><br>
  Commands run on every CPU core at once, not one at a time on a single thread.<br>
  Vector search for AI apps, Redis Cluster-compatible cluster mode and a live web console are built in. Any Redis client works unchanged.
</p>

<p align="center">
  <a href="https://github.com/rabbicse/distcache/actions/workflows/ci.yml"><img src="https://github.com/rabbicse/distcache/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
  <img src="https://img.shields.io/badge/Go-1.27-00ADD8?logo=go" alt="Go 1.27">
  <img src="https://img.shields.io/badge/Redis-8.4%20compatible-DC382D?logo=redis&logoColor=white" alt="Redis 8.4 compatible">
  <img src="https://img.shields.io/badge/dependencies-none-2ea44f" alt="No dependencies">
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-Apache%202.0-blue" alt="Apache 2.0"></a>
</p>

---

<p align="center">
  <a href="https://youtu.be/jmfr4aAhiWw"><img src="docs/assets/video/distcache-tour-preview.gif" alt="Animated preview of the DistCache tour: one thread versus every core, benchmarks against Redis, the web console's dashboard, keys, console and settings, vector search speed and cluster mode." width="720"></a>
  <br>
  <sub><b><a href="https://youtu.be/jmfr4aAhiWw">▶ Watch the 7.5-minute tour on YouTube</a></b> (narrated, with captions): why every core matters, Redis compatibility, benchmarks on one desktop, a walk through the web console (dashboard, keys, explore, console, server pages, settings, connect, cluster), vector search for AI, value compression, cluster mode with automatic failover, the HTTP gateway, and getting started in three commands.</sub>
  <br>
  <sub>Want everything? <b><a href="https://youtu.be/IoF1t57-K7w">▶ Watch the full 12-minute tour</a></b>: the same walk-through plus the Playground and CLI, data types, geo, Bloom filters, transactions, Lua scripting, pub/sub, persistence, replicas and deployment.</sub>
</p>

DistCache answers Redis 8.4 commands, but it does not run them one at a time.
Each connection gets its own goroutine (a lightweight thread managed by Go),
the data is split into 256 shards with a lock each, and Go's scheduler spreads
the work over every CPU core. Commands on keys in different shards run in
parallel, and
one slow command does not make every other client wait. The same server
stores embeddings and finds the nearest ones for AI apps, with Redis 8's
vector-set commands, and it scales out with a cluster mode that Redis Cluster
clients already understand. It is one Go binary with no dependencies.

## Getting started

New to DistCache or to Redis? [The getting-started guide](docs/getting-started/README.md)
installs the server, runs the first commands, opens the web console and explains
passwords, with the exact output of each step. The server listens on port 7390
and the web console on port 7380. Then pick your language or framework:
[Go](docs/getting-started/go.md),
[Python](docs/getting-started/python.md),
[Node.js](docs/getting-started/node.md),
[Java](docs/getting-started/java.md),
[Kotlin](docs/getting-started/kotlin.md),
[C#](docs/getting-started/csharp.md),
[PHP](docs/getting-started/php.md),
[Ruby](docs/getting-started/ruby.md),
[Rust](docs/getting-started/rust.md),
[Spring Boot](docs/getting-started/spring-boot.md),
[ASP.NET Core](docs/getting-started/aspnet-core.md),
[Laravel](docs/getting-started/laravel.md),
[Rails](docs/getting-started/rails.md),
[fullstack demo](docs/getting-started/fullstack.md).
Each guide is checked step by step against a real server.

Prefer clicking to typing? The web console's **Playground**
(<http://localhost:7380/playground>) has 14 guided tutorials, from first
steps through queues, leaderboards, streams and Lua to vector search. Each
step explains one idea, shows the exact commands and runs them with one click.
The console's **Docs** menu has a six-step Getting started page and
copy-paste connection code for 13 languages and frameworks, both filled in
with your server's address, plus short guides to persistence, security,
cluster, compression, vector search and the CLI.

## Every core, not one thread

Redis executes every command on one main thread (its `io-threads` only
parallelise network I/O). DistCache executes commands on all cores at once:
a command locks only the shards its keys live on, so commands on other
shards run at the same time, and reads run in parallel even on the same
shard. While one client ran a long `SINTERCARD` in a loop, Redis served about
700 `GET`s per second to the others; DistCache kept serving about 186,000.
Writes to one hot key still take turns, and Lua scripts lock every shard.

## Vector search for AI apps

Store embeddings, find the nearest ones, and filter on their attributes,
with the same commands as Redis 8's vector sets:

```sh
redis-cli -p 7390 VADD docs VALUES 3 0.9 0.1 0.0 reset-password SETATTR '{"lang":"en"}'
redis-cli -p 7390 VADD docs VALUES 3 0.1 0.9 0.2 shipping-times SETATTR '{"lang":"en"}'
redis-cli -p 7390 VADD docs VALUES 3 0.8 0.3 0.1 forgot-login SETATTR '{"lang":"en"}'

redis-cli -p 7390 VSIM docs VALUES 3 0.85 0.2 0.0 COUNT 2 FILTER '.lang == "en"'
# 1) "reset-password"
# 2) "forgot-login"
```

Real embeddings have hundreds of dimensions; send them as binary with
`FP32` instead of `VALUES`. Use it for retrieval (RAG), semantic search,
recommendations, agent memory or finding duplicates.

### Faster than Redis at search and at loading

100,000 vectors of 384 dimensions, top 10 results:

| | DistCache | Redis 8.4.8 | Redis, 4 I/O threads |
|---|---:|---:|---:|
| Searches per second, 1 client | **3,605** | 2,278 | 1,976 |
| Searches per second, 8 clients | **12,377** | 6,855 | 4,253 |
| Searches per second, 50 clients | **12,441** | 6,621 | 4,886 |
| p99 latency, 50 clients | **15.2 ms** | 16.7 ms | 18.8 ms |
| Vectors loaded per second (`VADD ... CAS`, 8 clients) | **3,492** | 2,295 | 1,866 |
| Recall | 1.000 | 1.000 | 1.000 |

Measured on 2026-12-11 on a 4-core, 8-thread Intel Core i7-4790, with the
server and the load tool on separate cores; each figure is the median of
three runs. The data is synthetic (random vectors around 200 centres), so
measure with your own sizes:

```sh
go run ./src/cmd/vectorbench -addr 127.0.0.1:7390 -n 100000 -dim 384
```

It is fast because searches run in parallel on all cores, and the
comparison of two vectors is written in AVX2 assembly (on x86-64; other
processors use Go code). Details and limits:
[docs/internals/vector-sets.md](docs/internals/vector-sets.md).

## The rest of Redis, too

Behaviour and replies follow Redis 8.4: 324 commands, Lua scripting,
functions, transactions, pub/sub, streams, persistence, replication and
cluster mode. `COPY` also duplicates vector sets and Bloom filters, which
Redis refuses to do.

## Cluster mode

Cluster mode spreads the keys over several primaries, each with replicas.
To clients it is Redis Cluster: 16384 hash slots, `{hash tags}`, `MOVED` and
`ASK` redirects, and the same `CLUSTER` replies, so `redis-cli -c` and
`redis-cli --cluster`, go-redis `ClusterClient`, redis-py `RedisCluster`,
Jedis, Lettuce and ioredis work unchanged. When a primary dies, a replica
takes over. On the test machine (3 primaries, 3 replicas,
`cluster-node-timeout 2000`; the default is 15000), writes to the dead
primary's slots succeeded again after about 3 seconds, and moving slots while
clients wrote lost none of 2,613 acknowledged writes. Six nodes on one host:

```sh
for port in 7390 7391 7392 7393 7394 7395; do
  mkdir -p /tmp/dc-$port
  distcache-server --port $port --cluster-enabled yes --dir /tmp/dc-$port --web-port 0 &
done
redis-cli --cluster create 127.0.0.1:7390 127.0.0.1:7391 127.0.0.1:7392 \
  127.0.0.1:7393 127.0.0.1:7394 127.0.0.1:7395 --cluster-replicas 1 --cluster-yes
redis-cli -c -p 7390 SET user:1 alice
```

The nodes talk over their own bus (client port + 10000), authenticated with
`requirepass` when one is set, so a cluster is all DistCache nodes. Read
[the cluster guide](docs/guides/07-cluster.md), or start a six-node cluster
with Docker Compose from
[deploy/docker/cluster/compose.yaml](deploy/docker/cluster/compose.yaml).
The web console's Cluster tab shows slot coverage and the nodes of each shard.

## Browsers and mobile apps: the HTTP gateway

Browsers cannot open a Redis connection, and a mobile app should not hold
the cache's password. `distcache-gateway` is a separate program that puts a
small JSON API over HTTPS in front of DistCache: read, write, count, publish
and subscribe (Server-Sent Events). Each user gets a bearer token that
reaches only their own key prefix and a fixed set of operations, never a raw
command. HTTP/3 (QUIC), HTTP/2 and HTTP/1.1 share one port; HTTP/3 is meant
for slow and lossy mobile networks.

```sh
distcache-gateway --tokens tokens.json --dev-self-signed --upstream 127.0.0.1:7390
curl -k -H "Authorization: Bearer $TOKEN" -X PUT --data-binary 'hello' 'https://localhost:8443/v1/kv/greeting?ttl=60'
curl -k -H "Authorization: Bearer $TOKEN" https://localhost:8443/v1/kv/greeting
```

It works with one node or a cluster. It lives in its own Go module,
[gateway/](gateway), with one outside dependency (quic-go, for HTTP/3); the
server itself stays dependency-free. Read [the gateway guide](docs/guides/09-gateway.md);
browser, iOS and Android examples are in [examples/gateway](examples/gateway/README.md).

## Why DistCache

- **Multi-threaded command execution.** A command locks only the shards its
  keys live on, so commands on other keys run at the same time on other
  cores, and reads run in parallel even on the same shard. Writes to one hot
  key still take turns, and Lua scripts lock every shard.
- **One slow command does not stall everyone.** While one client ran a
  long `SINTERCARD` in a loop, Redis served about 700 `GET`s per second
  to the others. DistCache kept serving about 186,000.
- **Vector search for AI.** Redis 8's vector-set commands, with more
  searches per second than Redis 8.4.8 in the table above.
- **Drop-in.** `redis-cli`, go-redis, Jedis, redis-py and ioredis connect
  as they would to Redis. Replies are checked against a real Redis 8.4 in
  differential tests.
- **Scales out.** Cluster mode speaks the Redis Cluster protocol, with
  replicas per shard and automatic failover.
- **No dependencies.** One static Go binary. The Lua 5.1 interpreter is
  built in too.
- **Durable and replicated.** Copy-on-write snapshots that do not block
  writers, an append-only file, and master–replica replication with partial
  resync.
- **Secure defaults, like Redis.** Protected mode, protected configs and
  `DEBUG` turned off unless you enable it.

When Redis is still the better choice, and how to try DistCache in its
place: [docs/why-distcache.md](docs/why-distcache.md).

<p align="center"><img src="docs/diagrams/c4-context.svg" alt="DistCache in its environment: applications, operators, replicas and local disk" width="900"></p>

## Quick start

Requires Go 1.27.

```sh
make build
./bin/distcache-server --dir /tmp/distcache
```

or, without building:

```sh
go run ./src/cmd/distcache-server
```

The default port is 7390, not Redis's 6379, so DistCache and Redis can run
side by side. Upgrading from an earlier version? Set `port 6379` (or pass
`--port 6379`) to keep the old behaviour.

Then use any Redis client:

```sh
redis-cli -p 7390 PING
redis-cli -p 7390 SET name mehedi
redis-cli -p 7390 GET name
```

With Docker (port 7390, data in `/data`, unprivileged user), from the
published image or built locally with `make docker` (`distcache:dev`):

```sh
docker run --rm -p 127.0.0.1:7390:7390 -v distcache-data:/data ghcr.io/rabbicse/distcache
docker logs <container>        # the generated password is printed once at first start
docker run --rm -it --network host --entrypoint /distcache-cli ghcr.io/rabbicse/distcache -p 7390
```

With no password configured, the container generates one and saves it in
`/data/distcache.password`. To choose your own, mount a secret file:

```sh
docker run --rm -p 127.0.0.1:7390:7390 -v distcache-data:/data \
  -v "$PWD/pw:/run/secrets/distcache_password:ro" distcache:dev
```

Clients then send `AUTH <password>` (`redis-cli -a`, or `REDISCLI_AUTH`).
The image has a health check that finds the password the same way, so
`docker ps` shows `healthy`. The HTTP gateway is published too, as
`ghcr.io/rabbicse/distcache-gateway`; a Compose file runs both
([deployment guide](docs/guides/03-deployment.md#compose-with-the-gateway)).
Upgrading from 1.x? Read the [2.0.0 release notes](docs/release-notes.md): the
old image served anyone without a password.

Client examples in Go, Java, Python, Node, C#, Kotlin, Ruby, PHP and Rust, and framework examples for Spring Boot, ASP.NET Core, Rails, Laravel and a fullstack React/Go and htmx demo, are in [examples/](examples/README.md).

The [Quick Start on the wiki](https://github.com/rabbicse/distcache/wiki/Quick-Start) goes step by step, with Compose, config files and
settings for production. The [wiki](https://github.com/rabbicse/distcache/wiki) has all the documentation in one place.

### Install from a release

Each [GitHub release](https://github.com/rabbicse/distcache/releases) has, for
Linux, macOS and Windows on amd64 and arm64, a full archive
(`distcache-<version>-<os>-<arch>`: server, client, bench, sample config) and a
CLI-only archive (`distcache-cli-<version>-<os>-<arch>`) and the HTTP gateway
(`distcache-gateway-<version>-<os>-<arch>`), `.tar.gz` or `.zip` on Windows,
plus `SHA256SUMS`, a Homebrew formula, a Scoop manifest and Linux
packages.

**Install script (Linux, macOS).** Downloads the archive for this machine,
checks it against `SHA256SUMS` and installs to `/usr/local/bin`
(`--prefix DIR`, `--version X.Y.Z`, `--cli-only`; `--systemd` also sets up
and starts the service on Linux):

```sh
curl -fsSL https://raw.githubusercontent.com/rabbicse/distcache/master/scripts/install.sh | sh
```

**Debian, Ubuntu, Fedora, RHEL.** The `.deb` and `.rpm` packages (`distcache`,
or `distcache-cli` alone) set up a systemd service with its own user, a
config in `/etc/distcache` and a generated password, and leave it stopped:

```sh
curl -fsSLO https://github.com/rabbicse/distcache/releases/download/v2.1.0/distcache_2.1.0_amd64.deb
sudo apt install ./distcache_2.1.0_amd64.deb     # or: sudo dnf install ./distcache-2.1.0-1.x86_64.rpm
sudo systemctl enable --now distcache
```

**Homebrew (macOS, Linux).** Current Homebrew installs formulae only from a
tap; it refuses a formula URL or file. There is no `rabbicse/tap` yet, so for
now put the release's formula into a local tap:

```sh
VERSION=2.1.0
brew tap-new --no-git "$USER/local"
curl -fsSL -o "$(brew --repository "$USER/local")/Formula/distcache.rb" \
  "https://github.com/rabbicse/distcache/releases/download/v$VERSION/distcache.rb"
brew install "$USER/local/distcache"     # or distcache-cli.rb / distcache-cli for the client only
brew services start distcache            # listens on 127.0.0.1:7390
```

Once the tap exists, this becomes `brew install rabbicse/tap/distcache`.

**Windows.** `install.ps1` checks the zip against `SHA256SUMS`, installs to
`%LOCALAPPDATA%\Programs\distcache` and adds it to your `PATH` (`-Version`,
`-CliOnly`); Scoop installs from the release's manifest URL. The release
also carries winget manifests, which are not in winget-pkgs yet (install them
with `winget install --manifest`). The server does not run as a Windows
service yet: use Docker, or Task Scheduler as the deployment guide shows.

```powershell
irm https://raw.githubusercontent.com/rabbicse/distcache/master/scripts/install.ps1 | iex
scoop install https://github.com/rabbicse/distcache/releases/download/v2.1.0/distcache.json
scoop install https://github.com/rabbicse/distcache/releases/download/v2.1.0/distcache-cli.json   # client only
```

**CLI-only download.**

```sh
curl -fsSLO https://github.com/rabbicse/distcache/releases/download/v2.1.0/distcache-cli-2.1.0-linux-amd64.tar.gz
tar -xzf distcache-cli-2.1.0-linux-amd64.tar.gz
./distcache-cli-2.1.0-linux-amd64/distcache-cli -p 7390 PING
```

[The deployment guide](docs/guides/03-deployment.md#1-get-the-binaries) covers
each of these, checksums, and how a tap or bucket would be published. Only
the GitHub release and the ghcr.io images are published; nothing is in an
apt or yum repository, a Homebrew tap, a Scoop bucket, winget-pkgs or on
Docker Hub yet.

### distcache-cli

`make build` also writes `bin/distcache-cli`, a client that takes the same
options as `redis-cli` 8.4 and prints replies the same way. It needs nothing
else installed, runs on Windows, and is in the container image as
`/distcache-cli`:

```sh
./bin/distcache-cli SET name mehedi
./bin/distcache-cli                             # interactive, with help, hints and history
docker exec -it <container> /distcache-cli      # inside the image
```

Releases also ship it alone, as `distcache-cli-<version>-<os>-<arch>`
archives, a `distcache-cli` Homebrew formula and a Scoop manifest (see
"Install from a release" above). See [the distcache-cli guide](docs/guides/04-cli.md).

## Web console

The server also starts a web console, on port 7380 by default, separate
from the Redis port. Open <http://localhost:7380> on the same machine.

![DistCache web console demo](docs/assets/screenshots/demo.gif)

![Dashboard: operations per second, memory, clients, hit rate and per-shard activity](docs/assets/screenshots/dashboard.png)

![Keyspace: keys and memory by type, key prefixes and expiry](docs/assets/screenshots/keyspace.png)

![Sorted-set viewer: a bar for each member's score](docs/assets/screenshots/zset.png)

![Explore: ZINCRBY on a sorted set, shown before and after the run](docs/assets/screenshots/explore.png)

The [web console guide](docs/guides/02-web-console.md) has these and the
other pages (stream, geo map, operation explorer, command console,
pub/sub, server pages).

Keys can be edited from the key pages: each change shows its exact commands and runs only after you confirm.

The Server pages (slow log, clients, config, replication, monitor) follow the same rule. Slow log Reset, Kill on a client, and `CONFIG SET` or `CONFIG REWRITE` from the Config page each open a confirm panel first, and each confirmed action is logged as `web edit` without its arguments. The server also keeps passwords out of `SLOWLOG` and `MONITOR`, as Redis does.

![Slow log: the slowest commands, with duration and client](docs/assets/screenshots/server-slowlog.png)

![Clients: a sortable, filterable list with a Kill button per client](docs/assets/screenshots/server-clients.png)

- Without `requirepass`, the console answers only browsers on the same
  machine. With a password, everyone logs in with it.
- `--web-port 0` turns it off; `--web-port` and `--web-bind` move it.
- Pages: a live dashboard, a key browser with a chart for each type
  (sorted-set scores, stream timeline, geo map, hash value sizes), a
  keyspace overview (types, memory, prefixes, expiry), an operation
  explorer that shows what a command does to a small sample key before and
  after it runs, a command console with sample data, live pub/sub with a message-rate chart, and server pages (slow log, clients, config, replication, cluster, monitor).
- The Playground has 14 click-to-run tutorials for newcomers, and the main
  pages open with a line of beginner help.
- In cluster mode, the Cluster tab shows slot coverage, the nodes grouped by
  shard and which slot a key hashes to, and the dashboard gets a cluster tile.
- The Settings page changes the server while it runs: common settings grouped
  (memory and eviction, persistence, compression, slow log, clients, security,
  replication, cluster), each with a fitting control. Every change shows its
  `CONFIG SET` first and can be saved to the config file; settings that need
  a restart are shown read-only.
- The Docs menu has Getting started, connection code for 13 languages and
  frameworks, and short guides, all inside the console.
- Access rules, HTTPS and reverse-proxy setup are in [the web console guide](docs/guides/02-web-console.md).

## Performance

Measured on 2026-12-11 against Redis 8.4.8 on a 4-core, 8-thread Intel Core
i7-4790 running Ubuntu. The server and the load tool were pinned to separate
cores (two physical cores each). Every number is the median of three runs.

<p align="center"><img src="docs/assets/benchmark-throughput.svg" alt="Throughput chart: DistCache is above Redis in its default configuration on all six loads. Against Redis with 4 I/O threads it is above on pipelined SET and one-key ZADD, below on the other four" width="900"></p>

- **Against Redis as it ships**, DistCache is 1.3 to 1.9 times faster on
  each of the twelve loads in the first table.
- **Against Redis with `--io-threads 4`**, it depends on the load: of those
  twelve, DistCache is ahead on 5, level on 2 and behind on 5.
- **Lua scripts are much slower** than in Redis.
- **With 10,000 clients**, DistCache has the lowest latency of the three and
  uses the most memory.
- **One slow command** does not stall DistCache's other clients.

### One node

Thousands of operations per second.

| Load | Command | DistCache | Redis, default | Redis, 4 I/O threads |
|---|---|---:|---:|---:|
| 50 clients | `GET` | 229 | 154 | **262** |
| 50 clients | `SET` | 218 | 151 | **261** |
| 50 clients, pipeline 16 | `GET` | 1,659 | 1,049 | **1,666** |
| 50 clients, pipeline 16 | `SET` | **1,459** | 891 | 1,221 |
| 500 clients, pipeline 16 | `GET` | **1,617** | 956 | 1,505 |
| 500 clients, pipeline 16 | `SET` | **1,350** | 838 | 1,154 |
| Many keys, pipeline 16 | `HSET` | 1,036 | 810 | **1,182** |
| Many keys, pipeline 16 | `SADD` | **932** | 725 | 923 |
| Many keys, pipeline 16 | `ZADD` | **753** | 563 | 663 |
| One key, pipeline 16 | `SADD` | 1,082 | 810 | **1,192** |
| One key, pipeline 16 | `ZADD` | **413** | 278 | 309 |
| One key, no pipelining | `ZADD` | 210 | 112 | **221** |

With the append-only file on (`appendfsync everysec`, measured on an
earlier build the same day), DistCache is 1.25 to
1.83 times as fast as default Redis. Against 4 I/O threads it is 1.2 to 1.6
times faster on pipelined writes, except `SADD` to one key (0.95), and slower
on writes without pipelining (down to 0.71 times on `SET`).

### Other commands

DistCache's throughput divided by that of Redis with 4 I/O threads, 50
clients. Above 1.00, DistCache is faster.

| Command | No pipelining | Pipeline 16 |
|---|---:|---:|
| `PING` | 0.96 | 0.88 |
| `INCR` | 0.79 | 0.86 |
| `LPUSH` | 0.84 | 0.98 |
| `RPUSH` | 0.88 | 0.93 |
| `LPOP` | 0.98 | 1.29 |
| `RPOP` | 0.86 | 1.09 |
| `EXISTS` | 0.90 | 1.04 |
| `DEL` | 0.80 | 1.47 |
| `EXPIRE` | 0.87 | 1.11 |
| `MGET` | 0.75 | 1.04 |
| `MSET` | 0.75 | 0.90 |
| `HGET` | 0.92 | 0.98 |
| `HGETALL` | 0.94 | 0.97 |
| `LRANGE` | 0.95 | 1.00 |
| `SISMEMBER` | 0.95 | 0.97 |
| `SPOP` | 0.83 | 0.96 |
| `ZRANK` | 0.83 | 1.08 |
| `ZRANGE` | 0.94 | 0.97 |
| `XADD` | 0.88 | 0.72 |
| `EVAL` | 0.50 | 0.35 |

### Larger values

The same ratio for `GET` and `SET` with larger values.

| Value size | Command | No pipelining | Pipeline 16 |
|---|---|---:|---:|
| 1 KB | `GET` | 0.92 | 1.20 |
| 1 KB | `SET` | 0.81 | 0.92 |
| 16 KB | `GET` | 0.99 | 1.22 |
| 16 KB | `SET` | 0.92 | 1.12 |

### 10,000 clients

| | DistCache | Redis, default | Redis, 4 I/O threads |
|---|---:|---:|---:|
| `GET`, thousands per second | **179** | 88 | 173 |
| `SET`, thousands per second | 171 | 87 | **173** |
| `GET`, pipeline 16 | **1,457** | 824 | 1,203 |
| `SET`, pipeline 16 | **1,261** | 732 | 852 |
| `GET` p99 latency | **74 ms** | 162 ms | 126 ms |
| `SET` p99 latency | **75 ms** | 206 ms | 117 ms |
| `GET` p99, pipeline 16 | **150 ms** | 328 ms | 169 ms |
| `SET` p99, pipeline 16 | **165 ms** | 358 ms | 304 ms |
| Peak server memory | 378 MB | **106 MB** | 177 MB |

### One slow command

50 clients ran `SET`/`GET` while one more ran `SINTERCARD` over two sets of
500,000 members back to back.

| Server | `GET` ops/s | `GET` median latency | `SET` ops/s |
|---|---:|---:|---:|
| DistCache | **186,684** | **0.22 ms** | **31,031** |
| Redis 8.4.8 | 712 | 70 ms | 714 |

DistCache's writes slow down too, from about 205,000 per second, because
some of them wait for the shards the slow command is reading.

### Replicas and clusters

These were measured on 2026-12-10, on an earlier build. Redis is ahead in most of these, so check them if you plan to run more than
one node.

| Pipelined `SET` on the master, thousands per second | DistCache | Redis 8.4.8 |
|---|---:|---:|
| No replicas | **1,000** | 799 |
| 1 replica | **666** | 615 |
| 2 replicas | 421 | **500** |
| 4 replicas | 267 | **420** |

All nodes in that table share the same cores.

- **Replicas apply writes more slowly:** 883,000 `SET`s per second against
  Redis's 1,492,000. With replicas that discard what they receive, the
  DistCache master stays ahead of Redis (800,000 against 615,000 with four).
- **Reads from replicas:** with one or more replicas, Redis serves 1.3 to
  1.7 times more `GET`s across all the nodes.
- **One core per master:** when the master was limited to one physical core,
  Redis was ahead in every test.
- **Cluster against Redis Cluster** (measured 2026-12-11, medians of three
  runs): 3 primaries and 3 replicas each, all on the same four threads, driven
  by `redis-benchmark --cluster` from the other four. Redis Cluster is ahead
  on most loads. Without pipelining (50 clients), `GET` is level (200,000 per
  second each) and DistCache does 82 to 88% of Redis's `SET`, `INCR`, `LPUSH`
  and `HSET`. With 16-command pipelines DistCache does 56 to 90% of Redis's
  rate, except `HSET`, where it is level with 50 clients and 1.8 times
  faster with 200. After a primary was killed (`cluster-node-timeout 2000`),
  writes to its slots succeeded again after a median of 3.5 seconds on
  DistCache (6 runs, 3.2 to 5.0) and 4.1 seconds on Redis (3 runs, 3.0 to
  4.4).

[docs/benchmarks.md](docs/benchmarks.md#full-run-with-vector-search-2026-12-11-557dfe8)
has every number and the method. To measure on your own machine:

```sh
make bench                                          # DistCache vs redis-server on PATH
scripts/bench-compare.sh new=HEAD redis redis-io    # side by side, in Docker
scripts/bench-cluster.sh                            # replicas and Redis Cluster
scripts/bench-slow-command.sh                       # one slow command vs everyone else
```

## How it works

<p align="center"><img src="docs/diagrams/c4-component.svg" alt="Components inside the DistCache server" width="900"></p>

Each connection has its own goroutine. A command is parsed, checked as Redis
would check it (arity, auth, MULTI queueing, OOM, read-only replica), then
takes read or write locks on the shards of its keys, in ascending order so
two commands cannot deadlock. `MULTI`/`EXEC` and Lua scripts hold their
locks until they finish, so they stay atomic.

<p align="center"><img src="docs/diagrams/request-path.svg" alt="Sequence of one command from socket to reply" width="900"></p>

Every write produces an effect that goes into one ordered stream. That
stream feeds the append-only file, the replication backlog and the
replicas, so all three see writes in the same order.

<p align="center"><img src="docs/diagrams/write-path.svg" alt="Where a write goes: keyspace, AOF, backlog, replicas" width="900"></p>

`BGSAVE` cuts a point-in-time snapshot while writers continue: a writer
copies a key's old value before changing it, and the background save reads
that copy.

<p align="center"><img src="docs/diagrams/bgsave.svg" alt="Copy-on-write BGSAVE" width="820"></p>

More diagrams (C4 containers, replication, key lifecycle, core types,
repository layout) are in [docs/diagrams](docs/diagrams/README.md), and the
full design is in [docs/architecture.md](docs/architecture.md).

## Features

| Area | Status |
|---|---|
| Strings, lists, hashes (with field TTL), sets, sorted sets, streams, bitmaps, HyperLogLog, geo | Implemented (all 259 core commands) |
| RESP2 and RESP3, pipelining, pub/sub, sharded pub/sub, MULTI/EXEC/WATCH, blocking commands | Implemented |
| Lua scripting (EVAL, EVALSHA, SCRIPT) and FUNCTIONs on a built-in Lua 5.1 interpreter | Implemented |
| TTL, eviction (LRU, LFU, random, TTL), keyspace notifications | Implemented |
| Persistence: snapshots (SAVE/BGSAVE) and AOF | Implemented, own format (not RDB) |
| Replication with partial resync, WAIT, WAITAOF | Implemented |
| Protected mode, protected configs, `enable-debug-command`, limits before `AUTH` | Implemented, with Redis's defaults |
| ACL users (commands, keys, channels, selectors, `ACL LOG`, aclfile) | Implemented |
| Client-side caching (`CLIENT TRACKING`), `MIGRATE` between DistCache servers | Implemented |
| LATENCY, MODULE | Partial: fixed replies |
| Release archives (Linux, macOS, Windows), container image, Compose, Kubernetes, systemd | Implemented; Windows is a preview |
| Web console (dashboard, Playground tutorials, key browser with editing, keyspace, explorer, command console, pub/sub, live settings, docs and connection code, server pages (slow log, clients, config, replication, cluster, monitor)) | Implemented, on port 7380 by default |
| Automatic AOF rewrite, `min-replicas-to-write` | Planned |
| Vector sets (`VADD`, `VSIM` and the other `V*` commands): in-memory similarity search | Implemented |
| Probabilistic types: Bloom and cuckoo filters, count-min sketch, top-k, t-digest | Implemented |
| Redis 8 module types JSON, Query Engine and time series | Planned |
| [Protobuf port](docs/guides/06-protobuf.md) (raw commands or typed requests) and [compressed snapshots](docs/guides/03-deployment.md#compressed-snapshots) | Implemented, optional, off by default |
| [Cluster mode](docs/guides/07-cluster.md) (Redis Cluster protocol, replicas per shard, automatic failover, resharding) | Implemented |
| [Value compression](docs/guides/08-compression.md) of large strings (LZ4, DEFLATE) | Implemented, optional, off by default |
| [HTTP gateway](docs/guides/09-gateway.md) for browsers and mobile apps (JSON API, bearer tokens confined to a key prefix, Server-Sent Events) | Implemented: HTTP/3 (QUIC), HTTP/2 and HTTP/1.1 on one port |
| TLS, Prometheus metrics | Planned |

Details: [docs/features.md](docs/features.md) · all commands:
[docs/commands.md](docs/commands.md).

## Compatibility

DistCache implements all 259 of Redis 8.4's core commands and 65 of the
154 module commands (vector sets and the probabilistic types). Replies are compared with a real Redis 8.4 in
differential tests; intentional differences are listed in
[src/internal/testutil/differential.go](src/internal/testutil/differential.go).
The snapshot format (DCSNAP) is not RDB, so RDB files and `DUMP` payloads
do not move between DistCache and Redis, DistCache replicates only with
DistCache, and a cluster is all DistCache nodes (Redis Cluster clients and
`redis-cli --cluster` work with it). See [docs/redis-compatibility.md](docs/redis-compatibility.md).

## Configuration and security

Configuration uses redis.conf syntax and redis-server-style flags:

```sh
./bin/distcache-server /path/to/distcache.conf --maxmemory 2gb --appendonly yes
```

[deploy/distcache.conf](deploy/distcache.conf) is a commented sample.
Defaults: port 7390, snapshot `dump.dcs`, AOF `appendonly.aof`, 256 shards
(`--shards`, a power of two). `CONFIG GET`, `CONFIG SET` and
`CONFIG REWRITE` work while the server runs. redis.conf directives that
DistCache does not support are accepted and ignored.

Three options are off by default:

```sh
# Store large string values compressed (LZ4 by default, or DEFLATE).
# Clients still read the original bytes; only memory use changes.
./bin/distcache-server --value-compression yes --value-compression-min-size 4kb

# Compress snapshots, the AOF rewrite preamble and replica full syncs.
# Smaller files, slower saves and loads.
./bin/distcache-server --rdbcompression yes

# Also listen for protobuf clients. The normal Redis port is unchanged.
# For programs that already speak protobuf; it is not faster.
./bin/distcache-server --protobuf-port 6390
```

Value compression can also be chosen per key pattern
(`value-compression-keys`), per connection (`CLIENT COMPRESSION ON|OFF`) or
per write (`SET ... COMPRESS|NOCOMPRESS`); see [the compression guide](docs/guides/08-compression.md).
Protobuf clients send either raw commands or typed requests (`Get`, `Set`,
`Del`, `MGet`, `MSet`, `Incr`, `Expire`, `Exists`), with Go, Java and Python
examples; see [the protobuf guide](docs/guides/06-protobuf.md). For
snapshots see [compressed snapshots](docs/guides/03-deployment.md#compressed-snapshots);
a `redis.conf` that already says `rdbcompression yes` turns snapshot
compression on.

As in Redis:

- With `protected-mode yes` and no `requirepass`, only loopback and Unix
  socket clients are accepted. The Docker image passes
  `--protected-mode no`; with no password it generates one (see
  `docker logs`). `allow-no-auth yes` turns that off.
- `dir`, `dbfilename` and `appendfilename` cannot be changed with
  `CONFIG SET` unless the server was started with
  `enable-protected-configs yes` (or `local`).
- `DEBUG` is refused unless the server was started with
  `enable-debug-command yes` (or `local`).

Beyond Redis: `requirepass-file`, `masterauth-file`, `DISTCACHE_PASSWORD_FILE`
and Docker or Kubernetes secrets keep passwords off the command line, and
`client-output-buffer-limit` is enforced. See
[the security guide](docs/guides/05-security.md), the
[threat model](docs/threat-model.md) and [SECURITY.md](SECURITY.md).

## Deployment

Release archives for Linux, macOS and Windows come from `make dist`.
Docker, Compose, Kubernetes (kustomize) and systemd files are in
[deploy/](deploy/); [the deployment guide](docs/guides/03-deployment.md)
walks through each.

<p align="center"><img src="docs/diagrams/deployment.svg" alt="DistCache on Kubernetes with replicas" width="900"></p>

## Testing

| Suite | Command | What it covers |
|---|---|---|
| Unit | `make test-unit` | Packages on their own: protocol, storage, data structures, Lua, config |
| Integration | `make test-integration` | An in-process server over TCP, command family by command family, compared with real Redis |
| Functional | `make test-functional` | User scenarios: caching, sessions, queues, leaderboards, rate limits, locks, restarts, replicas |
| End-to-end | `make test-e2e` | The real binary through go-redis: persistence, replication, crash recovery, signals |
| Load | `make test-load` | Sustained concurrent load, checking that no write is lost and latency stays bounded |

`make test` runs unit, integration and functional tests with `-race`;
`make test-all` adds end-to-end. Differential tests start `redis-server` if
it is on `PATH` (set `DISTCACHE_SKIP_REDIS=1` to skip them). See
[docs/testing.md](docs/testing.md).

## Project layout

```
src/cmd/          distcache-server, distcache-cli, distcache-bench, vectorbench, gencommands (writes docs/commands.md), democapture (records the console demo)
src/internal/     server, storage, ds, resp, lua, config, logger, web, cli, term, testutil
src/test/         functional/, e2e/ (own Go module), load/ (build tag "load")
gateway/          distcache-gateway, the HTTP/3 JSON gateway (own Go module)
examples/         client and framework examples (one project per folder)
deploy/           distcache.conf, docker/, kubernetes/, systemd/
scripts/          release, benchmarks, diagrams
bench/results/    raw benchmark output
docs/             architecture, diagrams, features, commands, compatibility, benchmarks, testing, guides
```

## Documentation

| Read this | For |
|---|---|
| [docs/getting-started/README.md](docs/getting-started/README.md) | From nothing to a running server and a first client, per language and framework |
| [docs/why-distcache.md](docs/why-distcache.md) | When to choose DistCache over Redis, and when not to |
| [docs/architecture.md](docs/architecture.md) | How it works, end to end |
| [docs/diagrams](docs/diagrams/README.md) | C4, sequence, data-flow and state diagrams |
| [docs/features.md](docs/features.md) | Everything the server does, with its status |
| [docs/commands.md](docs/commands.md) | All 324 commands |
| [docs/redis-compatibility.md](docs/redis-compatibility.md) | What differs from Redis 8.4 and what is missing |
| [docs/benchmarks.md](docs/benchmarks.md) | Measured performance against Redis 8.4 |
| [docs/testing.md](docs/testing.md) | The six test suites and how to run them |
| [docs/guides/02-web-console.md](docs/guides/02-web-console.md) | The web console: access rules, TLS, reverse proxy, page tour, including the operation explorer |
| [docs/guides/03-deployment.md](docs/guides/03-deployment.md) | Installing on Linux, macOS, Windows, Docker and Kubernetes |
| [docs/guides/05-security.md](docs/guides/05-security.md) | Passwords, secrets, the generated password, output limits and a hardening checklist |
| [docs/guides/06-protobuf.md](docs/guides/06-protobuf.md) | The protobuf port: raw commands and typed requests, with Go, Java and Python examples |
| [docs/guides/07-cluster.md](docs/guides/07-cluster.md) | Cluster mode: settings, building a cluster, failover, resharding, Docker Compose |
| [docs/guides/08-compression.md](docs/guides/08-compression.md) | Value compression: the four layers, the algorithms, memory accounting |
| [docs/threat-model.md](docs/threat-model.md) | Who the server defends against, and the audit findings |
| [docs/release-notes.md](docs/release-notes.md) | What changed in each release, and what to do on upgrade (2.0.0: action needed) |
| [docs/guides/04-cli.md](docs/guides/04-cli.md) | The `distcache-cli` command-line client |
| [docs/guides/09-gateway.md](docs/guides/09-gateway.md) | `distcache-gateway`: HTTPS JSON API for browsers and mobile apps, tokens, security model, examples, HTTP/3 vs HTTP/2 benchmark |
| [docs/guides/01-manual-testing.md](docs/guides/01-manual-testing.md) | Trying each feature by hand |
| [docs/code-review-2026-11-23.md](docs/code-review-2026-11-23.md) | The latest full code review and its open items |

## Roadmap

Seven sub-projects, described in [the roadmap spec](docs/superpowers/specs/2026-11-04-distcache-roadmap-and-test-harness-design.md):

1. Test harness, baseline and README (done)
2. Single-node throughput (first round done; next: the AOF's global mutex and allocations in the protocol reader)
3. Redis Cluster-compatible cluster mode (done: slots, redirects, replicas, automatic failover, resharding, console Cluster tab)
4. Hardening: protected mode, protected configs, the DEBUG gate and ACL users are done; automatic AOF rewrite and TLS are planned
5. Client examples (written) and an HTTP gateway for browsers and mobile apps (done: HTTP/3, HTTP/2 and HTTP/1.1, scoped tokens, Server-Sent Events)
6. Numbered technical guides (1 to 9 written: manual testing, web console, deployment, CLI, security, protobuf, cluster, compression, gateway)
7. Built-in web console (htmx, embedded in the server binary): dashboard, key browser, keyspace, command console, pub/sub, operation explorer, key editing, server pages, the Monitor page, the Cluster tab, the Playground, live Settings and the Docs menu done; console guide and demo recording done; later project (public demo mode) next

## Credits

- [Redis](https://github.com/redis/redis): the reference for behaviour and protocol.
- https://www.youtube.com/watch?v=sRXIRikME14&t=178s: inspiration and background.
- Diagrams generated with [archify](https://github.com/tt-a1i/archify).

## License

Apache License 2.0, see [LICENSE](LICENSE) and [NOTICE](NOTICE).
