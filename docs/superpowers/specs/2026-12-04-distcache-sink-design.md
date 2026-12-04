# distcache-sink design

Date: 2026-12-04. Status: approved 2026-12-04 (see Decisions at the end); nothing built yet.

## Goal and non-goals

`distcache-sink` is a separate process that keeps a queryable SQL copy of a DistCache keyspace. It starts with Postgres and SQLite, and MySQL, Cassandra, Kafka and ClickHouse can be added later behind the same driver interface.

- The SQL copy is for reporting and analytics, and it is something you can rebuild from. A read-only fallback copy comes as a side benefit.
- The SQL copy is **not** the primary store. AOF, snapshots and replicas stay primary.
- The sink is **off the write path**. A slow, broken or missing database never slows a DistCache command and never makes one fail. The worst case is a stale SQL copy, plus one full resync on the server.
- It is not a two-way sync. Writes made in SQL never flow back, except through the explicit `restore` command (section 7, phase 3).
- One sink process writes to one target. Several targets need several sink processes, each attached as its own replica.

## What exists today (facts the design depends on)

- `propagate.go` turns every write into one ordered RESP effect stream that feeds the AOF, the backlog and replicas. Relative expiry becomes absolute, lazy and active expiry become `DEL`, and MULTI/EXEC and scripts are wrapped in `MULTI`/`EXEC`. Handlers can rewrite what gets propagated (`ctx.prop`), so the stream carries a mix of literal and rewritten commands: `INCR`, `LINSERT`, `SINTERSTORE`, `RENAME`, `SWAPDB`, `FLUSHDB` and `RESTORE` can all appear.
- `replication.go`: `PSYNC replid offset+1` gets `+CONTINUE` from the backlog, or `+FULLRESYNC id off` followed by a DCSNAP bulk payload. The master builds the full-sync snapshot **in memory** (`bytes.Buffer`). The replica output buffer has a hard limit of 256 MiB (`replicaOutputLimit`); past it the connection is closed. The `client-output-buffer-limit` setting is accepted but not enforced. `repl-backlog-size` defaults to **1 MiB**.
- Replicas apply the stream through the normal dispatcher with `isMaster` set (no expiry, no rejections) and send `REPLCONF ACK` every second. Chained replication works: a replica serves PSYNC to its own replicas.
- `src/test/e2e` is a separate module (`replace ../../..`) that already imports `src/internal/config` and `src/internal/server`. Go's `internal` rule looks at **import paths, not module boundaries**, so any module whose path is under `github.com/rabbicse/distcache/src/` may import `src/internal/...`.
- There is no TLS yet (`tls-port` is in `ignoredParams`). `ACL` exists as a command.

## 1. How the sink attaches

**Decision: the sink attaches as a replica over PSYNC and applies the stream into an embedded "shadow" keyspace using DistCache's own command handlers. At batch boundaries it emits the post-image (current value or tombstone) of every key the batch touched.**

Reasons:
- Turning the raw effect stream into SQL directly would mean writing a second implementation of every write command's semantics (INCR, LINSERT, ZUNIONSTORE, SORT STORE, BITOP, SETRANGE, PFADD, RESTORE payloads, Lua effects, MULTI). The shadow reuses the real handlers, so all ~150 write commands work exactly from day one and keep working as new commands are added.
- Post-images are idempotent: writing the value of key K at offset O twice is harmless. That makes resume and replay simple (section 2).
- Coalescing: a key touched 10,000 times between two cuts is written to SQL once. Because of this the sink can keep reading the stream at network speed whatever the database speed (section 4).
- PSYNC already provides ordering, resume (replid + offset), failover-safe replid2 handling and full sync. The sink adds nothing to the server's write path.

Cost: the shadow holds a full in-memory copy of the dataset, the same as any replica. This is accepted: the sink needs as much RAM as the dataset. Run the sink on another host. Attaching it to a replica (chained) rather than the master is the documented default, so the master never builds a full-sync snapshot for the sink.

