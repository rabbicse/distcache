<p align="center"><img src="docs/assets/logo.svg" alt="DistCache" width="320"></p>

<p align="center">
  <b>A multi-threaded, Redis-compatible in-memory server, built in Go.</b><br>
  Commands run on every CPU core at once, not one at a time on a single thread.<br>
  Any Redis client works unchanged.
</p>

<p align="center">
  <a href="https://github.com/rabbicse/distcache/actions/workflows/ci.yml"><img src="https://img.shields.io/github/actions/workflow/status/rabbicse/distcache/ci.yml?branch=master&label=CI" alt="CI"></a>
  <a href="https://github.com/rabbicse/distcache/releases/latest"><img src="https://img.shields.io/github/v/release/rabbicse/distcache?label=release" alt="Latest release"></a>
  <img src="https://img.shields.io/github/go-mod/go-version/rabbicse/distcache?logo=go" alt="Go version">
  <img src="https://img.shields.io/badge/Redis-8.4%20compatible-DC382D?logo=redis&logoColor=white" alt="Redis 8.4 compatible">
  <a href="#vector-search-for-ai"><img src="https://img.shields.io/badge/AI-vector%20search-8B5CF6" alt="AI: vector search"></a>
  <a href="LICENSE"><img src="https://img.shields.io/github/license/rabbicse/distcache" alt="License"></a>
</p>

<p align="center">
  <b>AI-ready: built-in vector search.</b> Redis 8's vector sets (<code>VADD</code>, <code>VSIM</code>)
  for RAG, semantic search, recommendations and agent memory.<br>
  <b>12,441 searches/s</b> against 6,621 for Redis 8.4.8 on the same machine
  (100,000 vectors × 384 dims, top 10, 50 clients). <a href="#vector-search-for-ai">How to use it</a>
</p>

<p align="center">
  <a href="https://youtu.be/jmfr4aAhiWw"><img src="docs/assets/video/distcache-tour-preview.gif" alt="Animated preview of the DistCache tour: one thread versus every core, benchmarks against Redis, the web console's dashboard, keys, console and settings, vector search speed and cluster mode." width="720"></a>
  <br>
  <sub><b><a href="https://youtu.be/jmfr4aAhiWw">▶ Watch the 7.5-minute tour on YouTube</a></b> (narrated, with captions): why every core matters, Redis compatibility, benchmarks on one desktop, a walk through the web console (dashboard, keys, explore, console, server pages, settings, connect, cluster), vector search for AI, value compression, cluster mode with automatic failover, the HTTP gateway, and getting started in three commands.</sub>
  <br>
  <sub>Want everything? <b><a href="https://youtu.be/IoF1t57-K7w">▶ Watch the full 12-minute tour</a></b>: the same walk-through plus the Playground and CLI, data types, geo, Bloom filters, transactions, Lua scripting, pub/sub, persistence, replicas and deployment.</sub>
</p>

<p align="center">
  <a href="#get-started-in-60-seconds">Get started</a> ·
  <a href="#how-it-works">How it works</a> ·
  <a href="#performance">Performance</a> ·
  <a href="#examples-and-guides">Examples</a> ·
  <a href="#features">Features</a> ·
  <a href="#documentation">Docs</a>
</p>

## Why DistCache

- **Every core, not one thread.** Redis runs every command on one main
  thread (its `io-threads` only parallelise network I/O). In DistCache each
  connection gets its own goroutine, the data is split into 256 shards with a
  lock each, and Go's scheduler spreads the work over every CPU core.
  Commands on different shards run in parallel, and one slow command does not
  make every other client wait.
- **Drop-in Redis.** It answers Redis 8.4 commands with Redis 8.4 replies:
  all 259 core commands, plus vector sets and the probabilistic types.
  `redis-cli`, go-redis, Jedis, redis-py, ioredis and the other Redis clients
  connect as they would to Redis. Replies are checked against a real
  Redis 8.4 in differential tests.
- **Vector search for AI apps.** Redis 8's vector-set commands store
  embeddings and find the nearest ones, for retrieval (RAG), semantic search,
  recommendations, agent memory or finding duplicates.
- **Batteries included, no dependencies.** A live web console, a cluster mode
  that Redis Cluster clients understand, an HTTP gateway for browsers and
  mobile apps, snapshots, an append-only file and replication. The server is
  one Go binary with no dependencies; the Lua 5.1 interpreter is built in.

