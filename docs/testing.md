# Testing

DistCache has six test suites. They differ in how much of the system each
one runs and how long it takes.

| Suite | Where | What runs | Command |
|---|---|---|---|
| Unit | `_test.go` files beside the code in `src/internal/{config,logger,resp,storage,ds,lua,web/edit,web/srvview,web/monitor,term,pbwire,compress}` and `src/cmd` | One package, no server | `make test-unit` |
| Integration | `src/internal/server`, `src/internal/testutil`, `src/internal/cli`, `src/internal/web` | An in-process server on a random port, driven over TCP, one command family at a time; the web console's handlers against a live data session; `distcache-cli` against such a server, and its reply formatting against `redis-cli` 8.4.8 goldens | `make test-integration` |
| Functional | `src/test/functional` | User scenarios against an in-process server: cache, sessions, queues, leaderboards, rate limits, locks, WATCH, pub/sub, streams, geo, restart, replica | `make test-functional` |
| End-to-end | `src/test/e2e` (its own Go module) | The built `distcache-server` binary and in-process nodes, driven by the go-redis client: Redis compatibility, persistence, replication, crash recovery, config files, signals | `make test-e2e` |
| Smoke | `src/test/smoke` (build tag `smoke`) | One short pass over a running server, a local build or a container: RESP, the web console, login, a key page, one confirmed edit, the Server pages and a one-second Monitor | `make test-smoke` |
| Load | `src/test/load` (build tag `load`) | Sustained concurrent workloads, checking invariants and reporting throughput and latency | `make test-load` |

`make test` runs `go test -race ./...` at the repository root. That covers
unit, integration and functional. It skips e2e, which is a separate module,
and load and smoke, which need their build tags. `make test-all` adds e2e and
smoke. CI runs `make test`, `make test-e2e` and a short load run on Linux, and
`make test` and `make test-e2e` on macOS. The Linux package job also runs the
smoke suite against the container image.