**Layout (resolves internal vs module):**
- Root module, stdlib only: new package `src/internal/sinkcore`. It contains the PSYNC client, the DCSNAP load, the headless shadow (a `server.Server` started without listeners, persistence or web console, or the apply path split out of it), the dirty-key tracker, cut and batch production, the local shadow checkpoint, filters, metrics, and the `Driver` interface. It also contains a stdlib `jsonl` driver (one JSON line per change, to a file or stdout) for debugging and for root-module tests.
- New module `src/sink` (`module github.com/rabbicse/distcache/src/sink`, `replace github.com/rabbicse/distcache => ../..`, like e2e). It contains `cmd/distcache-sink` and `driver/postgres`, `driver/sqlite`, and later `driver/mysql`, `driver/kafka` and the rest. It imports `src/internal/sinkcore` legally because its path is under `src/`. Third-party dependencies (pgx, modernc sqlite) live only in `src/sink/go.mod`.
- `go build ./...` and `go test ./...` at the root skip the module, the same as e2e. Makefile targets: `build-sink`, `test-sink`. `make dist` also builds `distcache-sink` archives. Because of the `replace` directive, `go install …@version` does not work. `distcache-sink` ships as release archives (`make dist`) and a container image; `go install` support is not planned for now.

Root-module server changes this needs (all stdlib):
1. A headless mode: a `Server` that only applies a replication stream (no listener, no AOF or snapshot, no expiry cycle, no eviction) and exposes an apply hook `func(db int, keys []string)` per applied command. The dispatcher already computes `ctx.keys` for WATCH `touch`, so the hook sits beside every WATCH touch point, including MOVE and COPY … DB, which change a key in another database. FLUSHDB, FLUSHALL and SWAPDB report as barrier events, not key lists.
2. `REPLCONF capa sink` (plus `REPLCONF sink-name <n>`) marks the `replicaConn` as a sink (section 4).

Rejected:
- **Translator without a shadow** (parse the stream, emit SQL per command): it needs a second copy of command semantics, many commands depend on state (INCR, APPEND, LINSERT, set algebra), and correctness would drift with every new command.
- **Public decoder package (`pkg/dcsnap`)**: it freezes an internal format as public API and only solves decoding, not applying the stream.
- **Server-side "export snapshot as RESP" mode with a RESP-only sink**: it removes the decoder dependency but still needs command semantics on the sink side.
- **Keyspace notifications**: pub/sub is lossy (lost on disconnect, no replay, no values, no offsets).
- **Polling SCAN**: it puts load on the master, can't see deletes cheaply, has no consistent cut, and copies only as fresh as the poll interval.
- **A new XREAD-like change-feed command**: it needs a retention log on the server, which reinvents the backlog, and it moves work onto the master.
- **Sink built into `distcache-server` replicas**: the database drivers can't enter the root module, and Go `plugin` is fragile (cgo, exact toolchain match, no Windows).

## 2. Resume and exactly-once-ish

**State row**, written in the **same transaction** as every batch:
`dc_sink_state(sink_name PK, replid, offset, epoch, filter_hash, schema_version, resync_in_progress, updated_at)`.

- `offset` is the stream offset that the committed SQL contents reflect. Cuts happen only between propagation units, never between `MULTI` and `EXEC`, so the offset is always a consistent point.
- Every data row carries `updated_offset`. Upserts are guarded with `ON CONFLICT … DO UPDATE … WHERE dc_keys.updated_offset < excluded.updated_offset`, so a replayed batch changes nothing.
- On restart the sink needs both the SQL offset (Y) and a shadow at an offset no later than Y.
  - **Shadow checkpoint**: the sink periodically writes its shadow to a local DCSNAP file (`sink.dcs`, reusing `storage.Encoder`). The write happens just after a commit, so the checkpoint offset X is never later than Y. On restart it loads the checkpoint at X, sends `PSYNC replid X+1`, and replays X..Y into the shadow only (SQL writes for that range are skipped, and harmless if done), then continues normally.
  - Checkpoint missing, unreadable, or for a different replid lineage: full resync.
- **Backlog overflow** (the server answers `+FULLRESYNC`): rebuild into the existing tables without dropping them:
  1. Set `epoch = E+1` and `resync_in_progress = true` (committed).
  2. Stream every filtered key from the new shadow as upserts tagged with the new epoch. A `value_hash` column skips rewriting rows that didn't change, which saves Postgres WAL. Commit in chunks.
  3. In a final transaction, `DELETE … WHERE epoch < E+1`, set `offset`, and clear `resync_in_progress`.
  4. Then stream normally.

  Readers see a copy that may be mixed but never loses a live key, and the state row tells them a resync is running. A crash mid-resync starts a new resync, and the sweep cleans up.
