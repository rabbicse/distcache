# Write-behind sync from DistCache to a database (`distcache-sync`)

**Status: DRAFT, not approved.** Written 2026-12-04 for review. Nothing in
this document has been built, and every number marked *to be measured* is
unknown until it is measured. The only measured number quoted here comes from
[docs/benchmarks.md](../../benchmarks.md).

What the user decided: write-behind (DistCache to a database), built as a
**separate companion program**, Postgres first, MongoDB second. Since then the
user asked about Cassandra and "anything else", so the program gets a
pluggable target interface (§8). The user also set a binding rule: **DistCache
exists for performance, so a feature that might slow the server is skipped.**
Change capture (database to DistCache) is out of scope (§20). Every other
choice marked *(my call)* is Claude's and can be changed.

## 1. Intent

Teams put DistCache in front of a database, or use it as the only store for
data they later want to query with SQL, join with other tables, report on, or
keep longer than memory allows. Today they write that sync code themselves,
usually as dual writes in the application, which drift when one write fails.

`distcache-sync` is a separate process that **attaches to DistCache as a
replica**. It gets the whole keyspace once, then every write effect in order.
It writes the keys selected by rules in a config file into a database:
Postgres first, then MongoDB, Cassandra/ScyllaDB, MySQL/MariaDB, and a plain
change feed for anything else. The server does not change; it already speaks
the replication protocol that this program uses.

## 2. Performance budget

This section comes before everything else because it can veto the feature.

**Rule:** with sync off, the server pays nothing. With sync on, the server
pays only what it already pays for one replica, that cost is measured before
shipping, and the feature does not ship as designed if it fails the gate below.

### 2.1 Off costs nothing

- Off is the default: there is no server setting, because the server knows
  nothing about sync. A server with no `distcache-sync` attached runs exactly
  today's code.
- No existing server function changes. No new branch, check, counter or
  buffer goes on the command path, the propagation path
  (`propagate`, [propagate.go:75](../../../src/internal/server/propagate.go))
  or the replica stream loop
  (`streamFromMaster`, [replication.go:727](../../../src/internal/server/replication.go)).
- The only server-side addition is a small **embedding API** in a new file
  (§7.2). It is called only by `distcache-sync`. `distcache-server` never calls
  it, so the linker is expected to leave it out of the server binary (to be
  checked with `go tool nm` on the built binary).
- Check before merging: `scripts/bench-compare.sh old=master new=<branch>`
  shows pipelined and unpipelined `SET`/`GET` within the run-to-run spread of
  the same session, and `go list -deps ./src/cmd/distcache-server` is unchanged.

### 2.2 What one sync consumer costs the master (known and unknown)

To the master, `distcache-sync` is a replica. So the price of attaching it is
the price of a replica. That price has been measured, and it is high.

Measured on 2026-12-02 in Docker on an i7-4790, all server containers sharing
four hardware threads, `redis-benchmark` 8.4.8 on the other four, three rounds,
medians ([benchmarks.md, "Several nodes in Docker"](../../benchmarks.md#several-nodes-in-docker-2026-12-02),
table at benchmarks.md:306-310). Thousands of `SET`s per second on the master,
pipeline 16:

| Nodes | DistCache | Redis |
|---|---:|---:|
| 1 (no replicas) | 889 | 888 |
| 3 (2 replicas) | 228 | 666 |
| 5 (4 replicas) | 135 | 421 |

Without pipelining: 145 / 133 with no replicas, 100 / 114 with 2 replicas.
benchmarks.md:312-317 reads this as "the DistCache master keeps 26% of its
single-node rate with 2 replicas", and names the master's hand-off of the
write stream to replica connections as the likely cause. Two caveats from that
setup: the replica containers shared the master's four threads, so part of the
drop is CPU taken by the replicas; and there is **no measurement with exactly
one replica**.

Where the cost comes from, read from the code:

1. **The propagation lock.** Until the stream has a consumer, `propagate`
   returns without taking `p.mu`
   ([propagate.go:45-53, 75-77](../../../src/internal/server/propagate.go)).
   The first full sync sets `everActive`
   ([replication.go:340](../../../src/internal/server/replication.go)) and it
   is never cleared. After that every write on every shard serializes on one
   mutex. If AOF is already on, this cost is already paid.
2. **Copy per consumer.** Every encoded effect is copied into the backlog and
   appended to each replica's buffer (`feedLocked`,
   [propagate.go:121-135](../../../src/internal/server/propagate.go);
   `enqueue`, [replication.go:99-112](../../../src/internal/server/replication.go)),
   then written by a sender goroutine.
3. **Full sync.** The snapshot is built in an in-memory `bytes.Buffer`
   ([replication.go:337-338](../../../src/internal/server/replication.go)),
   so a full sync costs the master memory equal to the encoded dataset, plus
   copy-on-write work while writers run. Every unnecessary full sync of
   `distcache-sync` is a spike on the master; §10.5 is built to avoid them.
4. **A slow reader.** The master buffers up to 256 MiB per replica before it
   drops it (`replicaOutputLimit`,
   [replication.go:97](../../../src/internal/server/replication.go)). The
   design keeps that buffer near empty by reading the stream at memory speed
   regardless of how slow the database is (§10.2).

What one consumer costs is **to be measured**. Gate 2 below decides it.

### 2.3 The pass/fail gate (proposed; open question 1)

All runs: `scripts/bench-cluster.sh`-style setup on the Linux test host,
`distcache-sync` on cores or a machine **separate** from the master, with a
null target (accepts every batch at once) so the database is not what is
measured. Three rounds, medians, raw output committed under `bench/results/`.
Also report, without a gate, the same run with `distcache-sync` sharing the
master's cores, because that is how many people will deploy it.

| Gate | Measures | Pass if |
|---|---|---|
| 1. Off | `bench-compare.sh` master vs branch, no consumer | within the same session's run-to-run spread |
| 2. Attached to the master | pipelined `SET` on the master with `distcache-sync` attached vs the same master with nothing attached | at least **80%** of the no-consumer rate |
| 3. Same as a replica | pipelined `SET` with `distcache-sync` attached vs with one ordinary DistCache replica attached | at least **95%** of the one-replica rate |
| 4. Latency | unpipelined `SET` p99 on the master, attached vs not | at most **1.10×** |
| 5. Attached to a replica | master `SET` rate with replica + `distcache-sync` on that replica vs replica alone | at least **97%** |
| 6. Master buffer | peak bytes queued for `distcache-sync` on the master during gate 2 | under **1 MiB** |

