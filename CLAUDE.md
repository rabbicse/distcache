# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## What this is

DistCache is a Redis-compatible (targets Redis 8.4 command semantics and replies) in-memory server written in Go 1.27 for Linux and macOS (Windows deferred), with **no external dependencies** (stdlib only — including its own Lua 5.1 interpreter). The main difference from Redis is that commands execute concurrently across a sharded keyspace instead of on a single thread.

## Commands

```sh
go build ./...                                   # build everything
go vet ./...
go test ./...                                    # unit + integration + functional
make build | test | test-unit | test-integration | test-functional | test-e2e | test-smoke | test-load | test-all | lint | cover | bench | microbench | docker | docker-multiarch
make dist            # release archives for linux/darwin/windows × amd64/arm64 in dist/ (scripts/release.sh)
make docs-commands   # regenerate docs/commands.md from the command table; CI fails if it is stale
go test ./src/internal/lua -run TestLuaBasics -v     # single test
go run ./src/cmd/distcache-server --port 6380 --appendonly yes
go run ./src/cmd/distcache-server /path/to/distcache.conf --maxmemory 2gb
go run ./src/cmd/distcache-cli -p 6380                # redis-cli compatible client (interactive without a command)
```

All Go code lives under `src/`: binaries (`distcache-server`, `distcache-cli`, `distcache-bench`, and the `gencommands` doc generator) in `src/cmd/`, all core code in `src/internal/`, test suites in `src/test/` (see Tests below), the built-in web console in `src/internal/web` (htmx, embedded, includes an operation explorer at `/explore` and confirm-before-run key editing (`edit_*.go`, `src/internal/web/edit`) and a Server section at `/server` (slow log, clients, config, replication, monitor: `server_*.go`, parsing in `src/internal/web/srvview`, MONITOR line masking and filters in `src/internal/web/monitor`); started by the server on `--web-port`, default 7380, `0` turns it off, so use `--web-port 0` when starting several servers on one host; without `requirepass` it answers only same-machine browsers). `distcache-cli` (a redis-cli 8.4 clone; [docs/guides/04-cli.md](docs/guides/04-cli.md)) lives in `src/internal/cli` (options, connection, reply formatters checked against redis-cli goldens in `testdata/`, interactive mode, help/hints, tools) and `src/internal/term` (raw terminal mode per OS and a pure state-machine line editor); `src/cmd/distcache-cli` only wires them up. Outside `src/`: `gateway/` is `distcache-gateway`, an HTTPS JSON API for browsers and mobile apps in its own Go module (`github.com/rabbicse/distcache/gateway`; its one dependency is quic-go for HTTP/3, so the root module stays stdlib-only; [docs/guides/09-gateway.md](docs/guides/09-gateway.md)): `cmd/distcache-gateway`, `cmd/gateway-bench`, and `internal/{upstream (own RESP client, cluster-aware),auth (token file, rate limit, tickets),api,pbcodec (hand-written protobuf bodies for proto/gateway.proto),transport (TLS, HTTP/3 in http3.go),config,gateway,fakeresp}`. Client examples in `examples/<lang>` (each its own project), packaging in `deploy/` (`distcache.conf`, `docker/`, `kubernetes/`, `systemd/`), scripts in `scripts/`, docs in `docs/`. The module root stays at the repository root, so import paths are `github.com/rabbicse/distcache/src/internal/...`; Go's `internal` rule means only code under `src/` may import those packages. Configuration is redis.conf-style files and redis-server-style `--name value` args (plus legacy `-listenAddr host:port`), parsed in [src/internal/config/config.go](src/internal/config/config.go). Default port 7390, snapshot file `dump.dcs`, AOF `appendonly.aof`.

Security defaults follow Redis: `protected-mode yes` (no password → loopback clients only), `enable-protected-configs no` (CONFIG SET cannot change `dir`/`dbfilename`), `enable-debug-command no`. `testutil.StartServerOpts` turns DEBUG on for tests and binds 127.0.0.1; the e2e suite passes `--enable-debug-command local`. A new test that needs a remote-looking client, or DEBUG off, must set that itself.