- **Filter change**: `filter_hash` differs at startup, so the sink runs the same rebuild from its **local shadow** with no server involvement.
- Guarantee: effectively-once for transactional targets (Postgres, SQLite, MySQL). At-least-once with `(key, offset)` for consumers to dedupe on non-transactional targets (Kafka without transactions, Cassandra).

Rejected:
- Truncate-and-reload: `TRUNCATE` blocks readers for the whole reload.
- Table swap by rename: Postgres views bind to the old table's OID, so user views would silently point at stale data.
- State in a local file only: the file and the database could disagree after a crash.

## 3. SQL data model

**MVP: one generic table plus the state table.** Analysts query values with `value->>'field'` until typed, per-prefix tables arrive in phase 2, where they are opt-in.

`dc_keys` (the table name prefix is configurable, one sink per schema):

| column | notes |
|---|---|
| `db` int, `key` bytea | primary key; keys are binary-safe |
| `key_text` text | the key if it is valid UTF-8, else NULL (indexed for `LIKE 'user:%'`) |
| `type` text | string, list, set, zset, hash, stream |
| `value` jsonb (SQLite: JSON text) | post-image, see below |
| `str_value` bytea | raw bytes for strings |
| `num_value` double precision | set when a string parses as a number (counters) |
| `size` bigint | STRLEN / LLEN / SCARD / ZCARD / HLEN / XLEN |
| `truncated` bool | value omitted because it exceeds `max-value-bytes` |
| `expires_at` timestamptz NULL | absolute expiry from the shadow |
| `epoch`, `updated_offset`, `updated_at`, `value_hash` | bookkeeping |

How each type maps into `value`:
- String: JSON string if valid UTF-8, else `{"$b64":"…"}`. The same escape applies to any binary member, field or element.
- Hash: JSON object `{field: value}`.
- Set: sorted JSON array.
- Zset: array of `[member, score]` in score order. Scores of ±inf are written as the strings "inf" and "-inf".
- List: JSON array in order.
- Stream (phase 2): `{"last_id":…, "length":…}` in the generic table. Entries go to a member table. Consumer groups are not copied.

Large collections: `max-value-bytes` defaults to 16 MiB; bigger values get `truncated=true` with `size` still set. For big hashes, sets, zsets and streams, phase 2 adds **member tables** chosen per prefix: `dc_hash_fields(db,key,field,value)`, `dc_set_members(db,key,member)`, `dc_zset_members(db,key,member,score)`, `dc_stream_entries(db,key,ms,seq,fields jsonb)`. Common commands give row deltas directly:
- HSET, HDEL, SADD, SREM, ZADD, ZREM, ZINCRBY (new score read from the shadow), XADD, XDEL.
- Any other command on a member-table key makes the sink rewrite that key's rows from the shadow (delete plus COPY).
- Lists stay whole-value only: indices shift on every push, so member rows make no sense.

**TTL**: the sink never expires anything by clock. `expires_at` comes from the shadow, and the master's `DEL` (active or lazy expiry) removes the row. The sink also creates a view `dc_live_keys` (`expires_at IS NULL OR expires_at > now()`) to cover the delay before the DEL arrives.

**Filters**, applied only at output; the shadow always holds everything, because cross-key commands (SINTERSTORE, RENAME, COPY) read excluded keys:
- `include`/`exclude` globs with Redis glob semantics (reusing `ds` glob).
- `dbs` list.
- Phase 2: per-prefix rules, for example `table users match "user:*" type hash`, which maps fields to typed columns (`age int`, `email text`) with an `extra jsonb` column for unknown fields and a `cast-error` policy (null or skip). Typed tables are what analysts actually want. They are opt-in because the mapping is user-specific.

Barrier events: FLUSHDB becomes `DELETE WHERE db=?`, FLUSHALL becomes a delete-all, and SWAPDB becomes a db-swap `UPDATE`. Each one forces a cut so it is ordered correctly against key changes.

Rejected: per-type tables as the default. Every type would need its own schema and migrations before any analyst has asked for them. The generic table answers "what is in the cache" with one join-free query, and member tables or typed tables can be added per prefix where they pay off.

## 4. Throughput, back-pressure, lag

Pipeline: **reader** (socket to shadow apply, at network speed) → **dirty set** (db+key, coalesced) → **cut** (at a unit boundary, the apply loop pauses briefly, encodes the post-images of dirty keys, and swaps the set) → **writer** (one driver transaction per cut, including the state row).

