# Compatibility with Redis

DistCache speaks the Redis protocol and aims to reply exactly as Redis 8.4
does. This page lists what is the same, what is different and what is
missing. It was measured on 2026-11-23 against Redis 8.4.8 (the `redis:8.4`
image) by asking both servers for their command tables, probing features one
by one, and running the comparison tests.

## Summary

| Area | Status |
|---|---|
| Core commands | 259 of Redis's 259 (100%). Every shared command reports the same arity as Redis. |
| Commands from the modules bundled with Redis 8 | 65 of 154: vector sets (`V*`) and the probabilistic types (`BF.*`, `CF.*`, `CMS.*`, `TOPK.*`, `TDIGEST.*`) are implemented; JSON, search and time series are not. |
| Replies | About 30 comparison scripts, covering every command family, return the same reply as Redis 8.4.8 step by step. 19 commands are exempt because their output describes the server itself (`INFO`, `CLIENT LIST`, `DUMP`, …). |
| Clients | Any Redis client should work. go-redis is exercised by the end-to-end tests. `examples/` has programs for go-redis, Jedis, redis-py and ioredis; only the Go one has been run so far. |
| Data files | Not compatible. DistCache cannot read `dump.rdb`, and Redis cannot read `dump.dcs`. |
| Replication with Redis | Not possible in either direction. DistCache replicates only with DistCache. |
| Cluster | Implemented: Redis Cluster clients and `redis-cli --cluster` work; the node-to-node bus is DistCache's own, so DistCache and Redis nodes cannot share a cluster. See [guides/07-cluster.md](guides/07-cluster.md). |
| TLS | Implemented: `tls-port`, client certificates, `tls-replication` and `tls-cluster` with Redis's directives. See [guides/05-security.md](guides/05-security.md#7-tls). |
| Sentinel | Not implemented. |

## Default port

DistCache listens on port **7390** by default, not Redis's 6379, so that both
can run on one host. Clients that rely on their library's default port must
name 7390 (for example `redis-cli -p 7390`). To keep the old port, start the
server with `--port 6379` or put `port 6379` in the config file. The web
console stays on 7380.

## Features