Credentials come from `requirepass-file`/`masterauth-file` (read by `src/internal/secretfile`), the environment (`DISTCACHE_PASSWORD`, `DISTCACHE_PASSWORD_FILE`, `DISTCACHE_MASTERAUTH`, `DISTCACHE_MASTERAUTH_FILE`, `DISTCACHE_ALLOW_NO_AUTH`; `DISTCACHE_USERNAME` other than `default` is a startup error) or `/run/secrets/distcache_password`; precedence is default < config file < environment < arguments. A server with no password that is reachable from other hosts with protected mode off generates one (`<dir>/distcache.password`, 0600) unless `allow-no-auth yes`. So a test that starts a server on a non-loopback bind with protected mode off must bind 127.0.0.1 or set `allow-no-auth`, or it gets a generated password. Never log a secret that came from the environment, a file or generation. Docs: [docs/guides/05-security.md](docs/guides/05-security.md), [docs/threat-model.md](docs/threat-model.md), [SECURITY.md](SECURITY.md); fuzz targets run with `make fuzz`.

## Tests

**Run tests, benchmarks and fuzzing on the Linux test host (.50), never on the Mac.** On the Mac only build and vet. This applies to subagents too; one without access to the host reports which tests need running.

Six suites; [docs/testing.md](docs/testing.md) has the details.
- **Unit**: `_test.go` beside the code in `src/internal/{config,logger,resp,storage,ds,lua,web/edit,web/srvview,web/monitor,term}` and `src/cmd` (`make test-unit`).
- **Integration**: `src/internal/server` and `src/internal/testutil`, an in-process server over TCP per command family, plus `src/internal/web` (the console's handlers against a live data session) and `src/internal/cli` (distcache-cli against an in-process server, and its redis-cli reply goldens) (`make test-integration`). Use [src/internal/testutil](src/internal/testutil/client.go): `StartServer(t, mutate)` boots a server on a random port with a temp dir; `StartRedis(t)` gives a real Redis (`REDIS_SERVER_ADDR`, else `redis-server` on PATH unless `DISTCACHE_SKIP_REDIS` is set) for side-by-side reply comparison via `Render`/`DoS`. Tests using `REDIS_SERVER_ADDR` must not be parallel.
- **Functional**: `src/test/functional`, user scenarios (cache, session, queue, leaderboard, rate limit, lock, WATCH, pub/sub, streams, durability, replica) (`make test-functional`).
- **E2E**: `src/test/e2e` is a separate Go module (it depends on go-redis; the server stays stdlib-only), so `go test ./...` at the root skips it — run `make test-e2e`. Process-level tests build `./src/cmd/distcache-server` and run it via `startProc`/`startProcConf`.
- **Smoke**: `src/test/smoke`, every file tagged `//go:build smoke`; `make test-smoke` runs one short pass (RESP, console, login, one edit) against a local build, or against a running server or container with `SMOKE_ADDR`, `SMOKE_WEB_URL`, `SMOKE_PASSWORD`, `SMOKE_INSECURE_TLS`. CI runs it against the container image.
- **Gateway**: `gateway/` is a separate module, so `go test ./...` at the root skips it — run `make test-gateway`. Unit and API tests use `internal/fakeresp`; `gateway/test` builds `./src/cmd/distcache-server` and runs the gateway against one node (ACL users) and a three-primary cluster (MOVED/ASK).
- **Examples**: `make test-examples` (`scripts/examples-test.sh`) runs each client example in `examples/` in its language's Docker image against its own DistCache container, with and without a password (`NOPW=1`). `make test-fullstack` brings up `examples/fullstack` with docker compose and runs its e2e and Go tests. CI runs both in `.github/workflows/examples.yml`. Examples read `DISTCACHE_ADDR`, `DISTCACHE_PB_ADDR` and `DISTCACHE_PASSWORD`.
- **Load**: `src/test/load`, every file tagged `//go:build load`; `make test-load`, tuned with `LOAD_ADDR`, `LOAD_DURATION`, `LOAD_CLIENTS`, `LOAD_PIPELINE`, `LOAD_P99_MAX`, `LOAD_REPORT`. Scenarios assert invariants (no errors, exact counts), not throughput; throughput comparisons go through `scripts/bench-compare.sh` ([docs/benchmarks.md](docs/benchmarks.md)).

`TestKnownDivergences` in `src/internal/lua/semantics_test.go` lists known Lua 5.1 divergences as skipped subtests; remove the skip when fixing one.

## Architecture

**Request path:** `serveClient` ([client.go](src/internal/server/client.go), one goroutine per connection) → RESP parsing ([src/internal/resp](src/internal/resp/)) → `processCommand` ([dispatch.go](src/internal/server/dispatch.go)) does Redis's pre-exec checks (arity, auth, MULTI queueing, pubsub context, LOADING/BUSY/READONLY/OOM/MISCONF via `preExecRejection`) → `call` acquires locks and runs the handler → `runHandler` does post-processing (propagation, WATCH invalidation, blocked-client wakeups, keyspace notifications). With `net-mode epoll` (Linux, default `goroutine`) TCP clients are instead served by `threads` event loops ([netloop_linux.go](src/internal/server/netloop_linux.go), raw non-blocking sockets in `loopConn`, `resp.Reader.TryReadCommand`) that call the same `serveCommand`; before any request that could wait (`loopHandOff` in netloop_policy_linux.go: blocking commands, WAIT, pub/sub, MONITOR, replication, scripts, DEBUG, pauses, a paced AUTH) or input the non-blocking parser refuses, or when the socket cannot take the output, the client is handed to a goroutine (`serveClientFrom`) for good. A new command that can wait must be added to `loopHandOff`.

**Command table:** every command is registered in [commands.go](src/internal/server/commands.go) as a `commandSpec` (name, arity, flag string, first/last/step key positions, group, handler, optional `KeysFunc`). Handlers live in `cmd_<family>.go` and take a `*Ctx`. The flags drive behavior in the dispatcher, so getting them right matters:
- `write` / `readonly` decide write vs read shard locks and propagation; `denyoom` triggers eviction checks.
- Key positions (or a custom `KeysFunc`) determine **which shards get locked** — a wrong key spec means unlocked access to data.
- `global` = handler walks the keyspace and locks shards itself (KEYS, SCAN…); `lockall` = needs every shard lock and runs inside the snapshot barrier (FLUSHALL, SWAPDB, EVAL…).
- `txctl`, `noprop`, `no_multi`, `allow_busy`, `no_auth`, etc. mirror Redis flags.

**Sharded keyspace** ([src/internal/storage/keyspace.go](src/internal/storage/keyspace.go)): N shards (power of two, `--shards`, default 256), each with its own RWMutex and per-DB maps. Multi-key commands lock shards in ascending index order to avoid deadlock. All `storage.DB` methods assume the caller already holds the right shard locks. MULTI/EXEC and Lua scripts hold locks for their whole duration to stay atomic. Values are `[]byte` or the structures in [src/internal/ds](src/internal/ds/) (list, hash, set, zset, stream, plus HLL/geo/glob helpers). Memory is accounted per entry (`Entry.Mem`) for maxmemory/eviction (LRU/LFU/random/TTL policies).

**Handlers signal side effects through `Ctx`:** increment `ctx.dirty` when data changes (this is what triggers propagation, WATCH touch, wakeups, notifications); set `ctx.prop`/`propSet` to propagate something other than the literal args (e.g. relative expiry → absolute); set `ctx.blocked`/`blockKeys` for blocking commands — `call` then registers a waiter, releases locks, waits, and re-runs the handler.

**Propagation** ([propagate.go](src/internal/server/propagate.go)): write effects are serialized into a single ordered RESP stream feeding the AOF, the replication backlog and replicas. `flushUnit` must be called while still holding shard locks so per-key ordering is preserved. Lazily/actively expired keys propagate as `DEL`.

**Persistence** ([persistence.go](src/internal/server/persistence.go), [storage/codec.go](src/internal/storage/codec.go)): custom binary "DCSNAP" format (not RDB-compatible) used for SAVE/BGSAVE, AOF rewrite preamble, replica full sync and DUMP/RESTORE. Startup loads the AOF if appendonly is on, else the snapshot. BGSAVE is a copy-on-write point-in-time snapshot: while one is active, write handlers call `DB.Preserve(key)` before mutating (done automatically in `runHandler`), and `lockall` writes take the snapshot barrier.

**Replication** ([replication.go](src/internal/server/replication.go)): master→replica with PSYNC-style partial resync via backlog. Commands from the master connection (`c.isMaster`) bypass rejections, ignore expiry, and are not re-propagated.

**Scripting** ([scripting.go](src/internal/server/scripting.go), [src/internal/lua](src/internal/lua/)): EVAL/EVALSHA/SCRIPT and Redis 7 FUNCTIONs on an embedded, hand-written Lua 5.1 interpreter (lexer/parser/compiler/VM plus base, string, cjson-style libs). Scripts hold all shard locks (read locks for `_RO` variants) and replicate effects, not the script.

**Config** is live: hot values are atomics on `config.Config` read lock-free on the command path; CONFIG GET/SET/REWRITE go through the registered `param` table. Unsupported redis.conf directives are accepted and ignored via `ignoredParams`.