When Redis is still the better choice, and how to try DistCache in its place:
[docs/why-distcache.md](docs/why-distcache.md).

## Vector search for AI

Store an embedding per item, then ask for the nearest ones. The commands are
Redis 8's vector sets, so any Redis client sends them as plain commands, and
searches on different keys run on different cores at the same time.

```
VADD docs VALUES 3 0.12 0.80 0.31 doc:1 SETATTR '{"lang":"en","year":2026}'
VADD docs VALUES 3 0.10 0.75 0.40 doc:2 SETATTR '{"lang":"de","year":2025}'
VSIM docs VALUES 3 0.11 0.79 0.33 COUNT 5 WITHSCORES FILTER '.lang == "en"'
1) "doc:1"
2) "0.9995766878128052"
```

DistCache and Redis 8.4.8 give the same replies to these three lines.

- **Use it for** retrieval for RAG, semantic search and caching, recommendations,
  agent memory and finding near-duplicates.
- **What is there:** HNSW indexes with cosine similarity, `Q8`, `BIN` or full
  precision, `REDUCE` (random projection), JSON attributes with `FILTER`
  expressions, and the other `V*` commands (`VREM`, `VEMB`, `VLINKS`, `VINFO`,
  `VCARD`, `VDIM`, `VISMEMBER`, `VRANGE`, `VRANDMEMBER`, `VGETATTR`,
  `VSETATTR`).