- Cuts trigger every `batch-interval` (default 200 ms), at `batch-keys` (10k), or at `batch-bytes` (32 MiB), whichever comes first. One cut is in flight; the next accumulates meanwhile. When the database is slow, cuts simply get bigger and fewer, which is group commit by construction. SQL lag of about a second is the target; there is no "commit within N ms" option.
- Postgres writes go through COPY into a temp table, then `INSERT … ON CONFLICT` and `DELETE … USING`. SQLite writes use WAL mode, `synchronous=NORMAL`, and one transaction with prepared statements per cut.
- **Back-pressure never reaches the server.** The shadow apply doesn't depend on the database. The dirty set is bounded by the number of keys, not by the write rate. Memory is the shadow plus at most two cuts. The server's 256 MiB limit is hit only if the sink process itself stalls (GC pause, CPU starvation, a frozen host). Then the server drops the sink as it would any replica, and the sink reconnects: PSYNC if the backlog still covers the gap, else a full resync.
- When the database is down, the writer retries with backoff while the reader keeps the shadow current. When the database comes back, the first cut contains every key touched during the outage. So an outage costs one large batch, not a resync.
- Operational advice for the docs: set `repl-backlog-size 64mb` on the server the sink attaches to, because 1 MiB forces a full resync after almost any sink restart. The server default stays 1mb, the same as Redis. Attach to a replica so the master never builds a full-sync snapshot for the sink, since that snapshot is held in master memory.

**Lag and visibility**:
- The sink sends `REPLCONF ACK` with its *shadow* offset, so the server's view of lag reflects the stream.
- It reports *SQL* lag itself: `stream_lag_bytes`, `sql_lag_bytes`, `sql_lag_seconds` (age of the oldest uncommitted change), batch sizes and durations, resyncs, and database errors. These go to a stdlib HTTP endpoint (Prometheus text and JSON, off by default, loopback by default) and to `dc_sink_state.updated_at`.
- **Sinks are distinguishable.** `REPLCONF capa sink` marks the connection. Sinks are excluded from `connected_slaves`, `ROLE`, `WAIT`, and any min-replicas counting, because a sink must never make WAIT appear satisfied or block it. INFO replication gains `connected_sinks:N` and `sink0:name=…,ip=…,state=…,offset=…,lag=…`; both appear only while at least one sink is attached, so a server without sinks prints exactly the Redis field set. Redis replicas never send `capa sink`, so Redis-visible behaviour is unchanged. Showing sinks on the web console's Replication page is later work.

## 5. Driver interface and dependencies

```go
type Driver interface {
    Open(ctx context.Context, cfg map[string]string) error
    Capabilities() Caps                   // Transactional, MemberTables, Barriers
    Migrate(ctx context.Context) error    // idempotent, versioned
    LoadState(ctx context.Context, sink string) (State, bool, error)
    Apply(ctx context.Context, b *Batch) error          // atomic with b.State when Transactional
    BeginResync(ctx context.Context, st State) (Resync, error)
    Close() error
}
type Resync interface {
    Put(ctx context.Context, changes []Change) error
    Finish(ctx context.Context, st State) error   // sweep epoch < st.Epoch, set offset
}
type Batch struct { State State; Barrier *Barrier; Changes []Change }
type Change struct {
    DB int; Key []byte; Op Op /* Upsert|Delete */; Type ValueType
    Value Value           // decoded post-image (typed, not JSON) plus Size, Truncated
    ExpireAt int64        // ms, 0 = none
    Members *MemberDelta  // set only when a member-table rule matched
    Offset int64
}
```

- Drivers register at compile time (`sinkcore.Register("postgres", New)`) from packages linked by `cmd/distcache-sink`. Heavy future drivers (Kafka, Cassandra, ClickHouse) sit behind build tags so the default binary stays small. Values reach a driver already decoded, so drivers never see DCSNAP or RESP.
- **Postgres: `github.com/jackc/pgx/v5`** (native protocol, COPY, pure Go, actively maintained). `lib/pq` is in maintenance mode and has no fast COPY path.
- **SQLite: `modernc.org/sqlite`** (pure Go, no cgo), so `make dist` keeps cross-compiling every OS and architecture and the container image stays static. `mattn/go-sqlite3` is faster at bulk writes but needs cgo and a C toolchain per target. `ncruces/go-sqlite3` (wasm) is a valid alternative to revisit if modernc's speed matters.
- Later: `go-sql-driver/mysql`; `apache/cassandra-gocql-driver` (non-transactional: state row written after data, giving at-least-once); `twmb/franz-go` for Kafka (pure Go, supports transactions, so offsets can commit atomically with records; one record per change, keyed by db+key, tombstone on delete, so a compacted topic becomes a key-value copy); `ClickHouse/clickhouse-go/v2` (ReplacingMergeTree on `updated_offset`).
- None of these enter the root `go.mod`. CI checks this (root `go.mod` has no `require`).