The HTTP gateway ([guide 9](guides/09-gateway.md)) is a module of its own in
`gateway/` with its own tests: `make test-gateway` (`cd gateway && go test
-race ./...`). They cover the RESP client against a fake server (cluster
redirects included), tokens and rate limits, the API over HTTP/2 + TLS
(including attempts to escape a token's key prefix), the listeners with a
dev certificate (HTTP/3 over QUIC, HTTP/2 and HTTP/1.1 on one port), and, in `gateway/test`, the gateway in front of real
`distcache-server` processes built from the repository: one node with ACL
users and a three-primary cluster with live slot moves.

To run one test:

```sh
go test ./src/internal/lua -run TestLuaBasics -v
go test ./src/test/functional -run TestLeaderboard -v
cd src/test/e2e && go test -run TestSignalShutdown -v ./...
```

## Fuzz tests

Seven fuzz targets feed malformed bytes to the code that reads untrusted input:
`FuzzDecodeValue` and `FuzzDecode` (`src/internal/storage`: `RESTORE` payloads
and snapshots), `FuzzLoadAOF` and `FuzzReplicaSync` (`src/internal/server`),
and `FuzzReadValue`, `FuzzReadCommand` and
`FuzzReadCommand_BufferedMatchesStreamed` (`src/internal/resp`). Each must
return an error or succeed, never panic; the last also checks that a stream
parses the same fully buffered as byte by byte. `make fuzz` runs each for
`FUZZTIME` (set it, for example `make fuzz FUZZTIME=10m`). CI runs them in a
`fuzz` job. Plain `go test` runs only their seed inputs.

## Writing tests

**Integration tests** use [src/internal/testutil](../src/internal/testutil/client.go):

- `testutil.StartServer(t, mutate)` boots a server on 127.0.0.1 with a
  temporary data directory and DEBUG enabled. `mutate` can change the config
  first.
- `testutil.StartRedis(t)` returns a real Redis to compare replies with. It
  uses `REDIS_SERVER_ADDR` if set (CI provides a `redis:8.4` service; tests
  using it must not call `t.Parallel`), otherwise starts `redis-server` from
  `PATH`. The test is skipped if neither is available, or if
  `DISTCACHE_SKIP_REDIS` is set.
- `DISTCACHE_TEST_NET_MODE=epoll` (or `goroutine`) sets `net-mode` on every
  server `StartServer` and `StartServerOpts` start, before `mutate` runs, so
  a test can still override it. Use it to run the integration and
  functional suites on Linux's event loops, for example
  `DISTCACHE_TEST_NET_MODE=epoll go test ./src/internal/server ./src/test/functional`.
  Elsewhere `epoll` falls back to goroutines.
- `Render` and `DoS` turn replies into strings so the two servers can be
  compared directly.

A test that needs a client that does not look local, or DEBUG turned off,
must set that up itself.

**Functional tests** describe what a user does, not what a command returns.
Each one sets up a scenario through ordinary commands and checks an outcome
a user cares about: a rate limiter never lets more requests through than
its limit, a lock passes to the next holder when its TTL ends, a key that
expired while the server was down stays gone after restart.

**End-to-end tests** start the real binary when the process matters, for
example config files, signals and crash recovery. `startProcConf` in
`src/test/e2e/resilience_test.go` builds `./src/cmd/distcache-server` once and
runs it with a config file and flags. The e2e suite passes
`--enable-debug-command local`. `src/test/e2e/cli_test.go` builds
`./src/cmd/distcache-cli` the same way and runs it against a started node.

**Server pages in the web console** have a scenario in each of the suites:

- Functional `TestConsoleServer_OnCallFindsSlowCommand`: with the slow log
  threshold set to 0 through the Config page, a `SORT` of 10,000 elements shows
  on the Slow log page with the app's address, a client blocked in `BLPOP`
  shows on the Clients page, killing it makes the `BLPOP` fail, and a Monitor
  shows the app's `SET user:1` with the value masked as `…`.
- E2E `TestWebServer_MonitorShowsGoRedis` (the binary with a password and the
  console over its self-signed TLS: go-redis's `SET` shows masked, and a
  two-second run ends with `time limit reached`),
  `TestWebServer_ClientKillReconnects` (a killed go-redis client reconnects and
  gets a new id) and `TestWebServer_ReplicationBothSides` (a master and a
  replica process each name the other on their Replication page).
- Load `TestLoad_MonitorUnderLoad` (at most 50 line frames in any whole second,
  RSS growth under 64 MiB, the run ends with `time limit reached`, a new Start
  works afterwards) and `TestLoad_ClientsPageWith1000Connections` (50 fetches of
  the Clients page with 1,000 idle connections within `LOAD_P99_MAX`, and a live
  update within 5 s). Both need the in-process server and skip when `LOAD_ADDR`
  is set; the second raises the file descriptor limit and skips when it cannot
  reach about 2,300.
- Smoke subtests `server-pages` and `monitor`.

**Known divergences.** `TestKnownDivergences` in
`src/internal/lua/semantics_test.go` records places where the Lua
interpreter differs from Lua 5.1, as skipped subtests. When you fix one,
remove the skip so the test guards the fix.

## Smoke tests

`src/test/smoke` has one test, `TestSmoke`, that runs eight steps in order and
stops at the first failure: `resp` (PING, SET, GET, DEL), `console-up`,
`login`, `key-page`, `edit` (a hash field changed through `/key/form`,
`/key/edit` and `/key/confirm`), `server-pages` (the five Server pages answer
200), `monitor` (a one-second run streams and ends with `event: stopped`) and
`cleanup`. The whole run must take under
30 seconds. Its keys all start with `smoke:` and are deleted afterwards.

```sh
make test-smoke    # builds and starts a local server
SMOKE_ADDR=127.0.0.1:17390 SMOKE_WEB_URL=https://127.0.0.1:17380 \
  SMOKE_PASSWORD=smokepw SMOKE_INSECURE_TLS=1 make test-smoke
```

| Variable | Meaning |
|---|---|
| `SMOKE_ADDR` | `host:port` of a running server. Unset: the test builds `distcache-server` and starts it on free ports with DEBUG off |
| `SMOKE_WEB_URL` | console base URL, for example `https://127.0.0.1:7380` |
| `SMOKE_PASSWORD` | the `requirepass` value, used for `AUTH` and the console login |
| `SMOKE_INSECURE_TLS` | `1` accepts the self-signed certificate the console serves on a non-loopback bind |

## Example tests

`scripts/examples-test.sh` runs every client example in `examples/`: the
language tours, the protobuf-port programs, and the framework apps with their
own test suites. Each runs in its language's Docker image against a DistCache
container of its own, built from the checkout. By default the server has a
random password, which the example reads from `DISTCACHE_PASSWORD`. With
`NOPW=1`, neither side uses a password. `scripts/examples-fullstack-test.sh`
starts `examples/fullstack` with docker compose. It runs `e2e/e2e.mjs` against
both apps and the Go tests of `backend-go` and `go-htmx`. Both scripts need
Linux with Docker, and both run in CI in the Examples workflow.

```sh
make test-examples                      # all of them, four at a time
make test-examples EXAMPLES="go rails"  # some (scripts/examples-test.sh list)
NOPW=1 make test-examples
make test-fullstack                     # KEEP=1 leaves the stack running
```

The scripts copy the examples to `$OUT/src` before building them, so build
output stays out of the checkout. `$OUT` is a new temporary directory unless
it is set. The logs go to `$OUT/<name>.log`. Package caches live in Docker
volumes named `distcache-ex-*`.

## Load tests

Every file in `src/test/load` has the `load` build tag, so ordinary test runs
skip them. Each scenario runs for a fixed time and checks that the server
stays correct (no errors, exact counters) and responsive:

| Scenario | Load |
|---|---|
| `TestMixedReadWrite` | GET/SET mix over many keys |
| `TestHotKey` | every client on one key |
| `TestPipelined` | pipelined batches (`LOAD_PIPELINE` deep) |
| `TestLargeValues` | 100 KiB strings |
| `TestConnectionChurn` | connect, one command, close |
| `TestPubSubFanOut` | one publisher, many subscribers |
| `TestReliableQueue` | LPUSH producers, BRPOP consumers; every id consumed exactly once |
| `TestTransactions` | WATCH/MULTI/EXEC transfers between accounts, with retries |
| `TestEvictionUnderPressure` | writes over `maxmemory` with `allkeys-lru` (in-process only) |

```sh
make test-load                                    # in-process server, 5 s per scenario
make test-load LOAD_DURATION=2s LOAD_CLIENTS=20   # what CI runs
LOAD_ADDR=10.0.0.5:7390 make test-load            # against a running server
```

| Variable | Default | Meaning |
|---|---|---|
| `LOAD_ADDR` | unset | `host:port` of a running server (DistCache or Redis). Unset: each scenario boots an in-process server |
| `LOAD_PASSWORD` | unset | sent with `AUTH` on every connection |
| `LOAD_DURATION` | `5s` | load phase of each scenario |
| `LOAD_CLIENTS` | `50` | concurrent connections |
| `LOAD_PIPELINE` | `16` | pipeline depth in `TestPipelined` |
| `LOAD_P99_MAX` | unset | fail a scenario whose p99 latency is above this, e.g. `50ms` |
| `LOAD_REPORT` | unset | write a JSON array of results (ops/s, errors, p50/p95/p99/max) to this path |

In-process, the load generator shares the CPU with the server, so the
numbers understate the server. For real figures, point `LOAD_ADDR` at a
server on its own machine or CPUs. Against a shared server, each scenario
uses a random key prefix, deletes its keys afterwards, and never sends
FLUSHALL, FLUSHDB, CONFIG SET, SHUTDOWN or DEBUG.

Load tests check behaviour under load. To compare throughput between
builds, or against Redis, use the benchmarks in
[benchmarks.md](benchmarks.md) (`make bench`, `scripts/bench-compare.sh`,
`make microbench`).

## Coverage

```sh
make cover    # writes coverage.out and coverage.html
```