- **Speed:** with 100,000 vectors of 384 dims, 50 clients ran 12,441 top-10
  searches/s on DistCache, 6,621 on Redis 8.4.8 and 4,886 on Redis with 4 I/O
  threads ([method and every run](docs/benchmarks.md#vector-search)).

## Get started in 60 seconds

DistCache listens on port **7390** (not Redis's 6379, so both can run on one
machine) and serves its web console on port **7380**. Pick one way to run it.

**Docker**

```sh
docker run -d --name distcache -p 127.0.0.1:7390:7390 -v distcache-data:/data ghcr.io/rabbicse/distcache:latest
docker logs distcache                     # copy the generated password (shown once)
docker exec -it distcache /distcache-cli  # then: AUTH <password>
```

A container cannot tell your machine from a stranger, so the image runs with
protected mode off and makes its own password at first start. It saves it in
`/data/distcache.password`. To choose your own, mount it as
`/run/secrets/distcache_password`. The image has no shell, so the client runs
directly. The console stays inside the container by default; the
[web console guide](docs/guides/02-web-console.md#5-docker) shows how to open it.

**Release binary** (Linux, macOS; Windows is a preview)

Download the archive for your system from the
[latest release](https://github.com/rabbicse/distcache/releases/latest).
Archives are named `distcache-<version>-<os>-<arch>.tar.gz` (`.zip` for
Windows), for `linux`, `darwin` and `windows` on `amd64` or `arm64`. Each
holds `distcache-server`, `distcache-cli`, `distcache-bench` and a sample
`distcache.conf`.

```sh
tar -xzf distcache-<version>-<os>-<arch>.tar.gz
cd distcache-<version>-<os>-<arch>
mkdir -p /tmp/distcache-data
./distcache-server --dir /tmp/distcache-data
```

**From source** (Go 1.27 or newer)

```sh
git clone https://github.com/rabbicse/distcache && cd distcache
make build                                 # writes bin/distcache-server, bin/distcache-cli, bin/distcache-bench
mkdir -p /tmp/distcache-data
./bin/distcache-server --dir /tmp/distcache-data
```

Without `make`: `go run ./src/cmd/distcache-server`.

### First commands

In a second terminal, use `distcache-cli` (it takes the same options as
`redis-cli` 8.4 and prints replies the same way; `./distcache-cli` from a
release archive) or `redis-cli -p 7390`:

```text
$ ./bin/distcache-cli
127.0.0.1:7390> SET greeting "hello"
OK
127.0.0.1:7390> GET greeting
"hello"
127.0.0.1:7390> ZADD leaderboard 120 ann 95 bob
(integer) 2
127.0.0.1:7390> ZREVRANGE leaderboard 0 -1 WITHSCORES
1) "ann"
2) "120"
3) "bob"
4) "95"
127.0.0.1:7390> VADD docs VALUES 3 0.9 0.1 0.0 reset-password
(integer) 1
127.0.0.1:7390> VADD docs VALUES 3 0.1 0.9 0.2 shipping-times
(integer) 1
127.0.0.1:7390> VSIM docs VALUES 3 0.85 0.2 0.0 COUNT 1
1) "reset-password"
```

Then open the web console at <http://localhost:7380>. A binary started with
no password accepts only clients and browsers on the same machine (protected
mode), so there is no login. Set a password with `--requirepass-file` to
serve other machines.

The [getting-started guide](docs/getting-started/README.md) goes step by step
with the exact output of each step, passwords and common problems. The console's
**Playground** (<http://localhost:7380/playground>) has 14 click-to-run
tutorials, from first steps to vector search.

**Upgrading?** From 2.1.0 the default port is 7390; 2.0.0 and earlier used
6379. Pass `--port 6379` (or set `port 6379`) to keep the old port. Coming
from 1.x, read the [release notes](docs/release-notes.md) first: since 2.0.0 a
server reachable from other hosts without a password generates one or refuses
remote clients.

## How it works

Each connection has its own goroutine. A command is parsed, checked as Redis
would check it (arity, auth, `MULTI` queueing, OOM, read-only replica), then
takes read or write locks on only the shards its keys live on, in ascending
order so two commands cannot deadlock. Commands on other shards run at the
same time on other cores, and reads run in parallel even on the same shard.
Writes to one hot key still take turns, and `MULTI`/`EXEC` and Lua scripts
hold their locks until they finish, so they stay atomic. Every write then goes
into one ordered stream that feeds the append-only file, the replication
backlog and the replicas.

```mermaid
flowchart LR
    C1[Client] --> G1[goroutine]
    C2[Client] --> G2[goroutine]
    C3[Client] --> G3[goroutine]
    G1 --> D[Parse and check<br/>arity, auth, MULTI, OOM]
    G2 --> D
    G3 --> D
    D --> L{Lock only the<br/>shards of the keys}
    L --> S0[(shard 0)]
    L --> S1[(shard 1)]
    L --> SN[(... shard 255)]
    S0 & S1 & SN --> P[Ordered write stream]
    P --> AOF[Append-only file]
    P --> R[Replication backlog<br/>and replicas]
```

`BGSAVE` takes a copy-on-write snapshot while writers continue, without
`fork`. With `net-mode epoll` (Linux; the default is `goroutine`), event
loops serve TCP clients instead and hand a client to its own goroutine before
anything that could wait. The full design, with C4, sequence and data-flow diagrams, is
in [docs/architecture.md](docs/architecture.md) and
[docs/diagrams](docs/diagrams/README.md).

## Performance

Measured on 2026-12-11 against Redis 8.4.8 on a 4-core, 8-thread Intel Core
i7-4790 running Ubuntu, persistence off. The server and the load tool were
pinned to separate cores (two physical cores each). Every number is the
median of three runs.

<p align="center"><img src="docs/assets/benchmark-throughput.svg" alt="Throughput chart: DistCache is above Redis in its default configuration on all six loads. Against Redis with 4 I/O threads it is above on pipelined SET and one-key ZADD, below on the other four" width="900"></p>

| Measurement | DistCache | Redis, default | Redis, 4 I/O threads |
|---|---:|---:|---:|
| `GET`, 50 clients, thousands/s | 229 | 154 | **262** |
| `SET`, 50 clients, thousands/s | 218 | 151 | **261** |
| `SET`, 50 clients, pipeline 16, thousands/s | **1,459** | 891 | 1,221 |
| `GET`, 500 clients, pipeline 16, thousands/s | **1,617** | 956 | 1,505 |
| `GET` p99 latency, 10,000 clients | **74 ms** | 162 ms | 126 ms |
| Peak server memory, 10,000 clients | 378 MB | **106 MB** | 177 MB |
| Vector searches/s, 50 clients (100,000 × 384 dims, top 10) | **12,441** | 6,621 | 4,886 |
| Vectors loaded/s (`VADD ... CAS`, 8 clients) | **3,492** | 2,295 | 1,866 |

What that means:

- **Against Redis as it ships**, DistCache is 1.3 to 1.9 times faster on
  each of the twelve `GET`, `SET` and collection-write loads measured.
- **Against Redis with `--io-threads 4`**, it depends on the load: of those
  twelve, DistCache is ahead on 5, level on 2 and behind on 5.
- **Lua scripts are much slower** than in Redis: `EVAL` runs at 0.50 of
  Redis with 4 I/O threads without pipelining and 0.35 with pipeline 16.
- **With 10,000 clients**, DistCache has the lowest latency of the three and
  uses the most memory.
- **One slow command does not stall everyone.** While one client ran a long
  `SINTERCARD` in a loop (2026-12-10), Redis 8.4.8 served 712 `GET`s per
  second to 50 other clients; DistCache served 186,684.
- **With several nodes Redis is often ahead.** With two or more replicas,
  and against Redis Cluster on most loads, Redis does more.

Every number, the method, the append-only-file runs, replicas and clusters
are in [docs/benchmarks.md](docs/benchmarks.md#full-run-with-vector-search-2026-12-11-557dfe8).
To measure on your own machine:

```sh
make bench                                          # DistCache vs redis-server on PATH
scripts/bench-compare.sh new=HEAD redis redis-io    # side by side, in Docker
scripts/bench-cluster.sh                            # replicas and Redis Cluster
scripts/bench-slow-command.sh                       # one slow command vs everyone else
go run ./src/cmd/vectorbench -addr 127.0.0.1:7390 -n 100000 -dim 384
```

## Examples and guides

| You want to | Start here |
|---|---|
| Connect from a language: Go, Python, Node.js, Java, Kotlin, C#, PHP, Ruby, Rust | [docs/getting-started](docs/getting-started/README.md) (one page each) and [examples/](examples/README.md) |
| Use it in a framework: Spring Boot, ASP.NET Core, Laravel, Rails | [Spring Boot](docs/getting-started/spring-boot.md), [ASP.NET Core](docs/getting-started/aspnet-core.md), [Laravel](docs/getting-started/laravel.md), [Rails](docs/getting-started/rails.md) |
| See a full web app: live leaderboard and chat, as React + Go and as Go + htmx | [examples/fullstack](examples/fullstack/README.md), [guide](docs/getting-started/fullstack.md) |
| Call it from a browser, iOS or Android app | [examples/gateway](examples/gateway/README.md) (browser, iOS Swift package, Android) |
| Send typed requests over protobuf (Go, Java, Python) | [examples/protobuf](examples/protobuf/README.md) |
| Try each feature by hand | [docs/guides/01-manual-testing.md](docs/guides/01-manual-testing.md) |

Each getting-started page is checked step by step against a real server. The
web console's **Connect** page has copy-paste connection code for 13 languages
and frameworks, filled in with your server's address. The
[wiki](https://github.com/rabbicse/distcache/wiki) has the documentation in
one place, including a [Quick Start](https://github.com/rabbicse/distcache/wiki/Quick-Start)
with Compose, config files and production settings.

## Features

| Area | What you get |
|---|---|
| Data types | Strings, lists, hashes (with field TTL), sets, sorted sets, streams, bitmaps, HyperLogLog, geo |
| AI and probabilistic | Vector sets (`VADD`, `VSIM` and the other `V*` commands, with attribute filters); Bloom and cuckoo filters, count-min sketch, top-k, t-digest |
| Protocol | RESP2 and RESP3, pipelining, pub/sub and sharded pub/sub, `MULTI`/`EXEC`/`WATCH`, blocking commands, client-side caching (`CLIENT TRACKING`) |
| Scripting | `EVAL`, `EVALSHA`, `SCRIPT` and Redis 7 functions on a built-in Lua 5.1 interpreter |
| Keys and memory | TTL, eviction (LRU, LFU, random, TTL), keyspace notifications, optional [value compression](docs/guides/08-compression.md) (LZ4, DEFLATE) |
| Durability | Copy-on-write snapshots (`SAVE`/`BGSAVE`, own DCSNAP format, not RDB), append-only file, optional [compressed snapshots](docs/guides/03-deployment.md#compressed-snapshots) |
| Scale out | Replication with partial resync, `WAIT`, `WAITAOF`; [cluster mode](docs/guides/07-cluster.md) with the Redis Cluster protocol, replicas per shard, automatic failover and resharding; `MIGRATE` between DistCache servers |
| Security | Protected mode, protected configs, `enable-debug-command`, limits before `AUTH`, ACL users (commands, keys, channels, selectors, `ACL LOG`, aclfile) |
| Tools | [Web console](docs/guides/02-web-console.md), [`distcache-cli`](docs/guides/04-cli.md), [HTTP gateway](docs/guides/09-gateway.md), optional [protobuf port](docs/guides/06-protobuf.md) |
| Partial | `LATENCY` and `MODULE` (fixed replies); Windows release archives (preview) |
| Planned | Automatic AOF rewrite, `min-replicas-to-write`, TLS, Prometheus metrics, the Redis 8 JSON, Query Engine and time series modules |

DistCache implements all 259 of Redis 8.4's core commands and 65 of the 154
module commands, 324 in all. `COPY` also duplicates vector sets and Bloom
filters, which Redis refuses to do. The snapshot format is not RDB, so RDB
files and `DUMP` payloads do not move between DistCache and Redis, DistCache
replicates only with DistCache, and a cluster is all DistCache nodes. Intentional
differences are listed in
[src/internal/testutil/differential.go](src/internal/testutil/differential.go).
Details: [features](docs/features.md) · [Redis compatibility](docs/redis-compatibility.md) ·
[all commands](docs/commands.md).

## Web console

The server starts a web console on port 7380, separate from the Redis port:
a live dashboard with a per-shard heat map, the Playground tutorials, a key
browser with a chart for each type and confirm-before-run editing, a keyspace
overview, an operation explorer that shows what a command does to a sample
key, a command console, live pub/sub, server pages (slow log, clients,
config, replication, cluster, monitor), live Settings and a Docs menu.

![DistCache web console demo](docs/assets/screenshots/demo.gif)

Without `requirepass` it answers only browsers on the same machine; with a
password everyone logs in with it. `--web-port 0` turns it off. Every page,
access rules, HTTPS and reverse proxies:
[the web console guide](docs/guides/02-web-console.md).

## Cluster mode

Cluster mode spreads the keys over several primaries, each with replicas. To
clients it is Redis Cluster: 16384 hash slots, `{hash tags}`, `MOVED` and
`ASK` redirects and the same `CLUSTER` replies, so `redis-cli -c`,
`redis-cli --cluster`, go-redis `ClusterClient`, redis-py `RedisCluster`,
Jedis, Lettuce and ioredis work unchanged. When a primary dies, a replica
takes over: on the test machine (3 primaries, 3 replicas,
`cluster-node-timeout 2000`; the default is 15000), writes to the dead
primary's slots succeeded again after about 3 seconds, and moving slots while
clients wrote lost none of 2,613 acknowledged writes. Read
[the cluster guide](docs/guides/07-cluster.md), or start six nodes with
[deploy/docker/cluster/compose.yaml](deploy/docker/cluster/compose.yaml).

## HTTP gateway for browsers and mobile apps

Browsers cannot open a Redis connection, and a mobile app should not hold the
cache's password. `distcache-gateway` puts a small JSON API over HTTPS in
front of DistCache (read, write, count, publish, subscribe with Server-Sent
Events). Each user's bearer token reaches only their own key prefix and a
fixed set of operations, never a raw command. HTTP/3 (QUIC), HTTP/2 and
HTTP/1.1 share one port. It works with one node or a cluster, and lives in
its own Go module, [gateway/](gateway), with one outside dependency (quic-go,
for HTTP/3), so the server stays dependency-free. See
[the gateway guide](docs/guides/09-gateway.md).

## Configuration and security

Configuration uses redis.conf syntax and redis-server-style flags, and
`CONFIG GET`, `CONFIG SET` and `CONFIG REWRITE` work while the server runs:

```sh
./bin/distcache-server /path/to/distcache.conf --maxmemory 2gb --appendonly yes
```

[deploy/distcache.conf](deploy/distcache.conf) is a commented sample.
Defaults: port 7390, web console 7380, snapshot `dump.dcs`, AOF
`appendonly.aof`, 256 shards (`--shards`, a power of two). redis.conf
directives that DistCache does not support are accepted and ignored.

Security defaults follow Redis:

- With `protected-mode yes` and no `requirepass`, only loopback and Unix
  socket clients are accepted.
- A server with no password that is reachable from other hosts with
  protected mode off (as in the Docker image) generates a password, saves it
  in `<dir>/distcache.password` and prints it once. `allow-no-auth yes` turns
  that off.
- `dir`, `dbfilename` and `appendfilename` cannot be changed with
  `CONFIG SET` unless the server was started with
  `enable-protected-configs yes` (or `local`).
- `DEBUG` is refused unless the server was started with
  `enable-debug-command yes` (or `local`).

Beyond Redis, `requirepass-file`, `masterauth-file`, `DISTCACHE_PASSWORD_FILE`
and Docker or Kubernetes secrets keep passwords off the command line, and
`client-output-buffer-limit` is enforced. See
[the security guide](docs/guides/05-security.md) and the
[threat model](docs/threat-model.md).

## Deployment

Release archives for Linux, macOS and Windows come from `make dist`; the
container image is `ghcr.io/rabbicse/distcache`. Docker, Compose,
Kubernetes (kustomize) and systemd files are in [deploy/](deploy/), and
[the deployment guide](docs/guides/03-deployment.md) walks through each.

## Testing

Six suites: unit, integration (an in-process server compared with a real
Redis), functional scenarios, end-to-end with the real binary, smoke and
load. `make test` runs unit, integration and functional tests with `-race`;
`make test-all` adds end-to-end and smoke, and the gateway has its own
(`make test-gateway`). Differential tests start `redis-server` if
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
| [Getting started](docs/getting-started/README.md) | From nothing to a running server and a first client, per language and framework |
| [Why DistCache](docs/why-distcache.md) | When to choose DistCache over Redis, and when not to |
| [Architecture](docs/architecture.md) and [diagrams](docs/diagrams/README.md) | How it works, end to end |
| [Features](docs/features.md), [commands](docs/commands.md), [Redis compatibility](docs/redis-compatibility.md) | What the server does, all 324 commands, and what differs from Redis 8.4 |
| [Benchmarks](docs/benchmarks.md) | Measured performance against Redis 8.4 |
| [Testing](docs/testing.md) | The six test suites and how to run them |
| [Release notes](docs/release-notes.md) | What changed in each release, and what to do on upgrade |
| [Threat model](docs/threat-model.md) | Who the server defends against, and the audit findings |
| [Code review 2026-11-23](docs/code-review-2026-11-23.md) | The latest full code review and its open items |

Numbered guides:
[1 manual testing](docs/guides/01-manual-testing.md) ·
[2 web console](docs/guides/02-web-console.md) ·
[3 deployment](docs/guides/03-deployment.md) ·
[4 distcache-cli](docs/guides/04-cli.md) ·
[5 security](docs/guides/05-security.md) ·
[6 protobuf](docs/guides/06-protobuf.md) ·
[7 cluster](docs/guides/07-cluster.md) ·
[8 compression](docs/guides/08-compression.md) ·
[9 gateway](docs/guides/09-gateway.md) ·
[10 benchmarking](docs/guides/10-benchmarking.md)

## Roadmap

Seven sub-projects, described in
[the roadmap spec](docs/superpowers/specs/2026-11-04-distcache-roadmap-and-test-harness-design.md):

1. Test harness, baseline and README: done.
2. Single-node throughput: first round done; next, the AOF's global mutex and allocations in the protocol reader.
3. Redis Cluster-compatible cluster mode: done (slots, redirects, replicas, automatic failover, resharding, console Cluster tab).
4. Hardening: protected mode, protected configs, the DEBUG gate and ACL users done; automatic AOF rewrite and TLS planned.
5. Client examples (written) and the HTTP gateway (done: HTTP/3, HTTP/2 and HTTP/1.1, scoped tokens, Server-Sent Events).
6. Numbered technical guides: 1 to 9 written.
7. Built-in web console (htmx, embedded in the server binary): dashboard, key browser, keyspace, command console, pub/sub, operation explorer, key editing, server pages, Monitor, Cluster tab, Playground, live Settings, Docs menu, console guide and demo recording done; public demo mode next.

## Contributing and security

Issues and pull requests are welcome. Run `make test` and `make lint` before
sending a change, and `make docs-commands` if you change the command table.
Report vulnerabilities privately as described in [SECURITY.md](SECURITY.md).

## Credits

- [Redis](https://github.com/redis/redis): the reference for behaviour and protocol.
- https://www.youtube.com/watch?v=sRXIRikME14&t=178s: inspiration and background.
- Diagrams generated with [archify](https://github.com/tt-a1i/archify).

## License

Apache License 2.0, see [LICENSE](LICENSE) and [NOTICE](NOTICE).