| Feature | Redis 8.4 | DistCache | Notes |
|---|---|---|---|
| Strings, lists, hashes, sets, sorted sets | yes | yes | |
| Hash field expiry (`HEXPIRE`, `HGETEX`, `HSETEX`, …) | yes | yes | |
| Streams and consumer groups | yes | yes | Including `XACKDEL`, `XDELEX` and the `KEEPREF`, `DELREF` and `ACKED` options of `XADD` and `XTRIM`, and the `CLAIM` option of `XREADGROUP` |
| Bitmaps, HyperLogLog, geospatial | yes | yes | |
| Bloom filters (`BF.*`) | yes | yes | All 11 commands, reported as the `bf` module (`MODULE LIST`, `COMMAND`, the `@bloom` ACL category) |
| Vector sets (`V*`) | yes | yes | 13 commands |
| Cuckoo filter, count-min sketch, top-k, t-digest | yes | yes | 41 commands |
| JSON, search, time series | yes | no | 89 commands |
| Key expiry, eviction (8 `maxmemory` policies) | yes | yes | |
| Transactions (`MULTI`, `EXEC`, `WATCH`) | yes | yes | |
| Lua scripts (`EVAL`) and functions (`FUNCTION`, `FCALL`) | yes | yes | Own Lua 5.1 interpreter with `cjson`, `cmsgpack` and `bit`; no `struct`; `SCRIPT DEBUG` works but, with no fork, `YES` blocks the server like `SYNC` and rolls its changes back (see [the debugger](internals/lua-debugger.md)) |
| Pub/Sub, pattern and sharded channels | yes | yes | |
| Keyspace notifications | yes | yes | |
| RESP2 and RESP3 (`HELLO`) | yes | yes | |
| Blocking commands (`BLPOP`, `BZPOPMIN`, `XREAD BLOCK`, …) | yes | yes | |
| Client-side caching (`CLIENT TRACKING`) | yes | yes | Default mode, `BCAST`, `OPTIN`, `OPTOUT`, `NOLOOP` and `REDIRECT`, over RESP3 and RESP2; small differences are listed in the [manual testing guide](guides/01-manual-testing.md#6-pubsub-two-clients) |
| Snapshots | RDB | own format | `SAVE`, `BGSAVE`; file `dump.dcs` |
| Append-only file | yes | yes | Automatic rewrite is not implemented; run `BGREWRITEAOF`. Starting with `appendonly yes`, no AOF file and a snapshot, DistCache loads the snapshot and writes an AOF from it before serving; Redis 8.4 ignores the RDB file then and starts empty. Acknowledged writes survive a process crash as in Redis, but a read can return a value a few microseconds before its AOF bytes reach the kernel, so a crash in that window loses a value someone saw; Redis writes the AOF before any reply ([deployment guide](guides/03-deployment.md)) |
| `DUMP` / `RESTORE` | yes | yes | Payloads are not interchangeable with Redis |
| `MIGRATE` | yes | yes | Between DistCache servers only: it sends DistCache `DUMP` payloads, which a Redis target refuses with a checksum error, and the keys stay on the source |
| Replication | yes | yes | Primary to replicas, partial resync from the backlog; `WAIT` works. All replicas read one shared in-memory stream, each through its own cursor and writer. The backlog is the retained window of that stream (`repl-backlog-size`). `repl-backlog-ttl` (default 3600) and `repl-disable-tcp-nodelay` (default no) work as in Redis. `repl-write-coalesce` (DistCache only, default yes) batches the stream to each replica under load, holding a small write for at most 50 µs, never while a `WAIT` is waiting. `replica-apply-workers` (DistCache only, 1 to 64, default 1) lets a replica apply single-shard writes in parallel; above 1, order is kept per key and at batch boundaries but not across keys within a batch (see the deployment guide). The backlog window is not counted in `used_memory`; only the bytes held for replicas that lag beyond it are |
| Automatic failover (Sentinel) | yes | no | |
| `FAILOVER` | yes | yes | Coordinated switch to a replica with the Redis 8.4 protocol: writes pause, the target catches up, this node turns replica of it and sends `PSYNC ... FAILOVER`; `TO host port`, `FORCE`, `TIMEOUT`, `ABORT` and `master_failover_state` in `INFO replication` as there. A replica that kept no backlog answers the old primary's resume with a full resync, which Redis allows. Active expiry stops while the failover waits; reads keep working |
| Cluster mode | yes | yes | `cluster-enabled yes`. Same slots, redirections (`MOVED`, `ASK`, `TRYAGAIN`, `CROSSSLOT`, `CLUSTERDOWN`), `CLUSTER` replies and failover rules as Redis 8.4; database 0 only. Differences: the bus protocol is DistCache's own and is authenticated with `requirepass`; `CLUSTER SLOT-STATS`, `CLUSTER MIGRATION` and `TRIMSLOTS` are missing; replicas do not migrate between primaries; shard-channel subscribers are not unsubscribed when their slot moves. With cluster mode off, `CLUSTER`, `READONLY`, `READWRITE`, `ASKING` and `TRIMSLOTS` reply "cluster support disabled" as a standalone Redis does |
| Password (`requirepass`, `AUTH`) | yes | yes | Also `requirepass-file`, `masterauth-file`, `DISTCACHE_PASSWORD*` and a generated password; see the [security guide](guides/05-security.md) |
| `client-output-buffer-limit` | yes | yes | Same format and defaults (`normal 0 0 0 slave 268435456 67108864 60 pubsub 33554432 8388608 60`), enforced by bytes. For replicas the usage is the bytes a replica is behind the end of the shared stream, checked on the server cron, so the interval depends on `hz`: 100 ms at the default `hz 10` (never more than 100 ms apart at `hz` 10 or more), `1/hz` seconds below that. A stalled replica can pass its limit by up to the stream rate times that interval |
| ACL users and permissions | yes | yes | Users, selectors, command, key (`%R~`, `%W~`) and channel permissions, `ACL LOG`, `ACL DRYRUN`, the aclfile and `user` lines; differences are in the [security guide](guides/05-security.md#9-known-differences-from-redis) |
| Protected mode, protected configs, `enable-debug-command` | yes | yes | Same defaults as Redis |
| TLS | yes | yes | `tls-port`, `tls-auth-clients`, `tls-replication`, `tls-cluster`, certificate reload with `CONFIG SET`. In cluster mode a client gets the nodes' TLS or plain ports by its own connection, with `tls-cluster` yes or no, as Redis 8.4 does. Go's TLS cannot restrict the TLS 1.3 suites, use finite-field DH or read PKCS#8-encrypted keys; see the [security guide](guides/05-security.md#7-tls). The protobuf port has no TLS |
| Unix socket | yes | yes | |
| Modules (`MODULE LOAD`) | yes | no | |
| Command execution | one thread | all cores | Commands on different shards run in parallel |

## Differences in security behaviour

- `CONFIG SET requirepass ""` and `CONFIG SET protected-mode no` are refused
  when they would let clients from other hosts connect without a password,
  unless the server started with `allow-no-auth yes`.
- `MONITOR` output uses the pubsub output limits. Redis counts `MONITOR`
  clients as normal clients, which have no limit by default.
- `AUTH` may reply more slowly after repeated failures from one source. The
  reply bytes are the same. `auth-throttle no` turns this off.
- A replica applies its own `proto-max-bulk-len` to the replication stream
  from its master. Redis exempts the master link. The value is read once per
  master connection.
- A blocking command that arrives on the master link gets a null reply
  instead of blocking, because the master never blocks.
- `RESTORE` rejects a payload that holds an empty collection, and snapshot
  loading skips empty collections.
- `CONFIG RESETSTAT` keeps `acl_access_denied_auth`. Redis 8.4.8 does the
  same (verified).
- TLS: `tls-ciphersuites`, `tls-prefer-server-ciphers`,
  `tls-session-cache-size`, `tls-session-cache-timeout` and
  `tls-dh-params-file` are accepted and have no effect; PKCS#8-encrypted
  keys are refused. `port 0` without a `tls-port` picks a free port instead
  of turning TCP off.
- New directives with no Redis counterpart: `requirepass-file`,
  `masterauth-file`, `allow-no-auth`, `auth-throttle`.
- ACL users differ from Redis in a few places, all listed in the
  [security guide](guides/05-security.md#9-known-differences-from-redis):
  among them, Bloom filter commands ask for read and write access to their
  key where RedisBloom asks for none, a command whose arguments do not fit
  its key specs (`PFMERGE dest` alone) still has its keys checked, and
  `ACL SAVE` and `CONFIG REWRITE` never write a password from the
  environment, a secret file or generation.

## Commands Redis has and DistCache lacks

Core commands: none.

`TRIMSLOTS` always replies "cluster support disabled". `ASKING` and
`RESTORE-ASKING` work in cluster mode and, without it, behave as in a
standalone Redis.

Module commands (89 of the 154 in Redis 8.4's bundled modules):

| Family | Commands |
|---|---:|
| Search and query (`FT.*`) | 45 |
| JSON (`JSON.*`) | 25 |
| Time series (`TS.*`) | 19 |

Vector sets, Bloom and cuckoo filters, t-digest, Top-K and count-min sketch
are implemented.

Subcommands that reply with an error:

| Command | Missing subcommands |
|---|---|
| `CLUSTER` | `SLOT-STATS`, `MIGRATION`, `SYNCSLOTS`; all of them with cluster mode off, as in a standalone Redis |
| `MODULE` | `LOAD`, `LOADEX` |

## Differences in commands that exist

- `COPY` works on vector sets, Bloom and Cuckoo filters, count-min
  sketches, top-k and t-digest keys, and makes an independent copy. Redis
  replies `ERR not supported for this module key`.
- `COMMAND DOCS` returns what redis-server 8.4.8 does, argument tables and
  Redis's group names (`generic`, `sorted-set`) included, with two
  differences: a container's `subcommands` map lists only the subcommands
  DistCache has (see the table above), and the vector set commands are
  named in lower case (`vadd`) where Redis says `VADD`.
- `SET` with `IFEQ`, `IFNE`, `IFDEQ` or `IFDNE` and no expiry propagates to
  replicas and the AOF as a plain `SET key value`, and an unconditional
  `DELEX` as `DEL`; Redis propagates the command as given. The data is the
  same.
- `XADD` and `XTRIM` with `ACKED` and an exact `MAXLEN`: Redis stops after
  the listpack node in which the length limit falls, even when entries still
  referenced by a group kept the stream longer. DistCache has no such nodes
  and keeps deleting unreferenced entries until the length is reached, so
  the two differ when that node holds referenced entries.
- `XADD` and `XTRIM` reject a repeated `MAXLEN` or `MINID`, as Redis 8.4
  does. DistCache used to accept it and keep the last one.
- An `XACKDEL` that only acknowledges entries (deleting none) still counts
  as a change of the stream for `WATCH`, so it aborts a transaction that
  watches the key; Redis does not.
- A `BF.*` write that fails after opening its key (on a key of another
  type, for example) leaves `WATCH` alone. Redis marks a key modified
  whenever a module closes it after opening it for writing, so in Redis such
  a call aborts transactions that watch the key.
- `INFO` has 12 of Redis's sections and 94 of its 240 fields. `Latencystats`,
  `Threads` and `Keysizes` are missing. It adds Go runtime fields
  (`goroutines`, `go_heap_alloc`, …) and `shards`.
- `rdbcompression` defaults to `no` (Redis: `yes`), and compresses DistCache's
  own snapshot format with DEFLATE, not LZF. A `redis.conf` that says
  `rdbcompression yes` turns it on (earlier DistCache releases ignored the
  line). `DUMP` payloads are never compressed.
- `CONFIG` knows 112 of Redis's 275 parameters. 63 of those are accepted so
  that an existing `redis.conf` loads, and then ignored; `CONFIG GET` returns
  an empty string for them. DistCache adds `shards`, `threads`,
  `pubsub-max-queued-messages` and the `web-*` settings.
- `io-threads` is an alias of `threads`, the number of threads that run
  Go code (`GOMAXPROCS`). In Redis it adds threads that only read and write
  sockets while one thread runs commands; in DistCache every thread runs
  whole requests. `io-threads 1`, Redis's default, means automatic sizing,
  not one thread. `CONFIG GET io-threads` answers the threads in use. Both
  are fixed at startup.
- `expected-keys` (DistCache only, default `0`, startup only): size the
  maps of database 0 for this many keys at startup, so a growing keyspace
  is not rehashed on the request path. The memory is taken at once and
  kept across `FLUSHALL`; `0` starts empty and grows.
- `reply-coalesce` (DistCache only, default `no`): before writing a
  pipelining client's replies, read input that already arrived and run it
  first, so a pipeline split across packets gets one write. Replies and
  their order are unchanged. `INFO stats` adds `reply_coalesced`.
- `net-mode` (DistCache only, default `goroutine`, startup only): `epoll`
  serves TCP clients from one event loop per thread on Linux (elsewhere it
  falls back to `goroutine`). Replies and semantics are the same: before a
  request that can wait (blocking commands, `WAIT`, Pub/Sub, `MONITOR`,
  scripts, `DEBUG`, pauses, replication) or input the loop does not parse
  (inline commands, requests over 16 KiB), and when its socket is full, a
  client moves to a goroutine of its own for good. So does a client about
  to run a command whose cost grows with the data (`KEYS`, `FLUSHALL`,
  `SORT`, the set and sorted-set union, intersection and difference
  commands), so it cannot hold up the other clients on its loop, and,
  under `appendfsync always`, a client about to write. A client whose
  command ran on its loop for longer than `loop-slow-handoff-us`
  (DistCache only, default `1000`, `0` turns it off, `CONFIG SET`
  changes it) moves after it, so it holds up its loop at most once.
  `INFO server` reports `multiplexing_api:epoll`; `INFO stats` adds
  `loop_clients`, `loop_handoffs_predicted`, `loop_handoffs_slow` and
  `loop_handoffs_other`.
- `LATENCY LATEST`, `HISTORY` and `RESET` report one event, `loop-stall`
  (a command that held up an event loop past `loop-slow-handoff-us`),
  whatever `latency-monitor-threshold` says, which DistCache ignores. Other
  events are not recorded; `LATENCY DOCTOR`, `GRAPH` and `HISTOGRAM`
  answer as with no samples. In goroutine mode nothing is recorded and every
  `LATENCY` reply is Redis's with the monitor off.
- Value compression (off by default; [guide](guides/08-compression.md)) adds
  options and subcommands Redis does not have: `SET ... COMPRESS|NOCOMPRESS`,
  `CLIENT COMPRESSION ON|OFF|DEFAULT`, `OBJECT COMPRESSION`, the
  `value-compression*` settings and three `INFO memory` fields. Redis replies
  `ERR syntax error` to the `SET` tokens. `COMMAND INFO` and `COMMAND DOCS`
  list only Redis's subcommands of `CLIENT` and `OBJECT`, and ACL rules see
  `CLIENT COMPRESSION` and `OBJECT COMPRESSION` as their container command.
  A `SET`, `SETEX`, `PSETEX` or `GETSET` whose compression was chosen by the
  connection or the option propagates as `SET ... COMPRESS|NOCOMPRESS`.
- `HELLO` and `INFO` report `redis_version:8.4.0`; the DistCache version is
  in `distcache_version`.
- `OBJECT ENCODING` reports Redis's encoding names, but DistCache does not
  use those encodings internally.
- `MEMORY USAGE` and `used_memory` are DistCache's own estimates.
- Some error messages are worded differently, for example when a script
  assigns to a global.
- A script cannot use an expression nested more than 16,384 levels deep.
- `INCRBYFLOAT` and `HINCRBYFLOAT` compute in 64-bit floats. Redis uses
  `long double`, which is 80-bit on x86, so it can print more digits when a
  result is not exact: `10.6` plus `5000` gives `5010.6` in DistCache (and in
  Redis on Apple Silicon) but `5010.60000000000000009` in Redis on x86 Linux.

## How to check it yourself

```sh
docker run -d --rm --name redis84 -p 6391:6379 redis:8.4
REDIS_SERVER_ADDR=127.0.0.1:6391 go test ./src/internal/... -run 'Differential|Redis84' -v
```

Each `…Differential` test runs one script, step by step, on DistCache and on
that Redis and fails on the first reply that differs.