If gate 2 or 4 fails, **attaching to the master does not ship.** Given the
measured 26% with two replicas, gate 2 is likely to fail today; the fix
belongs to the replication fan-out work that benchmarks.md already lists as
next, not to this feature. If gate 5 passes, the feature may ship in
**attach-to-a-replica mode only**, which adds nothing to the master beyond the
replica the user already runs (chained replicas forward the stream verbatim,
[replication.go:35](../../../src/internal/server/replication.go), `feedRaw`
at [propagate.go:108](../../../src/internal/server/propagate.go)). If gate 5
also fails, the feature does not ship as designed.

### 2.4 Where the work happens

All decoding, key tracking, batching, database I/O, retries and dead-lettering
run in `distcache-sync`. The server only does what it does for any replica.
Approaches that add work to the server's command path (for example a server
hook that emits changed keys, or server-side triggers) are rejected (§6).

## 3. Goals, non-goals, anti-goals

**Goals**
- Keep a database in step with DistCache for keys chosen by rules: full copy
  first, then every change, in order.
- Survive restarts of either side without a full copy when the replication
  backlog still covers the gap; fall back to a full resync safely when it does not.
- Effectively-once on databases with transactions (Postgres, MySQL, MongoDB
  replica sets); at-least-once with per-key monotonic writes elsewhere.
- One small target interface so new databases are adapters, not rewrites.
- Lag visible in numbers: bytes and seconds behind, on a status page.
- Secrets never in argv; TLS to the database by default off-loopback.
- Root module stays standard library only; the server gains no dependency.

