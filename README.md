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
  <sub><b><a href="https://youtu.be/jmfr4aAhiWw">▶ 7.5-minute tour</a></b>: every core at work, benchmarks, the web console, vector search, cluster mode and the gateway.
  <b><a href="https://youtu.be/IoF1t57-K7w">▶ Full 12-minute tour</a></b>: adds the CLI, data types, scripting, pub/sub, persistence and deployment.</sub>
</p>

<p align="center">
  <a href="#get-started-in-60-seconds">Get started</a> ·
  <a href="#build-an-app-on-it">Build an app</a> ·
  <a href="#vector-search-for-ai">Vector search</a> ·
  <a href="#performance">Performance</a> ·
  <a href="docs/guides/10-benchmarking.md">Run the benchmarks</a> ·
  <a href="#features">Features</a> ·
  <a href="#documentation">Docs</a> ·
  <a href="https://github.com/rabbicse/distcache/wiki">Wiki</a>
</p>

## Why DistCache

Redis runs every command on one main thread (its `io-threads` only
parallelise network I/O). DistCache gives each connection its own goroutine,
splits the data into 256 shards with a lock each, and lets Go's scheduler
spread the work over every CPU core. Commands on different shards run in
parallel, and one slow command does not make every other client wait. It also
does vector search for AI apps with Redis 8's vector-set commands. It answers
Redis 8.4 commands with Redis 8.4 replies (all 259 core commands, plus vector
sets and the probabilistic types, checked against a real Redis 8.4 in
differential tests), so `redis-cli`, go-redis, Jedis, redis-py, ioredis and
the other Redis clients connect as they would to Redis. The server is one Go
binary with no dependencies; the Lua 5.1 interpreter is built in.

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
  threads ([method and every run](docs/benchmarks.md#vector-search)). On
  real data (GloVe-100, 1.18 million vectors), DistCache ran 2,665 searches/s
  against 1,944 for Redis at the same recall (0.85), but its container used
  1.44 GiB against 1.0 GiB ([GloVe run](docs/benchmarks.md#real-data-glove-100-2026-12-16)).

## Get started in 60 seconds

DistCache listens on port **7390** (not Redis's 6379, so both can run on one
machine) and serves its web console on port **7380**.

**Docker**

```sh
docker run -d --name distcache -p 127.0.0.1:7390:7390 -v distcache-data:/data ghcr.io/rabbicse/distcache:latest
docker logs distcache                     # copy the generated password (shown once)
docker exec -it distcache /distcache-cli  # then: AUTH <password>
```

The image makes its own password at first start and saves it in
`/data/distcache.password`. The [deployment guide](docs/guides/03-deployment.md#6-docker)
shows how to choose your own, and the
[web console guide](docs/guides/02-web-console.md#5-docker) how to open the
console, which stays inside the container by default.

**Release binary** (Linux, macOS; Windows is a preview): download
`distcache-<version>-<os>-<arch>.tar.gz` from the
[latest release](https://github.com/rabbicse/distcache/releases/latest), then

```sh
tar -xzf distcache-<version>-<os>-<arch>.tar.gz && cd distcache-<version>-<os>-<arch>
mkdir -p /tmp/distcache-data && ./distcache-server --dir /tmp/distcache-data
```

**Install script** (Linux, macOS; `scripts/install.ps1` on Windows): checks
the archive against `SHA256SUMS` and installs it to `/usr/local/bin`.

```sh
curl -fsSL https://raw.githubusercontent.com/rabbicse/distcache/master/scripts/install.sh | sh
```

Releases also carry `.deb` and `.rpm` packages with a systemd service, a
Homebrew formula, a Scoop manifest and a CLI-only archive; the
[deployment guide](docs/guides/03-deployment.md#1-get-the-binaries) covers each.

**From source** (Go 1.27 or newer): clone the repository and run `make build`,
which writes `bin/distcache-server`, `bin/distcache-cli` and
`bin/distcache-bench`; without `make`, run `go run ./src/cmd/distcache-server`.

In a second terminal, use `distcache-cli` (same options and output as
`redis-cli` 8.4) or `redis-cli -p 7390`:

```text
$ ./distcache-cli
127.0.0.1:7390> SET greeting "hello"
OK
127.0.0.1:7390> GET greeting
"hello"
```

Then open the web console at <http://localhost:7380>. With no password the
server accepts only clients and browsers on the same machine (protected mode).
The [getting-started guide](docs/getting-started/README.md) goes step by step,
with passwords, a page per language and framework, and common problems.
**Upgrading?** 2.0.0 and earlier used port 6379; pass `--port 6379` to keep
it, and read the [release notes](docs/release-notes.md) first.

## Build an app on it

| Your code runs on | How it reaches DistCache | Start from |
|---|---|---|
| A server (any language) | Any Redis client over RESP, port 7390 | [Client and framework examples](examples/README.md) for Go, Python, Node, Java, Kotlin, C#, PHP, Ruby, Rust, Spring Boot, ASP.NET Core, Laravel and Rails |
| A browser | Your own backend, or [`distcache-gateway`](docs/guides/09-gateway.md): JSON or protobuf over HTTPS, many operations in one `/v1/batch` request, live updates as Server-Sent Events | [Full-stack web app](examples/fullstack/README.md) (React + Go API, and Go + htmx), [browser client](examples/gateway/browser/README.md) |
| A phone | The same gateway, with HTTP/3 over QUIC when the network allows | [iOS (Swift)](examples/gateway/ios/README.md), [Android (Kotlin)](examples/gateway/android/README.md) |

Browsers and phones never connect to the RESP port: the gateway gives each
user a token that reaches only that user's key prefix and a fixed set of
operations (no raw commands), with rate limits. The guide
[Connecting web, Android and iOS apps](docs/guides/11-app-integration.md)
covers issuing tokens, batches, protobuf, HTTP/3 and a production checklist.
To send typed requests to a server over the optional protobuf port, see the
[protobuf examples](examples/protobuf/README.md) (nine languages).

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

- **Against Redis as it ships**, DistCache is 1.3 to 1.9 times faster on
  each of the twelve `GET`, `SET` and collection-write loads measured.
- **Against Redis with `--io-threads 4`**, it depends on the load: of those
  twelve, DistCache is ahead on 5, level on 2 and behind on 5.
- **Lua scripts are much slower** than in Redis, and **with several nodes
  Redis is often ahead**.

Every number, the method, the append-only-file runs, replicas, clusters and
one slow command against everyone else are in
[docs/benchmarks.md](docs/benchmarks.md#full-run-with-vector-search-2026-12-11-557dfe8).
To run every benchmark yourself (one node, the race scripts, vector search
on GloVe-100 and on the GPU, memory per key and a cluster on two machines),
follow [guide 10: running the benchmarks](docs/guides/10-benchmarking.md).

## Features

| Area | What you get |
|---|---|
| Data types | Strings, lists, hashes (with field TTL), sets, sorted sets, streams, bitmaps, HyperLogLog, geo |
| AI and probabilistic | Vector sets; Bloom and cuckoo filters, count-min sketch, top-k, t-digest |
| Protocol | RESP2 and RESP3, pipelining, pub/sub, `MULTI`/`EXEC`/`WATCH`, blocking commands, client-side caching |
| Scripting | `EVAL` and Redis 7 functions on a built-in Lua 5.1 interpreter |
| Durability | Copy-on-write snapshots without `fork`, append-only file, replication with partial resync |
| Scale out | [Cluster mode](docs/guides/07-cluster.md) that Redis Cluster clients understand, with automatic failover |
| Security | Protected mode, generated passwords, ACL users ([security guide](docs/guides/05-security.md)) |
| Tools | [Web console](docs/guides/02-web-console.md), [`distcache-cli`](docs/guides/04-cli.md), [HTTP gateway](docs/guides/09-gateway.md) for browsers and mobile apps, [protobuf port](docs/guides/06-protobuf.md) |

324 commands in all. The snapshot format is not RDB, and DistCache replicates
only with DistCache. Full list: [features](docs/features.md) ·
[Redis compatibility](docs/redis-compatibility.md) · [all commands](docs/commands.md).

<p align="center"><img src="docs/assets/screenshots/dashboard.png" alt="The web console's dashboard under load: 145,000 ops/s, 10 µs mean latency, a 90.9% hit rate and a 256-shard activity map with every shard busy and the shards that waited on a lock outlined" width="900"></p>
<p align="center"><sub>The built-in <a href="docs/guides/02-web-console.md">web console</a> under a SET, GET and HSET load: every one of the 256 shards is busy, and the one hash key every client writes shows up as the hot shard.</sub></p>

## Documentation

All of `docs/` is also on the [wiki](https://github.com/rabbicse/distcache/wiki),
generated from this repository with `make wiki`.

| Read this | For |
|---|---|
| [Getting started](docs/getting-started/README.md) | From nothing to a running server and a first client, per language and framework |
| [Examples](examples/README.md) | Runnable client, framework, fullstack, gateway and protobuf projects |
| [Why DistCache](docs/why-distcache.md) | When to choose DistCache over Redis, and when not to |
| [Configuration](docs/configuration.md) | Config files, defaults and security defaults |
| [Deployment](docs/guides/03-deployment.md), [security](docs/guides/05-security.md), [cluster](docs/guides/07-cluster.md) | Running it in production |
| [Architecture](docs/architecture.md) and [diagrams](docs/diagrams/README.md) | How it works, end to end |
| [Features](docs/features.md), [commands](docs/commands.md), [Redis compatibility](docs/redis-compatibility.md) | What the server does, all 324 commands, and what differs from Redis 8.4 |
| [Benchmarks](docs/benchmarks.md) | Measured performance against Redis 8.4 |
| [Testing](docs/testing.md), [project layout](docs/project-layout.md), [roadmap](docs/roadmap.md) | For contributors |
| [Release notes](docs/release-notes.md) | What changed in each release, and what to do on upgrade |
| [Threat model](docs/threat-model.md) | Who the server defends against, and the audit findings |

Numbered guides: [1 manual testing](docs/guides/01-manual-testing.md) ·
[2 web console](docs/guides/02-web-console.md) · [3 deployment](docs/guides/03-deployment.md) ·
[4 distcache-cli](docs/guides/04-cli.md) · [5 security](docs/guides/05-security.md) ·
[6 protobuf](docs/guides/06-protobuf.md) · [7 cluster](docs/guides/07-cluster.md) ·
[8 compression](docs/guides/08-compression.md) · [9 gateway](docs/guides/09-gateway.md) ·
[10 benchmarking](docs/guides/10-benchmarking.md) · [11 app integration](docs/guides/11-app-integration.md) ·
[12 GPU vector search](docs/guides/12-gpu.md)

## Contributing and security

Issues and pull requests are welcome. Run `make test` and `make lint` before
sending a change, and `make docs-commands` if you change the command table.
Report vulnerabilities privately as described in [SECURITY.md](SECURITY.md).
Credits are in [docs/project-layout.md](docs/project-layout.md#credits).

## License

Apache License 2.0, see [LICENSE](LICENSE) and [NOTICE](NOTICE).