## 6. Security

- **Source**: the sink sends `AUTH [user] password` before REPLCONF. The password comes from `--source-password-file` or the `DISTCACHE_SINK_SOURCE_PASSWORD` env var, never from a plain flag (flags show up in `ps`). DistCache has only the `default` user today (ACL SETUSER is not supported), so the sink uses the `requirepass` password; a dedicated user allowed only `PSYNC`, `REPLCONF`, `AUTH` and `PING` becomes the recommendation once ACL users exist. Protected mode means a sink on another host needs `requirepass`, which is the right default.
- **TLS to source**: comes later, when the server supports it. Add `--source-tls`, `--source-ca` and `--source-insecure` then. Until then, document running over a private network or tunnel.
- **Target**: DSN from `--target-dsn-file` or an env var. Passwords inside the DSN are redacted from every log line, error and the metrics endpoint: parse the DSN, then log only host, port, database and user. Tests assert that the password never appears in logs.
- **Encryption at rest** (being built on the `encryption-at-rest` branch):
  - Encryption covers files, so the replication stream is unaffected. The sink creates two new at-rest copies.
  - `sink.dcs` adopts the same encryption mechanism and key source as server snapshots once encryption at rest lands; this is easy because `sinkcore` is in the root module. Until then `sink.dcs` is plaintext, and the docs say so.
  - The SQL copy is plaintext unless the database encrypts it. Encrypting it is the database's job, and the docs say this plainly.
  - If the stream or DCSNAP payloads get encrypted later, `sinkcore` uses the same root-module code, so no driver changes are needed. The sink needs the key, so treat it as a key holder.

## 7. Rebuild path (restore from SQL)

Recommendation: **yes, but narrow, and in phase 3.** `distcache-sink restore --target-dsn … --to host:port [--include …] [--replace] [--dry-run]` reads `dc_keys` and writes keys back with pipelined commands (SET, HSET, SADD, ZADD, RPUSH, then PEXPIREAT).
- Skips rows that have already expired and rows with `truncated` set (reported in the summary).
- Refuses a non-empty target unless `--replace` is given.
- The result is as fresh as `dc_sink_state.offset`.
- It is lossless for strings, hashes, sets, zsets and lists. Streams lose consumer groups.

Not in scope: point-in-time restore, partial merges into a live server, reading member or typed tables (generic table only), and a lossless `dump bytea` column (it would cost about twice the storage; not planned now).

Cheaper path to document first: `sink.dcs` is a DCSNAP file, so `distcache-server` can load it directly as `dump.dcs` (the sink's replid and offset go in an aux record, and the server's loader ignores aux records it does not know). The primary recovery path stays AOF, snapshots and replicas.

## 8. Testing

- **Unit** (root, `src/internal/sinkcore`):
  - JSON value encoding, including the binary escape, inf scores and ordering.
  - Glob, db and prefix filters.
  - Cut boundaries never fall inside MULTI/EXEC.
  - Dirty-set coalescing.
  - Barrier ordering.
  - Checkpoint write and load.
  - DSN redaction.
  - Fuzz the stream applier against the jsonl driver.
- **Integration** (root): an in-process server via `testutil.StartServer` with sinkcore and the jsonl driver.
  - For each command family, run writes, then compare the sink's final image against `DUMP` of every key on the server. This is the core correctness oracle and catches post-image gaps for new commands.
  - Partial resync after a forced disconnect.
  - Full resync after backlog overflow with a tiny `repl-backlog-size`.
  - Sink excluded from WAIT, ROLE and connected_slaves.
