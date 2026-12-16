# What DistCache does

A list of everything in the server today, with its status. For the commands
themselves see [commands.md](commands.md); for what Redis has and DistCache
lacks see [redis-compatibility.md](redis-compatibility.md); for how the parts
fit together see [architecture.md](architecture.md).

Status words: **works** means implemented and covered by tests; **partial**
means some of it is missing, as noted; **built, not on** means the code is in
the repository but the server does not start it yet; **planned** means not
written.

## At a glance

| Area | What you get |
|---|---|
| Data types | Strings, lists, hashes (with field TTL), sets, sorted sets, streams, bitmaps, HyperLogLog, geo |
| AI and probabilistic | Vector sets (`VADD`, `VSIM` and the other `V*` commands, with attribute filters); Bloom and cuckoo filters, count-min sketch, top-k, t-digest |
| Protocol | RESP2 and RESP3, pipelining, pub/sub and sharded pub/sub, `MULTI`/`EXEC`/`WATCH`, blocking commands, client-side caching (`CLIENT TRACKING`) |
| Scripting | `EVAL`, `EVALSHA`, `SCRIPT` and Redis 7 functions on a built-in Lua 5.1 interpreter |
| Keys and memory | TTL, eviction (LRU, LFU, random, TTL), keyspace notifications, optional [value compression](guides/08-compression.md) (LZ4, DEFLATE) |
| Durability | Copy-on-write snapshots (`SAVE`/`BGSAVE`, own DCSNAP format, not RDB), append-only file, optional [compressed snapshots](guides/03-deployment.md#compressed-snapshots) |
| Scale out | Replication with partial resync, `WAIT`, `WAITAOF`; [cluster mode](guides/07-cluster.md) with the Redis Cluster protocol, replicas per shard, automatic failover and resharding; `MIGRATE` between DistCache servers |
| Security | Protected mode, protected configs, `enable-debug-command`, limits before `AUTH`, ACL users (commands, keys, channels, selectors, `ACL LOG`, aclfile) |
| Tools | [Web console](guides/02-web-console.md), [`distcache-cli`](guides/04-cli.md), [HTTP gateway](guides/09-gateway.md), optional [protobuf port](guides/06-protobuf.md) |
| Partial | `LATENCY` and `MODULE` (fixed replies); Windows release archives (preview) |
| Planned | Automatic AOF rewrite, `min-replicas-to-write`, Prometheus metrics, the Redis 8 JSON, Query Engine and time series modules |

DistCache implements all 259 of Redis 8.4's core commands and 65 of the 154
module commands, 324 in all. `COPY` also duplicates vector sets and Bloom
filters, which Redis refuses to do. The snapshot format is not RDB, so RDB
files and `DUMP` payloads do not move between DistCache and Redis, DistCache
replicates only with DistCache, and a cluster is all DistCache nodes.
Intentional differences are listed in
[src/internal/testutil/differential.go](../src/internal/testutil/differential.go).

## Data

| Facility | Status | Notes |
|---|---|---|
| Strings, counters, bit operations | works | `SET`/`GET` families, `INCR`, `APPEND`, `GETRANGE`, `LCS`, `BITFIELD`, `BITPOS` |
| Lists | works | Including blocking pops and `LMPOP` |
| Hashes | works | Including per-field expiry (`HEXPIRE`, `HGETEX`, `HSETEX`) |
| Sets | works | Including `SINTERCARD` |
| Sorted sets | works | Range by rank, score and lex; unions and intersections; blocking pops |
| Streams | works | Consumer groups, `XAUTOCLAIM`, trimming, `XACKDEL`/`XDELEX` and the `KEEPREF`/`DELREF`/`ACKED` deletion options |
| HyperLogLog | works | `PFADD`, `PFCOUNT`, `PFMERGE` |
| Geospatial | works | `GEOADD`, `GEOSEARCH`, `GEORADIUS` families |
| 16 databases | works | `SELECT`, `MOVE`, `SWAPDB`, `COPY … DB` |
| `COPY` | works | Every type, including vector sets and probabilistic keys, which Redis 8.4 refuses to copy |
| Value compression | works, off by default | Large string values stored compressed (built-in LZ4 or DEFLATE), transparently to every command. Chosen by a server default, key patterns, `CLIENT COMPRESSION` per connection or `SET ... COMPRESS\|NOCOMPRESS` per write; `OBJECT COMPRESSION`, `INFO memory` counters, `maxmemory` counts the compressed size. See [guides/08-compression.md](guides/08-compression.md) |
| Expiry | works | Per key and per hash field; expired keys are removed on access and by a background cycle |
| Eviction | works | `maxmemory` with eight policies: LRU, LFU, random and TTL, over all keys or only keys with an expiry |
| Bloom filters | works | `BF.*`, reported as Redis 8's `bf` module |
| Vector sets | works | `VADD`, `VSIM` and the other `V*` commands, with attribute filters and 8-bit quantisation; `VADD ... CAS` searches for neighbours on several cores at once |
| Cuckoo filter, count-min sketch, top-k, t-digest | works | `CF.*`, `CMS.*`, `TOPK.*`, `TDIGEST.*` |
| JSON, search, time series | planned | The remaining Redis 8 module families |

324 commands in all.

## Concurrency

| Facility | Status | Notes |
|---|---|---|
| Multi-core command execution | works | The keyspace is split into shards (256 by default), each with its own read/write lock. Commands on different shards run at the same time; reads on the same shard run at the same time too. |
| One goroutine per connection | works | No event loop; a slow client does not delay others |
| Atomic multi-key commands | works | Shard locks are taken in a fixed order, so there are no deadlocks |
| Transactions | works | `MULTI`/`EXEC`/`DISCARD`/`WATCH`; the transaction holds its locks for its whole run |
| Blocking commands | works | `BLPOP`, `BLMOVE`, `BZPOPMIN`, `XREAD BLOCK`, `WAIT` and friends, with first-come-first-served wakeups |
| Pipelining | works | Replies are buffered and flushed when the pipeline drains |

## Scripting

| Facility | Status | Notes |
|---|---|---|
| `EVAL`, `EVALSHA`, `SCRIPT` | works | A Lua 5.1 interpreter written in Go, with `cjson`, `cmsgpack`, `bit`, `string`, `table` and `math` |
| Functions | works | `FUNCTION LOAD`, `FCALL`, `FCALL_RO`, flags, dump and restore |
| Atomic scripts | works | A script holds every shard lock while it runs; its writes are replicated as the commands it ran |
| Sandbox | works | Scripts cannot change globals or library tables, recursion and nesting are bounded, and a slow script makes the server reply `BUSY` after `lua-time-limit`; `SCRIPT KILL` stops one that has not written |
| Script debugger | works | `SCRIPT DEBUG YES\|SYNC\|NO` and the Redis Lua debugger protocol (step, continue, break, print, eval, redis, trace, list, whole, maxlen, abort, help). Both modes hold every shard lock for the whole session, so the server waits for the debugging client; `YES` rolls the dataset back at the end, `SYNC` keeps the changes. See [the debugger](internals/lua-debugger.md) |

## Messaging

| Facility | Status | Notes |
|---|---|---|
| Pub/Sub | works | Channels, patterns and sharded channels; a subscriber that falls too far behind is disconnected |
| Keyspace notifications | works | `notify-keyspace-events` |
| `MONITOR` | works | |
| Client-side caching | works | `CLIENT TRACKING` (default, `BCAST`, `OPTIN`, `OPTOUT`, `NOLOOP`, `REDIRECT`), `CLIENT CACHING`, RESP3 pushes and the RESP2 `__redis__:invalidate` channel |

## Durability

| Facility | Status | Notes |
|---|---|---|
| Snapshots | works | `SAVE`, `BGSAVE` and automatic `save` rules. `BGSAVE` is a point-in-time copy taken while writes continue. The file format is DistCache's own. |
| Append-only file | works | Every write is logged; `appendfsync` chooses between `always`, `everysec` and `no`. A cut tail after a crash is repaired on start. |
| Log compaction | partial | `BGREWRITEAOF` works; automatic rewrite is planned |
| Clean shutdown | works | On `SIGTERM` the server stops taking commands, then persists, so nothing acknowledged is lost |
| `DUMP` / `RESTORE` | works | Between DistCache servers only. `DUMP` of a compressed value returns the original bytes |
| Compressed values in snapshots | works | Stored compressed, under their own record type; older snapshots still load. A release without value compression cannot read a snapshot that holds compressed values |
| Reading Redis RDB files | planned | |

## Replication

| Facility | Status | Notes |
|---|---|---|
| Primary and read-only replicas | works | `REPLICAOF`; replicas of replicas |
| Partial resync | works | After a short disconnect a replica continues from the backlog |
| Full sync | works | Snapshot, then the live stream |
| `WAIT`, `WAITAOF` | works | Wait for replicas or local fsync to confirm a write |
| Resync after a replica restart | partial | Always a full sync |
| Cluster mode | works | Redis Cluster protocol for clients and `redis-cli --cluster`: 16384 slots, `MOVED`/`ASK`, every `CLUSTER` subcommand clients and tools use, replicas with `READONLY` reads, automatic and manual failover (`CLUSTER FAILOVER`), slot migration. Own node-to-node bus, authenticated when `requirepass` is set. See [guides/07-cluster.md](guides/07-cluster.md) |
| Automatic failover without cluster mode (Sentinel) | planned | |

## Security

| Facility | Status | Notes |
|---|---|---|
| Password | works | `requirepass`, `AUTH`, `HELLO … AUTH`; compared in constant time. Also `requirepass-file`, `DISTCACHE_PASSWORD(_FILE)` and `/run/secrets/distcache_password` |
| Generated password | works | A reachable server with no password and protected mode off generates one; `allow-no-auth yes` opts out |
| Output buffer limits | works | `client-output-buffer-limit` for normal, replica and pubsub clients, by bytes |
| AUTH pacing | works | Waits after 10 failures in 60 s from one source; `auth-throttle no` turns it off |
| Value validation | works | `RESTORE`, snapshots, the AOF and replica full sync reject malformed values |
| Protected mode | works | With no password, only clients on the same machine are served |
| Limits before login | works | An unauthenticated client may send only small commands |
| Protected settings | works | `dir` and `dbfilename` cannot be changed at runtime unless `enable-protected-configs` allows it |
| `DEBUG` gate | works | Off unless `enable-debug-command` allows it |
| Disabling or renaming commands | works | `rename-command FLUSHALL ""` |
| ACL users and permissions | works | Users with command, key and channel permissions and selectors, `ACL LOG`, the aclfile and `user` lines; the web console signs in through them. See [guides/05-security.md](guides/05-security.md) |
| TLS | works | `tls-port` with mutual TLS by default, `tls-replication`, `tls-cluster`, certificate reload with `CONFIG SET`. See [guides/05-security.md](guides/05-security.md#7-tls) |

## Operations

| Facility | Status | Notes |
|---|---|---|
| Configuration | works | `redis.conf` syntax, `--name value` arguments, `include`, `CONFIG GET/SET/REWRITE`; most settings change without a restart |
| `INFO`, `SLOWLOG`, `LATENCY`, `MEMORY`, `CLIENT LIST/KILL/PAUSE` | works | `INFO` lacks the `latencystats` section |
| Unix socket | works | `unixsocket` |
| RESP2 and RESP3 | works | `HELLO 3` |
| Command-line client | works | `distcache-cli`: `redis-cli` 8.4 options and reply formats, interactive mode with help, hints and history, `--pipe`, `--scan`, `--bigkeys`, `--memkeys`, `--keystats`, `--latency*`, `--stat`, `-c` to follow cluster redirects, TLS options. No `--cluster` manager yet (use `redis-cli --cluster`). See [guides/04-cli.md](guides/04-cli.md) |
| Load tool | works | `distcache-bench`, with pipelining and percentile latencies |
| Web console | works, on by default | Port 7380, loopback only unless `web-bind` says otherwise: dashboard, key browser with per-type viewers, keyspace charts, command console and Pub/Sub. Without `requirepass` it answers only browsers on the same machine; HTTPS with a generated or your own certificate. `--web-port 0` turns it off. See [guides/02-web-console.md](guides/02-web-console.md) |
| Prometheus metrics | planned | |

## Packaging

| Facility | Status | Notes |
|---|---|---|
| Linux and macOS binaries (amd64, arm64) | works | `make dist` |
| Windows binaries (amd64, arm64) | partial | Built by `make dist`; a preview, not yet gated by the test suite |
| Container image | works | 7 MB, non-root, amd64 and arm64 |
| Compose file | works | One node, or a primary and a replica |
| Kubernetes manifests | works | kustomize: one node, or a primary and replicas. No failover. |
| systemd unit | works | Sandboxed, unprivileged user |
| Client examples | partial | Go, Java, Python and Node in `examples/`; only the Go one has been run so far |