**Non-goals (this design)**
- Database to DistCache (change capture, cache invalidation). §20.
- Write-through (the client's write waits for the database).
- Syncing pub/sub messages, Lua function libraries, or stream consumer-group
  state (groups, PEL); stream entries are synced.
- Running inside the server process.
- Windows (the project defers Windows).

**Anti-goals (things this must never do)**
- Slow the server when sync is off, or add work to its command path when on.
- Change any existing reply, or add server config that exists only for sync.
- Silently skip a change it did not understand. Unknown effects stop the sync
  with a clear error (§13.4).
- Let the database fall behind silently. Lag and errors are always visible.
- Read passwords from argv or log them.

## 4. How a replica attaches today

`distcache-sync` follows the replica side of DistCache's own code, so this is
the contract it relies on.

**Handshake** (`syncWithMaster`,
[replication.go:560-675](../../../src/internal/server/replication.go)):
optional `AUTH <masterauth>` (577-585), `PING` (586-592), `REPLCONF
listening-port <port>` (593), `REPLCONF capa eof capa psync2` (596), then
`PSYNC <replid> <offset>` (608). A fresh replica sends `PSYNC ? -1`; a
returning one sends its cached replication ID and `processed_offset + 1`
(599-607).

**Master decision** (`cmdSync` 270-295, `attachReplica` 301-378): partial
resync when the ID matches (or the previous ID up to `second_repl_offset`) and
the offset is inside the backlog (310-311); the master replies `+CONTINUE
<replid>` and sends the missing bytes. Otherwise `+FULLRESYNC <replid>
<offset>` (358), then `$<len>\r\n` and the snapshot as one bulk payload (no
EOF-marker mode), then the live stream.

**Snapshot** is DCSNAP ([codec.go:18-41](../../../src/internal/storage/codec.go)):
`"DCSNAP" version {record} 0xFF crc64`, records select a DB (0xFE), carry an
optional absolute expiry in ms (0xFD), an aux record (0xFC, used for function
libraries, [persistence.go:80-92](../../../src/internal/server/persistence.go)),
or a typed key: string, list, set, zset, hash (with per-field expiry,
codec.go:128-135), stream (entries, last ID, groups, PEL; codec.go:144-180).
`storage.DecodeWithAux` (codec.go:417) decodes it and checks the CRC.

**Stream** is RESP commands from the single ordered propagation stream
([propagate.go:22-27](../../../src/internal/server/propagate.go)): `SELECT`
when the DB changes, `MULTI`/`EXEC` around any unit of more than one command
(propagate.go:82-103; Lua scripts and transactions arrive this way, effects
not scripts), effects rewritten to be deterministic (relative expiry becomes
`PEXPIREAT`, [cmd_keys.go:127](../../../src/internal/server/cmd_keys.go); `SET
… PXAT`, [cmd_string.go:162](../../../src/internal/server/cmd_string.go);
`INCRBYFLOAT` becomes `SET … KEEPTTL`, cmd_string.go:557), and expired keys as
`DEL` ([dispatch.go:571-576](../../../src/internal/server/dispatch.go),
[expire.go:145](../../../src/internal/server/expire.go)). It also carries
`PING` every 10 s while replicas are attached (replication.go:219-233),
`REPLCONF GETACK *` during `WAIT` (417-423), and `PUBLISH`
([pubsub.go:301](../../../src/internal/server/pubsub.go)).

**Offsets** count every byte of the stream, including `PING` and `REPLCONF`
(the replica feeds `REPLCONF` into its offset before answering `GETACK`,
replication.go:775-780). The backlog is circular and 1-based like Redis
(replication.go:40-80); its default size is 1 MiB (`repl-backlog-size`,
[config.go:271](../../../src/internal/config/config.go)).

**Acks**: the replica sends `REPLCONF ACK <offset>` every second
(replication.go:741-751, `sendAck` 714-725) and on `GETACK`. The master
stores it per replica (`cmdReplconf` 237-268, `serveReplica` 388-405) and
shows it in `INFO replication` as `slaveN:…offset=…,lag=…` (825-871). `WAIT`
counts replicas whose acked offset reached the target (`waitReplicas`,
408-453); `WAITAOF` uses the same count
([cmd_server.go:1399](../../../src/internal/server/cmd_server.go)).

**The replication ID is random per process** (replication.go:169), so a master
restart always means a full resync for its replicas, and for `distcache-sync`.

## 5. Can a separate module import `src/internal/...`?

Go's `internal` rule is checked on import paths, not on module boundaries: a
package under `github.com/rabbicse/distcache/src/internal/` may be imported
by any package whose path starts with `github.com/rabbicse/distcache/src/`.
The e2e suite proves this: its module is
`github.com/rabbicse/distcache/src/test/e2e`
([src/test/e2e/go.mod:1](../../../src/test/e2e/go.mod)), it resolves the root
module through `replace github.com/rabbicse/distcache => ../../..` (go.mod:5),
and it imports `src/internal/config` and `src/internal/server`.

So the companion has two homes:

- **Inside the root module**, as `src/cmd/distcache-sync`. Allowed to import
  every internal package, and must then be standard library only.
- **A separate module** such as `github.com/rabbicse/distcache/src/sync`.
  Also allowed to import internal packages, and may take third-party database
  drivers without touching the root `go.mod`. Costs: the `replace` directive
  makes it buildable only from a checkout (no plain `go install …@version`
  from outside), internal packages have no API stability, and the release and
  Docker builds gain a second module.

## 6. Approaches

### A. Mirror replica, root module, standard library only (recommended)

`distcache-sync` lives in the root module. It reads the replication stream
itself and keeps an in-process **mirror**: a DistCache keyspace built with
DistCache's own code (through the embedding API, §7.2) that applies every
effect exactly as a real replica would. For each effect it records which keys
changed. At each batch cut it reads those keys' **current state** from the
mirror and writes that state to the database (upsert or delete). Database
clients are written by hand on the standard library.

- **Correct by construction.** About 105 commands carry the `write` flag in
  [commands.go](../../../src/internal/server/commands.go) (count of `"write`
  in the table), plus Lua effects inside `MULTI`/`EXEC`. The mirror runs the
  same handlers, so `ZUNIONSTORE`, `SORT … STORE`, `LMOVE`, `GETEX`,
  `RESTORE` and anything added later need no translation code.
- **State, not operations.** Writing the key's state makes replays idempotent
  and coalesces bursts (a thousand `HINCRBY`s on one key in one batch is one
  write).
- **Never blocks the master.** The mirror applies at memory speed. A slow or
  down database only grows the set of dirty keys, which is bounded by the
  number of distinct keys, not by write volume.
- **Costs:** memory equal to the whole dataset (all keys, because a synced key
  can be computed from unsynced ones, e.g. `SUNIONSTORE`); write
  amplification when one field of a large hash or list changes (§9.6); hand-
  written protocol clients (effort in §17).
- **Server change:** one new file of exported functions, not called by the
  server (§7.2).

### B. Mirror replica in a separate module with third-party drivers

Same core as A, in its own module (§5), with `pgx`, the official MongoDB
driver and `gocql`. Much less protocol work and mature auth, TLS and failover
handling (Mongo replica-set discovery, Cassandra token-aware routing). Costs:
a dependency tree to vet and update, a second module tied to internal packages
by `replace`, and a split from the project's standard-library character. The
target interface (§8) keeps this open: a driver-backed adapter can be added
later in a separate module without changing the core.

### C. Stand-alone operation translator over RESP

No internal imports. It parses RESP itself, decodes DCSNAP itself, and turns
each command into database statements (`HSET` becomes an upsert of one row).
Fully decoupled and the smallest writes, but it must reimplement the semantics
of every write command and keep up with every new one. Commands that read
other keys (`SINTERSTORE`, `ZRANGESTORE`, `COPY`, `RENAME`) need state it does
not have, so it would end up reading from the master (`DUMP`), which puts work
back on the server. **Rejected:** high divergence risk, and the read-back
variant breaks the performance rule.

Also rejected: a server-side hook that publishes changed keys, and keyspace
notifications as the change source. Both add work to the command path, and
notifications are lossy (fire-and-forget pub/sub) with no offset to resume
from.

**Recommendation: A.** It keeps the server untouched, reuses DistCache's own
command semantics, and stays standard library only. Start with Postgres and
the change feed, whose clients are the smallest. If the MongoDB or Cassandra
clients prove too risky (topology and failover are the hard parts), fall back
to B for that one adapter only (open question 3).

## 7. Architecture

### 7.1 Pipeline

```
DistCache (master or replica)
   │ PSYNC, snapshot, RESP stream            ▲ REPLCONF ACK <committed offset>
   ▼                                         │
 link ──► applier ──► mirror (embedded keyspace, single writer)
             │ dirty (db,key) set, structural ops, offset
             ▼
          batcher ── cut ──► planner (reads key state from mirror, applies rules)
                                  │ Batch{Changes, End Position}
                                  ▼
                              target adapter ──► database
                                  │ committed Position
                                  ▼
                       ack + checkpoint + status page
```

- **link** speaks the replica side of §4: handshake, `PSYNC`, snapshot, then
  `ReadCommand` in a loop, counting every byte for the offset. It answers
  `GETACK` with the committed offset (§15). It sends `REPLCONF
  listening-port 0` so `ROLE`/`INFO` show it is not a serving replica.
- **applier** (one goroutine) applies each command to the mirror and records
  dirty keys, using the command's key positions plus the special cases in
  §10.1. It never waits on the database.
- **batcher** cuts a batch on size, delay, a structural op, or a checkpoint,
  never inside `MULTI`/`EXEC`.
- **planner** copies the current state of each dirty key from the mirror at
  the cut (the applier pauses for the copy), filters by rules, and builds the
  change list.
- **target** writes the batch and stores the position (§8).

### 7.2 The embedding API (the only server-side code)

A new file, `src/internal/server/embed.go`, exports what the companion needs.
It wraps existing functions and changes none of them:

| Function | Wraps |
|---|---|
| `NewEmbedded(cfg, log) *Server` | `New` ([server.go:130](../../../src/internal/server/server.go)) without `Start`: no listeners, no web console, no AOF, no snapshots, no expiry cycle, replica mode so reads ignore expiry |
| `(*Server).LoadSnapshot(io.Reader) error` | the body of `loadFromMaster` (replication.go:678-689) without the AOF rewrite |
| `(*Server).ApplyReplicated(args [][]byte) (errReply bool)` | `processCommand` with a master-flagged client, as `streamFromMaster` does (replication.go:729-787) |
| `(*Server).ReadKey(db int, key string, fn func(*storage.Entry))` | shard read lock and lookup without expiry |
| `(*Server).ForEachKey(db int, fn func(key string, *storage.Entry) bool)` | shard-by-shard walk, for full sync and `SWAPDB` |
| `CommandKeys(args [][]byte) (keys []string, ok bool)` | the key positions and `KeysFunc` of the command table |

None of it is reachable from `distcache-server` (gate 1 checks this).

## 8. The target interface

```go
// Package target defines what a database adapter implements.
package target

// Position is a point in the replication stream. Generation increases on
// every full resync, so positions from different master runs never compare
// equal.
type Position struct {
	ReplID     string
	Offset     int64
	Generation uint64
}

type Op uint8

const (
	OpUpsert   Op = iota // write the key's full state
	OpDelete             // key gone (DEL, expiry, RENAME source, type change)
	OpFlushDB            // FLUSHDB
	OpFlushAll           // FLUSHALL
)

// Change is one key's new state, or a structural operation.
type Change struct {
	Op       Op
	DB       int
	Key      []byte
	Rule     *Rule // where it goes (table, collection, columns)
	Value    Value // typed: String, Hash, List, Set, ZSet, Stream
	ExpireAt int64 // unix ms, 0 = no expiry
}

// Batch is applied in order; End is the stream position after it.
type Batch struct {
	Start, End Position
	Changes    []Change
}

type Capabilities struct {
	AtomicPosition bool // Apply stores End in the same transaction as the data
	NativeSwapDB   bool // optional optimization, see §9.5
}

type Target interface {
	// Open connects, checks or creates the schema, and returns the stored
	// position (zero if none).
	Open(ctx context.Context) (Position, error)
	// Apply writes b.Changes in order and stores b.End. If it returns an
	// error, nothing or all of the batch may have been written; the caller
	// retries the same batch, and every write is idempotent.
	Apply(ctx context.Context, b *Batch) error
	// BeginFullSync and EndFullSync bracket a full resync of generation gen:
	// EndFullSync deletes everything in scope not written in gen, then
	// stores pos.
	BeginFullSync(ctx context.Context, gen uint64) error
	EndFullSync(ctx context.Context, gen uint64, pos Position) error
	// Health reports whether the database answers and the schema matches.
	Health(ctx context.Context) error
	Capabilities() Capabilities
	Close() error
}
```

An adapter that cannot store the position atomically still stores it after the
data. The core then uses per-key guards (§11) so replays cannot move a key
backwards.

## 9. What gets synced and how it is stored

### 9.1 Rules

Nothing is synced unless a rule matches (default skip, *my call*). Rules are
checked in order; the first match wins. A rule matches a DB number (or `*`), a
glob (DistCache's own glob matcher in `src/internal/ds`, the one `KEYS` uses),
and optionally a set of types. It names the destination and options.

Config is redis.conf style, like the server's own
([config.go](../../../src/internal/config/config.go)), *my call*:

```
source-host 10.0.0.12            # a replica, preferably (§2.3)
source-port 6379
source-password-file /run/secrets/distcache
state-dir /var/lib/distcache-sync
target postgres
target-url "postgres://sync@db.internal:5432/app?sslmode=verify-full"
target-password-file /run/secrets/pg
batch-max-keys 1000
batch-max-delay 100ms
on-error deadletter
status-port 7381                 # loopback only unless status-bind is set

rule db 0 match "user:*"    type hash          table users columns name,email,age key-prefix "user:"
rule db 0 match "session:*" type string,hash   table sessions
rule db 0 match "lb:*"      type zset          table leaderboards
rule db * match "*"         skip
```

Because changes are key states, rules compose with renames for free:
`RENAME user:1 tmp:1` turns into a delete of `user:1` and nothing for `tmp:1`
(not matched). A key whose type no longer matches its rule is deleted from the
target. Rules can change only with a full resync (the target's scope changes),
so `distcache-sync` stores a hash of the rules with the position and forces a
full resync when it differs.

### 9.2 Postgres (first)

Keys and members are binary in DistCache, so they are `bytea` (Postgres `text`
cannot hold NUL or invalid UTF-8). A rule may ask for `text`, and then a key
that is not valid UTF-8 is a per-key error (§13.3).

Default "generic" layout (schema `distcache`, created by `distcache-sync
migrate`, not at run time):

| Table | Columns | Holds |
|---|---|---|
| `keys` | `db int, key bytea, type text, expire_at timestamptz null, gen bigint, PK(db,key)` | every synced key; TTL lives here |
| `strings` | `db, key, value bytea, PK(db,key)` | string values (optional `value_text`/`value_json` by rule) |
| `hashes` | `db, key, field bytea, value bytea, field_expire_at timestamptz null, PK(db,key,field)` | hash fields with per-field TTL (HPEXPIREAT) |
| `lists` | `db, key, idx int, value bytea, PK(db,key,idx)` | list elements by position |
| `sets` | `db, key, member bytea, PK(db,key,member)` | set members |
| `zsets` | `db, key, member bytea, score float8, PK(db,key,member)`, index `(db,key,score)` | sorted sets |
| `stream_entries` | `db, key, id_ms bigint, id_seq bigint, fields bytea[], PK(db,key,id_ms,id_seq)` | stream entries (field/value pairs flattened, duplicates allowed) |
| `sync_state` | `name text PK, replid text, offset bigint, gen bigint, rules_hash text, updated_at timestamptz` | the position |
| `dead_letter` | `db, key, offset, gen, error text, at timestamptz` | keys that failed permanently |

All collection tables reference `keys(db,key)` with `ON DELETE CASCADE`, so
an `OpDelete` is one `DELETE FROM keys`. A view `live_keys` filters
`expire_at IS NULL OR expire_at > now()`, because a key may have passed its
expiry on the master before the `DEL` arrives.

**Mapped tables:** a rule with `table users columns name,email,age` writes a
hash into the user's table: the key (minus `key-prefix`) goes to the key
column, listed fields to columns (text parameters cast by Postgres to the
column types read from `information_schema` at start), and unlisted fields to
an optional `extra jsonb`. A cast failure is a per-key error.

**Writes per batch** (one transaction): for each `OpUpsert`, upsert `keys`,
then replace the collection rows (`DELETE … WHERE db=$1 AND key=$2`, then
batched `INSERT`, or `COPY` above a size threshold, *to be measured*); for
streams, append only new IDs when the planner knows the change was `XADD`
(§9.6). `OpFlushDB` deletes `WHERE db=$1` in scope; `OpFlushAll` all in
scope. Finally `UPDATE sync_state`, then `COMMIT`.

**MySQL / MariaDB:** the same SQL shape. Differences: `VARBINARY`/`BLOB` keys
and an index-length limit (long keys get a `key_hash BINARY(32)` primary key
with the full key beside it), `INSERT … ON DUPLICATE KEY UPDATE`, InnoDB
transactions, so the position is stored atomically too. Effort is in §17.

### 9.3 MongoDB (second)

Default: database `distcache`, collection `keys`, one document per key:

```
{ _id: { db: 0, k: <string if valid UTF-8 and the rule allows, else BinData> },
  t: "hash", exp: ISODate | null, _off: <offset>, _gen: <gen>,
  v: <by type> }
```

| Type | `v` |
|---|---|
| string | BinData, or string by rule, or parsed JSON by rule |
| hash | array of `{f, v, exp}` (field names may contain `.` and `$`), or an object by rule when names are known safe |
| list | array |
| set | array |
| zset | array of `{m, s}` |
| stream | entries in collection `stream_entries`, `_id: {db, k, ms, seq}`; the key document holds metadata only |

TTL: `exp` as a Date. An optional TTL index (`expireAfterSeconds: 0`) lets
MongoDB delete expired documents itself (its TTL monitor runs about once a
minute), but the `DEL` from the stream deletes them anyway.

Size: a document is limited to 16 MB. A key bigger than that is a per-key error
in v1; an element-per-document layout is later work.

Position: document `{_id: "<name>"}` in `sync_state`. On a replica set or
sharded cluster, each batch is one multi-document transaction (ordered writes,
then the position, then `commitTransaction`), so atomic. On a standalone
server MongoDB has no transactions: writes are ordered, the position is written
last, and every upsert is guarded by `_off` (§11).

### 9.4 Cassandra / ScyllaDB

Cassandra has no multi-partition transactions, so the design puts each key in
**one partition** and leans on write timestamps.

```sql
CREATE TABLE distcache.kv (
  db int, key blob,
  type text static, expire_at timestamp static, str_value blob static,
  elem blob,              -- field, member, list index or stream ID, encoded to sort
  val blob, score double, elem_expire_at timestamp,
  PRIMARY KEY ((db, key), elem)
);
CREATE TABLE distcache.sync_state (name text PRIMARY KEY, replid text, offset bigint, gen bigint, ts_base bigint, rules_hash text);
```

Strings use the static columns only. Hashes, sets, zsets, lists and streams
use clustering rows. A zset is clustered by member, not score; queries by
score need a second table (`zset_by_score ((db,key), score, member)`), which
the rule can turn on.

**Timestamps from the stream.** Every write carries `USING TIMESTAMP T` with
`T = ts_base(gen) + (offset − gen_start_offset)`. `ts_base` is chosen when a
generation starts as `max(now in µs, last T + 1)` and stored in `sync_state`,
so T never goes backwards across generations even though master offsets reset
when the master restarts. Cassandra keeps the cell with the highest timestamp,
so a replayed or reordered older write loses to a newer one. Replays are safe
and keys never move backwards. *To be validated in the integration tests,
including ScyllaDB.*

**Rewriting a key**: one `UNLOGGED BATCH` on one partition (atomic and isolated
within the partition): a partition delete `USING TIMESTAMP T-1`, then the
inserts `USING TIMESTAMP T`. (At equal timestamps a tombstone wins, hence
T-1; distinct batches are at least one RESP command apart in offset, so T-1
never equals an earlier batch's T.) `LOGGED` batches are not used: they would
add the batchlog round trip and still give no isolation across partitions.

**TTL** maps to `USING TTL <seconds>` from `expire_at − now`, rounded up.
Cassandra's limit is 20 years (630,720,000 s); longer expiries are written
without TTL and rely on the stream's `DEL`. A key whose expiry is already past
at write time is written as a delete.

**Position**: written to `sync_state` after every write of the batch has been
acknowledged at the configured consistency (default `LOCAL_QUORUM`). A crash in
between replays the batch, and timestamps make that harmless. Delivery is
**at-least-once, per-key monotonic**, and the final state is the same as
exactly-once. Readers can see part of a batch (other keys of the same batch
may not be written yet). Partition size: a huge collection is a huge partition
(guidance is to stay well under 100 MB); the planner reports keys above a
configured size.

### 9.5 Multi-DB, `SELECT`, `SWAPDB`

`db` is part of every key. `SELECT` in the stream only changes the applier's
current DB (§10.1). `SWAPDB a b` is a structural op: the batcher cuts before
and after it, and the core rewrites both databases' keys in scope from the
mirror (`FlushDB a`, `FlushDB b`, upsert every key of both). Postgres can do it
natively in one transaction (`UPDATE … SET db = CASE db WHEN a THEN b WHEN b
THEN a END`) when the rules do not depend on the DB number; that is
`NativeSwapDB`.

### 9.6 Large keys and deltas

Writing a key's full state on every change is simple and safe, but costly for
large collections (one `HSET` on a 100,000-field hash rewrites 100,000 rows).
v1 includes one fast path: when every change to a stream in a batch was `XADD`,
only entries after the last synced ID are inserted. Other deltas (`HSET`,
`SADD`, `ZADD`, `RPUSH`) are later work, using the command arguments the
applier already sees. Write amplification by key size is *to be measured* (load
suite, §19).

### 9.7 The change feed (anything else)

For databases without an adapter, and for users' own code: a stream of JSON
lines, one per change:

```json
{"gen":3,"offset":918273,"replid":"9f…","db":0,"key":"user:42","key_b64":null,
 "op":"upsert","type":"hash","value":{"name":"Ada"},"expire_at":null}
```

Binary-unsafe keys and values use `*_b64` fields. Outlets:

- **file**: appended and fsynced per batch, rotated by size; position stored
  in a side file after the fsync.
- **stdout**: for piping into another process; position stored after write.
- **HTTP webhook**: `POST` of a batch as a JSON array, header
  `Idempotency-Key: <gen>:<end offset>`, retried until 2xx; position stored
  after.

All three are at-least-once; consumers deduplicate by `(gen, offset)`, and
per-key order is preserved. **Kafka** is later work: a stdlib producer needs
the Kafka wire protocol, and an idempotent or transactional producer for
anything better than at-least-once.

## 10. Ordering, batching, resuming

### 10.1 Applying the stream

The applier handles each command in stream order:

- `SELECT n`: current DB = n. `PING`, `REPLCONF`, `PUBLISH`, `FUNCTION`,
  `SCRIPT`: offset only, no keys.
- `MULTI` … `EXEC`: applied as usual; a batch is never cut inside one, so a
  transaction or Lua script lands in one database transaction where the
  target has transactions.
- `MOVE key n`: dirty `(db,key)` and `(n,key)`. `COPY src dst DB n`: dirty
  `(n,dst)`. (These are the cross-DB cases; the server itself touches watchers
  for them at [cmd_keys.go:392 and 441](../../../src/internal/server/cmd_keys.go).)
- `FLUSHDB`, `FLUSHALL`, `SWAPDB`: structural; cut before and after.
- Everything else: dirty keys from `CommandKeys`. A command without key
  information, or that the mirror rejects with an error reply, stops the sync
  (§13.4).

### 10.2 Batching

A batch ends at `batch-max-keys` dirty keys, `batch-max-delay` after its first
change, a structural op, or when the target becomes free and changes are
waiting. Only one batch is in flight; while it commits, the applier keeps
going and the next batch's dirty set grows. That is what keeps the master's
per-replica buffer empty (§2.2, gate 6) even when the database is slow.

### 10.3 Positions and generations

A position is `(replid, offset, gen)`. `gen` starts at 1 and increases on every
full resync, which happens whenever the master's replication ID changes (master
restart) or the backlog no longer has the offset.

### 10.4 Checkpoints of the mirror

The mirror is in memory, so a restart would lose it. Without it, a partial
resync is useless, because the stream after the stored offset only makes sense
on top of the state at that offset. So `distcache-sync` writes a **checkpoint**:
a DCSNAP file of the mirror (written with `storage.Encoder`, plus an aux record
holding the position) to `state-dir`.

Rule: a checkpoint at offset S is cut at a batch boundary, and it is marked
valid only after the batch ending at S has committed. So the stored database
position D is always at least S.

### 10.5 Restart

1. Open the target: stored position D. Load the newest valid checkpoint: S ≤ D.
2. `PSYNC <replid> S+1`.
3. `+CONTINUE`: replay into the mirror from S. Keys changed in (S, D] are
   dirty again, but **no batch is committed until the applier's offset is at
   least D**, so the database never moves back to an older state. Then normal.
4. `+FULLRESYNC`, or no checkpoint, or the rules hash changed: full resync.

The master's backlog decides which case happens. With the default 1 MiB, a
short restart under steady writes will often mean a full resync, and each full
resync costs the master a snapshot (§2.2 item 3). Recommendation for docs: size
`repl-backlog-size` to cover expected downtime (write bytes per second ×
seconds); that memory is static and paid only by users who choose it.

### 10.6 Full resync

`gen` increases; `BeginFullSync(gen)`; the snapshot loads into a fresh mirror;
every key in scope is written as `OpUpsert` tagged with `gen` in normal-size
batches; `EndFullSync(gen, pos)` deletes rows in scope with an older `gen`
(mark and sweep) and stores the position; then streaming continues. Readers
see old and new rows mixed during the sweep. For Postgres, an option loads
into shadow tables and swaps them in one transaction instead (open question
7). Stream changes that arrive during the full copy are applied to the mirror
and batched after it.

## 11. Delivery semantics

| Target | Position stored | Delivery | Readers can see |
|---|---|---|---|
| Postgres, MySQL/MariaDB | same transaction | effectively-once | only whole batches |
| MongoDB replica set / sharded | same transaction | effectively-once | only whole batches |
| MongoDB standalone | after the data | at-least-once, per-key guard `_off < batch offset` on every upsert | part of a batch after a crash |
| Cassandra / ScyllaDB | after the data | at-least-once, per-key monotonic via write timestamps | part of a batch |
| Change feed (file, stdout, webhook) | after the data | at-least-once; consumer dedups by `(gen, offset)` | duplicates after a crash |

"Effectively-once" means: each batch is applied once, atomically, in order, and
a replay after a crash starts after the last committed batch. The guard on
MongoDB standalone works as an upsert with filter `{_id, _off: {$lt: B}}`: if
the document is already newer, the filter misses, the upsert tries an insert,
gets a duplicate-key error, and the core treats that as "already newer".

## 12. Lag and monitoring

`distcache-sync` serves a status page (stdlib `net/http`) on `status-port`,
default 7381, bound to loopback unless `status-bind` is set:

- `/status` (HTML and JSON): source, link state, `received_offset`,
  `committed_offset`, `lag_bytes` (received − committed), `lag_seconds` (age
  of the oldest uncommitted change), master offset (polled every few seconds
  with `INFO replication` on a second connection, giving `behind_master_bytes`),
  generation, last full resync, dirty-key count, batch size and commit time,
  retries, dead-letter count, mirror memory.
- `/metrics`: the same in Prometheus text format.
- `/healthz`: 200 when linked and committing, 503 otherwise (for Kubernetes).

It shows counts, never key names or values; dead-lettered keys are in the
`dead_letter` table or file. On the server side nothing new is needed: `INFO
replication` already shows the companion as a replica with its acked offset
and lag (replication.go:859-867). A RESP `INFO` on the companion is not planned
(open question 8).

## 13. Failure handling

### 13.1 Database down or slow
The applier keeps reading the stream; dirty keys accumulate (bounded by
distinct keys); retries back off from 1 s to 30 s; `/healthz` turns 503 after
a configurable time. The ack keeps reporting the last committed offset.

### 13.2 DistCache link lost
Reconnect with backoff, `PSYNC` from the mirror's offset (§10.5). A master
restart means a full resync.

### 13.3 Errors in a batch
Errors are classified per adapter. Transient (retry the whole batch):
connection loss, Postgres SQLSTATE classes 08, 40001, 40P01, 53, 57P; MongoDB
retryable and `TransientTransactionError` labels; Cassandra timeouts and
`Unavailable`. Permanent (data or schema): Postgres classes 22, 23, 42; MongoDB
document too large or validation errors; Cassandra `Invalid`. On a permanent
error the batch is split in halves until the failing change is isolated;
then, with `on-error deadletter`, that key is written to `dead_letter` and the
rest commits; with `on-error stop`, the sync stops. A dead-lettered key heals
itself on its next successful write. Schema errors that hit every key (a
missing table) stop the sync whatever the setting, because dead-lettering
everything is not useful.

### 13.4 Poison effects
If the mirror answers an effect with an error, or a command has no key
information, the mirror and the master may now differ, and no later batch can
be trusted. The sync **stops** with the offset and command name (not
arguments) in the log. Typical cause: a master newer than `distcache-sync`.
Rule: `distcache-sync` must be the same version as the server or newer; it
reads the server version from `INFO server` at connect and refuses an older
pairing unless `allow-version-skew yes`.

### 13.5 Companion crash
Restart path (§10.5). Positions and checkpoints make it safe.

## 14. Security

- **No passwords in argv** (visible in `ps` and shell history). Passwords come
  from files (`source-password-file`, `target-password-file`) or environment
  variables (`DISTCACHE_SYNC_SOURCE_PASSWORD_FILE`,
  `DISTCACHE_SYNC_TARGET_PASSWORD_FILE`, or the value directly in
  `DISTCACHE_SYNC_SOURCE_PASSWORD` / `DISTCACHE_SYNC_TARGET_PASSWORD`). This
  follows the `DISTCACHE_PASSWORD_FILE` style of the secure-by-default work;
  no `*_FILE` variable exists in this tree yet (grep, 2026-12-04), so the
  names should be settled together with that work. A password inside
  `target-url` is refused with an error. A password file readable by others
  gets a warning.
- **To DistCache:** `AUTH` as replicas do (replication.go:577-585).
  DistCache does not serve TLS today (`tls-port` is in the ignored list,
  [config.go:405](../../../src/internal/config/config.go)), so the link is
  plain TCP: keep it on a private network or loopback. Recommend attaching to a
  replica on the same host.
- **To the database:** TLS by default whenever the host is not loopback
  (Postgres `sslmode=verify-full` default, MongoDB `tls=true`, Cassandra client
  encryption), TLS 1.2 minimum, CA file configurable, `insecure` only by
  explicit setting with a warning on the status page.
- **Least privilege:** `distcache-sync migrate` runs with a schema-owner role
  once; the running process uses a role with only DML on the sync schema (or
  mapped tables) and `sync_state`.
- **Status page:** loopback by default, counts only, no secrets, no key names.
- **Logs:** never log values, passwords, or full command arguments.

## 15. Durability and `WAIT`

Write-behind is asynchronous: a client's write is acknowledged by DistCache
before the database has it. If the master dies before the effect reaches
`distcache-sync`, it is lost from the database too (unless the master's AOF
keeps it). Users who need the database to have a write before they continue
need write-through, which this is not.

`WAIT` and `WAITAOF` count every attached replica whose acked offset reached
the target (replication.go:408-453, cmd_server.go:1399). A companion attached
to the master would be counted.

Recommendation:
1. `distcache-sync` acks only the **committed** database offset, never the
   offset it has merely received. Then, if `WAIT` counts it, the count is true:
   the write is in the database.
2. Docs recommend attaching to a replica (§2.3). Then the master's `WAIT` never
   sees the companion at all, and `WAIT 1` keeps meaning "a real replica has
   it".
3. No server change to exclude it from `WAIT` (that would need a new `REPLCONF`
   option, a server change this design avoids). Open question 9.

## 16. Packaging

- Binary `distcache-sync`, source `src/cmd/distcache-sync` (wiring only), core
  in `src/internal/syncer` (not `sync`, to avoid clashing with the standard
  library), adapters in `src/internal/syncer/target/{postgres,mysql,mongo,cassandra,feed}`,
  wire clients in `src/internal/pgwire`, `src/internal/mongowire` (with BSON),
  `src/internal/cqlwire`, `src/internal/mysqlwire`.
- `make build` and `make dist` (scripts/release.sh) include it; it follows the
  same flags style as the server.
- Docker: a second final stage in `deploy/docker/Dockerfile` producing image
  `distcache-sync` on the same distroless non-root base, `/state` as the only
  writable path, port 7381. Secrets mounted as files (`/run/secrets/...`).
- `deploy/docker/docker-compose.sync.yml`: `distcache` + `replica` (as in the
  existing compose) + `postgres` + `distcache-sync` attached to `replica`,
  with secrets from files. A MongoDB (single-node replica set) variant follows
  with the MongoDB adapter.
- Kubernetes: one Deployment with `replicas: 1` (two instances would both write;
  a lease is open question 10), a PVC for `state-dir`, `/healthz` probes.
- systemd unit in `deploy/systemd`.
- Docs: `docs/guides/NN-sync.md`, plus a line in features.md.

## 17. Effort and risk of standard-library clients

Line counts are estimates for discussion, not measured.

| Client | Needs | Estimate | Main risks |
|---|---|---|---|
| Core (embed API, link, applier, batcher, planner, rules, checkpoints, status) | stdlib | 3,000-4,000 lines | correctness of key tracking for every command; covered by the property test (§19) |
| Postgres (protocol 3.0) | startup, `SSLRequest` + `crypto/tls`, SCRAM-SHA-256 (`crypto/hmac`, `crypto/sha256`, `crypto/pbkdf2`), extended query (Parse/Bind/Execute/Sync), `COPY FROM STDIN`, error fields | 1,500-2,500 | channel binding (`-PLUS`) variant; type casts for mapped tables |
| Change feed | `encoding/json`, `net/http`, files | ~500 | none notable |
| MongoDB | BSON encode/decode, `OP_MSG`, `hello`, SCRAM-SHA-256 SASL, sessions, transactions, retryable writes | 2,000-3,000 | replica-set primary discovery and step-down, error labels |
| Cassandra / ScyllaDB | CQL native protocol v4 framing (v5 adds CRC24/CRC32 segment framing; v4 first), `STARTUP`, SASL PLAIN, `PREPARE`/`EXECUTE`/`BATCH`, client timestamps, paging | 2,000-3,000 | multi-node routing and node failure; ScyllaDB differences |
| MySQL / MariaDB | handshake v10, `caching_sha2_password` (needs TLS or RSA via `crypto/rsa`), `mysql_native_password`, binary prepared statements | 2,000-3,000 | auth plugin variety (MariaDB `ed25519` needs checking) |

For scale: the project already wrote a Lua 5.1 interpreter on the standard
library, which is larger than any one of these. The honest difference is not
size but **topology**: Postgres and the change feed talk to one endpoint;
MongoDB and Cassandra clusters expect the client to discover and follow nodes.

## 18. Order of work (recommended)

1. **Core + null target + change feed (file/stdout).** Proves the replica
   link, mirror, positions and checkpoints, and runs the performance gates
   (§2.3) before any database work. If the gates fail, stop here.
2. **Postgres** (user's first choice; atomic position; smallest SQL client).
3. **MongoDB** (user's second choice), replica set first, standalone after.
4. **Cassandra / ScyllaDB**, single datacenter, coordinator routing.
5. **Webhook outlet, MySQL/MariaDB**.
6. Later: deltas for large keys, Kafka, change capture.

## 19. Test plan

Real databases run in containers on the shared test host used for Docker
workloads; tests read their addresses from environment variables and skip when
they are unset, like `REDIS_SERVER_ADDR` today. Images: Postgres 16 and 17,
MongoDB 7 and 8 (single-node replica set, and standalone), Cassandra 5,
ScyllaDB (current), MySQL 8.4, MariaDB 11.

| Suite | Where | What |
|---|---|---|
| Unit | beside the code in `src/internal/{syncer,pgwire,mongowire,cqlwire,mysqlwire}` | message framing round trips; SCRAM against the RFC 7677 vectors; BSON round trips and edge cases (binary keys, NaN scores); CQL frame encode/decode; rule matching; batch cutting (never inside `MULTI`); position and generation logic; Cassandra timestamp derivation across generations; error classification; key tracking for `MOVE`, `COPY … DB`, `SWAPDB` |
| Integration | `src/internal/syncer` with `testutil.StartServer` | in-process server + `distcache-sync` + a recording in-memory target. **Property test:** random command sequences (all write families, Lua, `MULTI`) against the server, then the target's state must equal the server's for every key in scope (compared through `DUMP` and `PTTL`). Then the same against real Postgres, MongoDB and Cassandra (`SYNC_PG_URL`, `SYNC_MONGO_URL`, `SYNC_CASSANDRA_ADDR`). Restart mid-stream: `+CONTINUE` path with no full resync; tiny backlog: full resync and sweep; rules change: full resync |
| Functional | `src/test/functional` | user scenarios: user profiles (hash → mapped `users` table); sessions with TTL disappear after expiry; leaderboard zset; order stream; `FLUSHDB`; `SWAPDB`; poison effect stops cleanly; dead letter for a value that fails a column cast |
| E2E | `src/test/e2e` (its own module) | process level: build `distcache-server` and `distcache-sync`; `kill -9` the companion mid-batch and check effectively-once on Postgres (no duplicate, no gap, position = data); stop the database for 30 s under writes and check catch-up; master restart → full resync; attach to a replica. Uses `pgx`, the official MongoDB driver and `gocql` **as independent oracles** to read back what our hand-written clients wrote; those dependencies stay in the e2e module |
| Load | `src/test/load` (`//go:build load`) | sustained writes with the companion attached; invariants: zero errors, zero dead letters, target equals server after quiesce, lag returns to zero within `LOAD_SYNC_CATCHUP_MAX`; reports lag p50/p99 and write amplification by key size, as measured; gate runs of §2.3 via `scripts/bench-cluster.sh` with a `sync` mode |
| Smoke | `src/test/smoke` (`//go:build smoke`) | against the compose file: write a key, see the row within a few seconds, read `/healthz` (`SMOKE_SYNC_STATUS_URL`, `SMOKE_SYNC_PG_URL`) |

## 20. Later work

- **Change capture (database to DistCache):** Postgres logical replication,
  MongoDB change streams, Cassandra CDC, used to invalidate or refresh keys.
  Out of scope here.
- Deltas for large hashes, sets, sorted sets and lists (§9.6).
- Kafka outlet.
- Element-per-document MongoDB layout for keys over 16 MB.
- Token-aware routing for Cassandra.
- Excluding the companion from `WAIT` if users ask (would need a server change).

## 21. Open questions

1. **Performance gate thresholds.** Accept §2.3 (80% of no-consumer rate,
   95% of one-replica rate, p99 ≤ 1.10×, 97% when attached to a replica)?
   *Recommend yes*, and accept that attaching to the master likely waits for
   the replication fan-out fix.
2. **Ship replica-only first?** If gate 2 fails but gate 5 passes, ship with
   "attach to a replica" as the only supported mode? *Recommend yes.*
3. **Standard library only for every adapter?** *Recommend yes for Postgres,
   the change feed and MySQL; decide MongoDB and Cassandra after the Postgres
   client is done, with B (a separate driver-backed module) as the fallback.*
4. **Which targets and in what order?** *Recommend §18: core + change feed,
   Postgres, MongoDB, Cassandra/ScyllaDB, then webhook and MySQL/MariaDB;
   Kafka later.*
5. **Default layout for Postgres:** generic tables (§9.2) with mapped tables
   as an option per rule? *Recommend yes.*
6. **Mirror memory equal to the whole dataset** acceptable? *Recommend yes; it
   is what any replica costs, and it is on the companion's machine.*
7. **Full resync visibility:** mark-and-sweep (readers see a mix) by default,
   shadow-table swap for Postgres as an option? *Recommend yes.*
8. **Monitoring surface:** HTTP status page and Prometheus metrics only, no
   RESP `INFO` on the companion? *Recommend HTTP only.*
9. **`WAIT`:** ack committed offset and recommend attaching to a replica, no
   server change? *Recommend yes.*
10. **High availability of the companion:** one instance (Kubernetes
    `replicas: 1`) in v1, leader lease in the database later? *Recommend one
    instance in v1.*
11. **Error policy default:** `on-error deadletter` (one bad key does not block
    others; visible on `/healthz` and metrics) or `stop`? *Recommend
    deadletter.*
12. **Config format:** redis.conf style like the server, rather than JSON or
    YAML? *Recommend redis.conf style.*
13. **Key encoding in Postgres and MongoDB:** binary by default, text only when
    a rule asks? *Recommend binary by default.*