- **Integration** (`src/sink` module): the Postgres driver against the Postgres named by `SINK_PG_DSN` (Postgres in Docker on the test server). Locally the Postgres tests skip when `SINK_PG_DSN` is unset; in CI (`CI=true`) an unset `SINK_PG_DSN` fails them, and CI sets it. The SQLite driver runs always, in a temp file.
  - Migrations are idempotent.
  - Replaying a batch is a no-op.
  - Crash between data and state is impossible (kill mid-transaction, then verify).
  - Resync sweep.
- **Functional**: root `src/test/functional` covers the server side (a sink next to a normal replica, WAIT and INFO) with the jsonl driver; `src/sink/test/functional` runs scenarios such as session store, leaderboard and counters mirrored to SQLite and Postgres, then queried as an analyst would.
- **E2E** (`src/sink/test/e2e`): process level. Build both binaries. Cases: server kill and restart, sink kill -9 and restart (PSYNC from the checkpoint), Postgres down for 30 s while writes continue (shadow stays current, one big catch-up cut), and attaching to a replica (chained).
- **Load** (`src/sink/test/load`, `//go:build load`): a sustained write mix with `LOAD_*` knobs.
  - Assert invariants: no full resync during the run, final SQL equals server state, and `sql_lag_seconds` stays under a threshold (`LOAD_SINK_LAG_MAX`).
  - Run once with an artificially slow database (`pg_sleep` trigger) to prove that server p99 does not move.
  - Throughput numbers come from the controller on the remote test server, reported as measured.
- **Smoke** (`src/sink/test/smoke`, `//go:build smoke`): `make test-smoke` also runs it. Against a local build it always runs; against `SMOKE_ADDR` it runs when `SMOKE_SINK=1`. It starts the sink with SQLite against the target, writes a key, and polls SQL until it appears.

## 9. Docs and phased plan

Docs to write:
- `docs/guides/NN-sink.md`: what it is, quick start with SQLite and Postgres, config reference, filters, schema reference with example queries, lag metrics, resync behaviour, sizing (memory equals the dataset; the backlog-size advice), security (including "the SQL copy is a plaintext copy").
- A section in `docs/architecture.md` and a replication diagram update.
- `INFO` field additions in `docs/redis-compatibility.md`.
- `deploy/` examples: systemd unit, Docker compose with Postgres, Kubernetes sidecar or Deployment.
- `docs/testing.md` additions.

Phases:
- **Phase 1 (MVP)**, in two parts:
  - Root module, stdlib: headless apply mode with the change hook; `REPLCONF capa sink`/`sink-name`, plus the WAIT, ROLE and INFO exclusions; `sinkcore` with PSYNC client, shadow, cuts, checkpoint, filters, metrics and the jsonl driver; the DUMP-oracle integration tests.
  - `src/sink` module: `distcache-sink run`, Postgres and SQLite drivers, the generic table for strings, hashes, sets, zsets and lists (streams stored as metadata only), include/exclude/db filters, resume, full-resync rebuild, the live-keys view, docs, and `make dist` plus the image.
- **Phase 2**: streams (entries table), member tables per prefix, typed per-prefix tables, `max-value-bytes` tuning, a resync `swap` mode for readers who need atomicity, sinks on the web console's Replication page.
- **Phase 3**: `distcache-sink restore`, TLS to the source once the server has it.
- **Phase 4**: MySQL, Kafka (franz-go), ClickHouse, Cassandra.

## 10. Decisions (approved 2026-12-04)

1. **Shadow**: a full in-memory shadow is accepted. The sink needs as much RAM as the dataset, like a replica.
2. **Attach point**: attaching to a replica is the documented default. The sink docs recommend `repl-backlog-size 64mb` on the server it attaches to; the server default stays 1mb, the same as Redis.
3. **Freshness**: 200 ms batching with SQL lag of about a second is enough. There is no "commit within N ms" option.
4. **Data model**: the MVP ships the generic `dc_keys` table only. Typed per-prefix tables are phase 2.
5. **Server visibility**: `connected_sinks` and `sinkN:` lines in INFO replication are accepted (printed only while a sink is attached). Showing sinks on the web console's Replication page is later work.
6. **Restore**: restore from SQL is phase 3. There is no lossless `dump` column.
7. **Encryption**: `sink.dcs` uses the same key source as encryption at rest (being built on the `encryption-at-rest` branch) once that lands; until then `sink.dcs` is plaintext and the docs say so. Encrypting the SQL copy is the database's job.
8. **Targets**: one target per sink process.
9. **Release**: `src/sink` ships as release binaries and a container image. `go install` support is not required for now.
