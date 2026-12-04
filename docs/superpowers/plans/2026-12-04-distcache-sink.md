# distcache-sink (phase 1, MVP) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A separate `distcache-sink` process attaches to DistCache as a replica and keeps a queryable SQL copy (Postgres or SQLite) of the keyspace, off the write path, resumable after restarts and rebuildable after a full resync.

**Architecture:** The server learns to tell sinks apart from replicas (`REPLCONF capa sink`, `sink-name`) and gains a headless `server.Shadow` that applies a replication stream with the real command handlers and reports changed keys through a `ChangeObserver`. The stdlib package `src/internal/sinkcore` holds the PSYNC client, the dirty-key tracker, cuts and batches, the checkpoint, filters, metrics, the `Driver` interface and a `jsonl` driver. A separate module `src/sink` holds `cmd/distcache-sink` and the Postgres (pgx) and SQLite (modernc) drivers.

**Tech Stack:** Go 1.27. Root module: standard library only. `src/sink` module: `github.com/jackc/pgx/v5`, `modernc.org/sqlite`.

**Spec:** [docs/superpowers/specs/2026-12-04-distcache-sink-design.md](../specs/2026-12-04-distcache-sink-design.md). This plan covers phase 1 (MVP) in section 9; phases 2 and 3 are listed under "Later" at the end.

## Global Constraints

- Root module (`/go.mod`) stays **standard library only**; it has no `require` block, and CI checks that. Third-party code (pgx, modernc sqlite) lives only in `src/sink/go.mod`. The `src/sink` module uses `replace github.com/rabbicse/distcache => ../..`, like `src/test/e2e`.
- Idiomatic Go names, and a doc comment on every identifier and every file touched; each new file starts with a comment saying what it holds.
- Redis 8.4 compatibility for existing behaviour: a normal replica, and Redis clients, see no change. With no sink attached, `INFO replication`, `ROLE` and `WAIT` are byte-for-byte what they are today.
- `connected_sinks:N` and `sinkI:name=…,ip=…,state=…,offset=…,lag=…` appear in INFO replication only while at least one sink is attached, after the `slaveN` lines.
- Sinks never count in `connected_slaves`, `slaveN`, `ROLE` or `WAIT`.
- Defaults: `batch-interval` 200ms, `batch-keys` 10000, `batch-bytes` 32 MiB (33554432), `max-value-bytes` 16 MiB (16777216), checkpoint `sink.dcs` every 60s, table prefix `dc_`, metrics endpoint off.
- Server `repl-backlog-size` default stays 1mb; the sink docs recommend `repl-backlog-size 64mb` on the server the sink attaches to, and attaching to a replica.
- One target per sink process. One sink per table prefix in a schema.
- `sink.dcs` is plaintext until the `encryption-at-rest` branch lands; the docs say so, and say that encrypting the SQL copy is the database's job.
- Secrets: the source password comes from `--source-password-file` or `DISTCACHE_SINK_SOURCE_PASSWORD`; the Postgres DSN from `--target-dsn-file` or `DISTCACHE_SINK_TARGET_DSN`. Neither password ever appears in a log line, an error or the metrics endpoint.
- All six test suites cover the feature: unit, integration, functional, e2e, load, smoke.
- Postgres tests read the DSN from `SINK_PG_DSN` (Postgres in Docker on the remote test server; the controller sets it). Locally they skip when it is unset; when `SINK_PG_REQUIRED=1` (set by the CI Linux job) an unset `SINK_PG_DSN` fails them.
- Benchmarks and lag numbers are reported exactly as measured; tests assert invariants, not throughput.
- Commits authored by Md Mehedi Hasan, with **no `Co-Authored-By` and no "Generated with" trailers**. Docs never mention interview preparation.
- After every task: `go vet ./...`, `gofmt -l src` (empty), `DISTCACHE_SKIP_REDIS=1 go test -race -count=1 ./...` green; from Task 11 on also `make test-sink`.

## Review Focus

1. **The source's offsets go backwards** (server restarted without persistence, or a new replid after failover to a node with a lower offset). Expected: the sink full-resyncs into a new epoch and later writes still land; nothing is blocked by an old, larger `updated_offset`. Ordering is `(epoch, updated_offset)`, never offset alone. Pinned in Task 9 (`TestSink_SourceRestartedOffsetsReset`) and Task 12 (`drivertest` case `NewerEpochWinsOverLargerOffset`).
2. **Binary data** (non-UTF-8 keys, NUL bytes, a hash field literally named `$b64:x`, a string value that looks like `{"$b64":"…"}`). Expected: keys round-trip in `key`, `key_text` is NULL for non-UTF-8, values use the escape, and nothing collides. Pinned in Task 3 (`TestJSON_BinaryEscapes`) and Task 12 (`BinaryKey`).
3. **SWAPDB or MOVE across the `dbs` filter** (only one side is copied). Expected: the copied database ends with exactly the keys the server has there. Pinned in Task 5 (`TestTracker_SwapAcrossDBFilter`) and Task 8 (oracle case `swapdb-dbs-filter`).
4. **Two sinks pointed at the same table prefix.** Expected: the second refuses to start with `table prefix dc_ already belongs to sink "<name>"`. Pinned in Task 12 (`PrefixOwnedByAnotherSink`).
5. **The database is down for a long time while writes continue.** Expected: no resync, the shadow stays current, the first successful batch holds every key touched during the outage, and the server never drops the sink. Pinned in Task 8 (`TestSink_DriverOutageCatchesUp`) and Task 15 (`TestE2E_PostgresOutage`).

---

## File structure

| File | Responsibility |
|---|---|
| `src/internal/server/replication.go` | sink flag on `replicaConn`; INFO/ROLE/WAIT exclusions |
| `src/internal/server/client.go` | `replSink`, `sinkName` fields on `Client` |
| `src/internal/server/shadow.go` | `ChangeObserver`, `Shadow` (headless apply) |
| `src/internal/server/dispatch.go`, `cmd_keys.go` | observer calls beside every WATCH touch point |
| `src/internal/sinkcore/model.go` | `ValueType`, `Op`, `Value`, `Change`, `Barrier`, `Batch`, `State`, `DecodeValue` |
| `src/internal/sinkcore/json.go` | `Change.JSON`, `KeyText`, `NumValue`, `Hash` |
| `src/internal/sinkcore/filter.go` | `Filter`, `FilterHash` |
| `src/internal/sinkcore/redact.go` | `RedactDSN`, redacting `slog.Handler` |
| `src/internal/sinkcore/tracker.go` | dirty set with barrier transforms |
| `src/internal/sinkcore/source.go` | PSYNC client |
| `src/internal/sinkcore/driver.go` | `Driver`, `Resync`, `Caps`, registry |
| `src/internal/sinkcore/sink.go` | `Config`, `Sink`, the reader/cut/writer loop |
| `src/internal/sinkcore/resume.go` | checkpoint write/load, startup decision, rebuild |
| `src/internal/sinkcore/metrics.go` | `Metrics`, HTTP handler |
| `src/internal/sinkcore/jsonl/` | jsonl driver and `ReadImage` |
| `src/internal/sinkcore/integration/` | integration tests and the DUMP oracle (`oracle_test.go`) |
| `src/sink/go.mod` | the separate module |
| `src/sink/cmd/distcache-sink/` | CLI |
| `src/sink/driver/sqlite/`, `src/sink/driver/postgres/` | drivers |
| `src/sink/drivertest/` | shared driver conformance suite |
| `src/sink/internal/sinktest/` | test helpers: in-process server + sink, `PostgresDSN` |
| `src/sink/test/{functional,e2e,load,smoke}/` | the sink's suites |
| `deploy/docker/Dockerfile.sink`, `deploy/docker/docker-compose.sink.yml`, `deploy/systemd/distcache-sink.service`, `deploy/kubernetes/overlays/sink/` | packaging |
| `docs/guides/05-sink.md` | user guide |

---

### Task 1: Server tells sinks apart from replicas

**Files:**
- Modify: `src/internal/server/client.go` (fields), `src/internal/server/replication.go` (`cmdReplconf`, `cmdSync`, `replicaConn`, `waitReplicas`, `writeRole`, `infoSection`)
- Test: `src/internal/server/sink_conn_test.go` (`package server_test`)

**Interfaces:**
- Produces (server behaviour later tasks rely on):
  - `REPLCONF capa sink` marks the connection a sink (other `capa` values stay ignored). `REPLCONF sink-name <name>` sets its name; a name must be 1–64 bytes of `[A-Za-z0-9_.-]`, else `-ERR invalid sink name`.
  - `replicaConn` gains `sink bool` and `name string`, copied from the client in `cmdSync`.
  - `func (p *propagator) replicaConns(sinks bool) []*replicaConn` (caller does not hold `p.mu`): the attached connections of one kind.

- [ ] **Step 1: Write the failing tests.** A helper `attachSink(t, addr, name) net.Conn` does `REPLCONF capa psync2 capa sink`, `REPLCONF sink-name <name>`, `PSYNC ? -1`, reads `+FULLRESYNC` and the bulk payload, then keeps reading in a goroutine and sends `REPLCONF ACK <off>` once.
  - `TestSink_ExcludedFromReplicaViews`: master plus one real replica (a second `testutil.StartServer` with `REPLICAOF`) plus one sink named `s1`. `INFO replication` has `connected_slaves:1`, exactly one `slave0:` line, `connected_sinks:1` and a line matching `^sink0:name=s1,ip=127\.0\.0\.1,state=online,offset=\d+,lag=\d+$`. `ROLE` lists one replica. `SET k v` then `WAIT 2 500` returns `1`.
  - `TestSink_OnlySinkWaitReturnsZero`: only a sink attached; `SET k v`, `WAIT 1 100` returns `0` immediately, and `master_repl_offset` did not grow by a GETACK.
  - `TestSink_InfoUnchangedWithoutSink`: no sink; the list of field names in INFO replication equals the list captured before this change (hard-code it in the test: `role, connected_slaves, master_failover_state, master_replid, master_replid2, master_repl_offset, second_repl_offset, repl_backlog_active, repl_backlog_size, repl_backlog_first_byte_offset, repl_backlog_histlen`). After the sink disconnects, `connected_sinks` disappears again.
  - `TestReplconf_SinkName`: `REPLCONF sink-name ""`, `sink-name a/b`, and a 65-byte name → `ERR invalid sink name`; `sink-name ok-1.x_y` → `OK`.
  - `TestSink_ReceivesStream`: after attach, `SET a 1` arrives on the sink connection as `*3 $3 SET …` (preceded by `SELECT 0`).
- [ ] **Step 2: Run and see them fail:** `go test ./src/internal/server -run 'Sink|SinkName' -v` → FAIL (`connected_sinks` missing, `ERR Unrecognized REPLCONF option: sink-name`).
- [ ] **Step 3: Implement.** `waitReplicas`, `writeRole` and the slave lines in `infoSection` use `replicaConns(false)`; the GETACK is sent only when there is at least one non-sink replica (as today). INFO sink lines use `replicaConns(true)`; `lag` and `offset` are computed like the slave lines. Cron PINGs still go to every connection.
- [ ] **Step 4: Run and see them pass**, plus the existing replication tests: `go test -race ./src/internal/server ./src/test/functional -run 'Repl|Sink|Wait|Role|Info'` → PASS. With `REDIS_SERVER_ADDR` set, the existing INFO/ROLE comparison tests still pass.
- [ ] **Step 5: Commit** `feat(server): REPLCONF capa sink keeps sinks out of WAIT, ROLE and connected_slaves`

---

### Task 2: Headless shadow and the change observer

**Files:**
- Create: `src/internal/server/shadow.go`
- Modify: `src/internal/server/server.go` (field `observer ChangeObserver`), `src/internal/server/dispatch.go` (`runHandler`), `src/internal/server/cmd_keys.go` (`cmdMove`, `cmdCopy`, `cmdFlushDB`, `cmdFlushAll`, `cmdSwapDB`)
- Test: `src/internal/server/shadow_test.go` (`package server_test`)

**Interfaces:**
- Produces:
  ```go
  // ChangeObserver learns which keys an applied write changed, in apply order.
  type ChangeObserver interface {
      KeysChanged(db int, keys []string)
      DBFlushed(db int)    // -1 for FLUSHALL
      DBsSwapped(a, b int)
  }
  type Shadow struct{ /* *Server, master-style *Client */ }
  func NewShadow(cfg *config.Config, log *slog.Logger, obs ChangeObserver) *Shadow
  // Reset flushes everything and loads a DCSNAP payload; aux records the server
  // does not use ("function" is still loaded) go to aux, which may be nil.
  func (sh *Shadow) Reset(r *bufio.Reader, aux func(name string, data []byte) error) error
  // Apply runs one command from the replication stream (MULTI/EXEC included).
  func (sh *Shadow) Apply(args [][]byte)
  // View calls fn with the key's value and absolute expiry (ms, 0 = none) under
  // the shard's read lock, ignoring expiry. It reports whether the key exists.
  func (sh *Shadow) View(db int, key string, fn func(v any, expireAt int64)) bool
  // ScanDB calls fn for every key in db (shard by shard, read-locked).
  func (sh *Shadow) ScanDB(db int, fn func(key string))
  // Snapshot walks a copy-on-write point-in-time view; cut runs at the instant.
  // Apply may run concurrently from another goroutine.
  func (sh *Shadow) Snapshot(cut func(), each func(db int, key string, v any, expireAt int64)) error
  // WriteSnapshot writes a DCSNAP file of the same view, then the given aux records.
  func (sh *Shadow) WriteSnapshot(w io.Writer, cut func(), aux map[string][]byte) error
  ```
- `NewShadow` forces `AppendOnly` off, `MaxMemory` 0 and no `Save` points on its config copy, puts replication in replica mode (so loaded expired keys are kept and `db.IgnoreExpiry` applies to its master client) and never calls `Start` (no listener, cron, active expiry or eviction).

- [ ] **Step 1: Write the failing tests.**
  - `TestShadow_ObserverEvents`, table-driven; each row applies commands with `Apply` to a fresh shadow and compares the recorded events:
    - `SET k v` → `KeysChanged(0,[k])`
    - `SELECT 2`, `SET k v` → `KeysChanged(2,[k])`
    - `SET k v`, `MOVE k 3` → `…, KeysChanged(0,[k]), KeysChanged(3,[k])`
    - `SET a v`, `COPY a b DB 2` → `…, KeysChanged(0,[a b]), KeysChanged(2,[b])`
    - `GET k` (no write) → no event; `DEL missing` → no event
    - `MULTI`, `SET a 1`, `SET b 2`, `EXEC` → `KeysChanged(0,[a])`, `KeysChanged(0,[b])` and nothing before `EXEC`
    - `FLUSHDB` → `DBFlushed(0)`; `FLUSHALL` → `DBFlushed(-1)`; `SWAPDB 1 2` → `DBsSwapped(1,2)`
  - `TestShadow_IgnoresExpiry`: `SET k v PXAT 1` → `View(0,"k",…)` is true with `expireAt == 1`; a DCSNAP with an already expired key loaded by `Reset` keeps it.
  - `TestShadow_MirrorsMaster`: master via `testutil.StartServer`; raw PSYNC as in Task 1; `Reset` with the payload, then `Apply` every streamed command while the test runs a mixed write script (strings, lists, hashes, sets, zsets, `EVAL "redis.call('incr',KEYS[1])" 1 c`, `MULTI`/`EXEC`, `RENAME`, `EXPIRE`). After the stream reaches `master_repl_offset`, `DUMP` and `PEXPIRETIME` of every key on the master equal `storage.EncodeValue` of the shadow value and its expiry.
  - `TestShadow_SnapshotIsPointInTime`: `Snapshot` with a `cut` that records nothing but blocks until the test has `Apply`'d `SET a 2` from another goroutine; `each` sees `a` = `1`.
- [ ] **Step 2: Run and see them fail:** `go test ./src/internal/server -run Shadow -v` → FAIL (`undefined: server.NewShadow`).
- [ ] **Step 3: Implement.** Add `func (s *Server) keysChanged(db int, keys []string)` that calls `s.watches.touch` and then `s.observer.KeysChanged` when an observer is set; use it in `runHandler` (where `watches.touch` is called today), `cmdMove` and `cmdCopy`. In `cmdFlushDB`, `cmdFlushAll`, `cmdSwapDB` call the observer after `touchDB`. `afterPanic` and `onKeyExpired` do not notify (a panicked command is not propagated; the shadow never expires keys). `WriteSnapshot` reuses `writeSnapshot`'s encoder plus `Encoder.WriteAux` for each aux entry, sorted by name.
- [ ] **Step 4: Run and see them pass:** `go test -race ./src/internal/server` → PASS, including the existing WATCH, MOVE, COPY, SWAPDB and FLUSH tests (a server without an observer behaves as before).
- [ ] **Step 5: Commit** `feat(server): headless shadow that applies a replication stream and reports changed keys`

---

### Task 3: sinkcore value model and JSON encoding

**Files:**
- Create: `src/internal/sinkcore/doc.go` (package comment), `src/internal/sinkcore/model.go`, `src/internal/sinkcore/json.go`
- Test: `src/internal/sinkcore/model_test.go`, `src/internal/sinkcore/json_test.go`
- Modify: `Makefile` (`UNIT_PKGS` += `./src/internal/sinkcore ./src/internal/sinkcore/jsonl`)

**Interfaces:**
- Produces:
  ```go
  package sinkcore
  type ValueType string
  const (TypeString ValueType = "string"; TypeList = "list"; TypeSet = "set"; TypeZSet = "zset"; TypeHash = "hash"; TypeStream = "stream")
  type Op uint8
  const (OpUpsert Op = 1; OpDelete Op = 2)
  type ZMember struct{ Member []byte; Score float64 }
  type HashField struct{ Field, Value []byte }
  type StreamMeta struct{ LastID string; Length int64 } // LastID "ms-seq"
  type Value struct {
      Str []byte; List [][]byte; Set [][]byte; ZSet []ZMember; Hash []HashField; Stream *StreamMeta
  }
  type Change struct {
      DB int; Key []byte; Op Op; Type ValueType; Value Value
      Size int64; Truncated bool
      ExpireAt int64 // unix ms, 0 = none
      Epoch, Offset int64
  }
  type BarrierKind uint8
  const (BarrierFlushDB BarrierKind = 1; BarrierFlushAll BarrierKind = 2; BarrierSwapDB BarrierKind = 3)
  type Barrier struct{ Kind BarrierKind; DB, Other int }
  type Batch struct { State State; Barriers []Barrier; Changes []Change } // barriers apply first, in order
  type State struct {
      SinkName, ReplID string; Offset, Epoch int64; FilterHash string
      SchemaVersion int; ResyncInProgress bool; UpdatedAt time.Time
  }
  // DecodeValue copies a shadow value into a Value. Values whose raw size
  // (sum of element, field, member and value bytes) exceeds maxBytes come back
  // with Truncated set and an empty Value; size is STRLEN/LLEN/SCARD/ZCARD/HLEN/XLEN.
  func DecodeValue(v any, maxBytes int64) (t ValueType, val Value, size int64, truncated bool, err error)
  func (c *Change) JSON() []byte          // nil for deletes and truncated values
  func (c *Change) KeyText() (string, bool)
  func (c *Change) NumValue() (float64, bool)
  func (c *Change) Hash() []byte          // first 16 bytes of sha256
  ```
- Mapping rules (from the spec): `[]byte` (HLL included) → string; `*ds.List` → JSON array in order; `*ds.Set` → JSON array sorted bytewise; `*ds.ZSet` → `[[member, score], …]` in score then member order, `+Inf`/`-Inf` written as the strings `"inf"`/`"-inf"`; `*ds.Hash` → JSON object (fields read with `ForEach(0, …)` so field TTLs are ignored, sorted by field); `*ds.Stream` → `{"last_id":"ms-seq","length":N}`. Any non-UTF-8 string or element → `{"$b64":"<std base64>"}`; a non-UTF-8 hash field name → the object key `"$b64:<std base64>"`.
- `NumValue`: true only for strings matching `^[+-]?(\d+(\.\d*)?|\.\d+)([eE][+-]?\d+)?$` that parse to a finite float64.
- `Hash` covers type, JSON, raw string bytes, truncated flag and `ExpireAt`.

- [ ] **Step 1: Write the failing tests.**
  - `TestDecodeValue_Types`: one row per Go type above, built with the `ds` constructors; check type, value, size.
  - `TestDecodeValue_Copies`: mutate the source `[]byte`/list after decoding; the `Value` is unchanged.
  - `TestDecodeValue_Truncated`: a 2 KiB string with `maxBytes` 1024 → truncated, `Size` 2048, empty value, `JSON()` nil.
  - `TestJSON_Shapes`: exact JSON per type, e.g. zset `{a:1, b:+inf, c:-inf}` → `[["c","-inf"],["a",1],["b","inf"]]`; set `{b,a}` → `["a","b"]`; hash `{y:2,x:1}` → `{"x":"1","y":"2"}`; stream → `{"last_id":"5-1","length":2}`.
  - `TestJSON_BinaryEscapes`: string `"\xff\x00"` → `{"$b64":"/wA="}`; list element `"\xff"` → `[{"$b64":"/w=="}]`; hash field `"\xff"` → key `"$b64:/w=="`; a string value equal to `{"$b64":"x"}` encodes as a plain JSON string; a UTF-8 field literally named `$b64:x` stays `"$b64:x"`.
  - `TestNumValue`: `"42"`, `"-3.5"`, `"1e3"`, `".5"` → true; `"inf"`, `"nan"`, `" 1"`, `"0x10"`, `"1_0"`, `""`, `"1e400"` → false.
  - `TestKeyText`: UTF-8 → true; `"\xff"` → false.
  - `TestHash_Stable`: same change → same hash; different `ExpireAt` → different hash.
- [ ] **Step 2: Run and see them fail:** `go test ./src/internal/sinkcore` → FAIL (`undefined: DecodeValue`).
- [ ] **Step 3: Implement** with `encoding/json` for string escaping, `unicode/utf8`, `encoding/base64.StdEncoding`, `crypto/sha256`.
- [ ] **Step 4: Run and see them pass:** `go test -race ./src/internal/sinkcore` → PASS.
- [ ] **Step 5: Commit** `feat(sinkcore): value model and JSON post-images`

---

### Task 4: Filters, filter hash and secret redaction

**Files:**
- Create: `src/internal/sinkcore/filter.go`, `src/internal/sinkcore/redact.go`
- Test: `src/internal/sinkcore/filter_test.go`, `src/internal/sinkcore/redact_test.go`

**Interfaces:**
- Produces:
  ```go
  type Filter struct{ Include, Exclude []string; DBs []int } // empty Include = all keys; empty DBs = all databases
  func (f Filter) Match(db int, key string) bool  // ds.Match, case-sensitive; exclude wins
  func (f Filter) KeepsDB(db int) bool
  // FilterHash is the lower-case sha256 hex of the canonical form
  // "include=<sorted,joined by \n>;exclude=<…>;dbs=<sorted ints>;max-value-bytes=<n>".
  func FilterHash(f Filter, maxValueBytes int64) string
  // RedactDSN returns "host=… port=… dbname=… user=…" for a Postgres URL or
  // keyword DSN, and the path for a SQLite DSN; never the password.
  func RedactDSN(dsn string) string
  // NewRedactingHandler replaces every occurrence of each non-empty secret in
  // messages and string attributes (errors included) with "[redacted]".
  func NewRedactingHandler(h slog.Handler, secrets ...string) slog.Handler
  ```
- [ ] **Step 1: Write the failing tests.**
  - `TestFilter_Match`: include `user:*`, exclude `user:tmp:*`; `user:1` true, `user:tmp:1` false, `order:1` false; DBs `[0,2]`: db 1 false. Glob classes `user:[ab]?` behave like Redis.
  - `TestFilterHash_OrderInsensitive`: include in different order → same hash; changing `max-value-bytes` → different hash.
  - `TestRedactDSN`: `postgres://u:s3cret@db.example:5433/app?sslmode=require` → contains `db.example`, `5433`, `app`, `u`, not `s3cret`; `host=h password=s3cret user=u dbname=d` → no `s3cret`; `/var/lib/sink.db` → unchanged.
  - `TestRedactingHandler`: log `"dial failed"` with `err=errors.New("auth s3cret rejected")` and attr `dsn=postgres://u:s3cret@h/d` through a text handler into a buffer; buffer has no `s3cret` and has `[redacted]`.
- [ ] **Step 2: Run and see them fail:** `go test ./src/internal/sinkcore -run 'Filter|Redact'` → FAIL.
- [ ] **Step 3: Implement** (`net/url` for URL DSNs; a small `key=value` scanner that honours single quotes for keyword DSNs).
- [ ] **Step 4: Run and see them pass.**
- [ ] **Step 5: Commit** `feat(sinkcore): key and database filters, DSN and secret redaction`

---

### Task 5: Dirty-key tracker with barriers

**Files:**
- Create: `src/internal/sinkcore/tracker.go`
- Test: `src/internal/sinkcore/tracker_test.go`

**Interfaces:**
- Consumes: `Filter` (Task 4), `Barrier` (Task 3); implements `server.ChangeObserver` (Task 2).
- Produces:
  ```go
  type DBKey struct{ DB int; Key string }
  type Tracker struct{ /* … */ }
  func NewTracker(f Filter, now func() time.Time) *Tracker
  func (t *Tracker) KeysChanged(db int, keys []string)
  func (t *Tracker) DBFlushed(db int)
  func (t *Tracker) DBsSwapped(a, b int)
  func (t *Tracker) AddBytes(n int64)  // stream bytes applied since the last Take
  func (t *Tracker) Pending() (keys int, bytes int64, oldest time.Time) // oldest: first change since the last Take, zero if none
  // Take hands over everything pending and starts a new, empty set.
  func (t *Tracker) Take() Pending
  // Requeue puts a failed batch back in front of what is pending now.
  func (t *Tracker) Requeue(p Pending)
  type Pending struct {
      Barriers []Barrier
      Keys     []DBKey  // sorted by DB, then Key
      Reload   []int    // databases whose every key must be re-read from the shadow
      Oldest   time.Time
  }
  ```
- Transform rules, applied to the keys pending at the moment a barrier arrives: `FLUSHDB d` drops pending keys of `d` (if `KeepsDB(d)`, append the barrier); `FLUSHALL` drops all pending keys (append the barrier); `SWAPDB a b` with both or neither kept: swaps `a` and `b` in pending keys and `Reload`, appends the barrier when both are kept; with exactly one kept (call it `k`): append `FLUSHDB k`, and add `k` to `Reload`. `Requeue(f)`: barriers = `f.Barriers ++ pending.Barriers`; keys = `f.Keys` transformed by `pending.Barriers`, union pending keys; `Oldest` = the earlier one.

- [ ] **Step 1: Write the failing tests.**
  - `TestTracker_Coalesces`: 10,000 `KeysChanged(0,["k"])` → `Pending().keys == 1`; `Take().Keys == [{0,"k"}]`; `Take()` again is empty.
  - `TestTracker_Filtered`: filter include `a*`, DBs `[0]` → `KeysChanged(0,["a1","b1"])`, `KeysChanged(1,["a2"])` → keys `[{0,"a1"}]`.
  - `TestTracker_FlushDropsPending`: `a` in db 0 and db 1, then `DBFlushed(0)` → keys `[{1,a}]`, barriers `[FlushDB 0]`; then `KeysChanged(0,[b])` → `b` pending after the barrier.
  - `TestTracker_SwapMovesPending`: `a` in db 1, `DBsSwapped(1,2)` → keys `[{2,a}]`, barriers `[SwapDB 1 2]`.
  - `TestTracker_SwapAcrossDBFilter`: DBs `[0]`; `DBsSwapped(0,5)` → barriers `[FlushDB 0]`, `Reload [0]`.
  - `TestTracker_RequeueOrder`: Take `{barriers:[Flush 0], keys:[{1,x}]}`, then pending `DBsSwapped(1,2)` + `KeysChanged(0,[y])`; `Requeue` → barriers `[Flush 0, Swap 1 2]`, keys `[{0,y},{2,x}]`.
  - `TestTracker_Oldest`: with a fake clock, `Pending().oldest` is the time of the first change after a Take.
  - `FuzzTracker`: a random sequence of `SET`/`DEL`/`MOVE`/`FLUSHDB`/`FLUSHALL`/`SWAPDB` over 3 databases and 8 keys, with `Take`, `Requeue` and "commit" steps mixed in, is applied both to a reference model (a map of db→key→version) and, through the tracker, to a simulated SQL map that applies each batch's barriers then reads post-images from the model. After a final `Take` and commit, the SQL map equals the model's filtered contents (filter DBs `[0,1]`, include `k[0-5]`).
- [ ] **Step 2: Run and see them fail.**
- [ ] **Step 3: Implement** with `map[DBKey]struct{}`; sort only in `Take`. `Tracker` is used by one goroutine (the apply loop); no locks, but document that.
- [ ] **Step 4: Run and see them pass.**
- [ ] **Step 5: Commit** `feat(sinkcore): dirty-key tracker that orders barriers against key changes`

---

### Task 6: PSYNC client

**Files:**
- Create: `src/internal/sinkcore/source.go`, `src/internal/sinkcore/integration/doc.go` (package comment: integration tests against an in-process server), `src/internal/sinkcore/integration/source_test.go`
- Modify: `Makefile` (`test-integration` += `./src/internal/sinkcore/integration/...`)

**Interfaces:**
- Produces:
  ```go
  type SourceConfig struct {
      Addr, Password, SinkName string
      DialTimeout time.Duration // default 5s
  }
  var ErrNotDistCache = errors.New("source is not DistCache (REPLCONF sink-name refused)")
  type Source struct{ /* conn, *resp.Reader, write mutex */ }
  // DialSource connects, sends AUTH (when Password is set), PING,
  // REPLCONF capa psync2 capa sink, REPLCONF sink-name.
  func DialSource(ctx context.Context, cfg SourceConfig) (*Source, error)
  type SyncReply struct {
      Full    bool
      ReplID  string
      Offset  int64  // FULLRESYNC: the snapshot's offset; CONTINUE: the offset asked for minus one
      Payload []byte // DCSNAP bytes, only when Full
  }
  // PSync sends PSYNC replid offset+1 (or "? -1" when replid is "").
  func (s *Source) PSync(replid string, offset int64) (SyncReply, error)
  // Next returns the next stream command and its RESP-encoded length (the
  // replication offset increment). GETACK is answered inside Next after its
  // own bytes are counted; PING and REPLCONF are returned like any command.
  func (s *Source) Next() (args [][]byte, n int64, err error)
  func (s *Source) Ack(offset int64) error
  func (s *Source) Close() error
  ```
- `Next` must count offsets exactly like `streamFromMaster` (`len(resp.AppendCommand(nil, args...))`). It handles the GETACK reply itself, so `Source` needs the current offset: `Next` keeps a running offset starting at the one `PSync` established.

- [ ] **Step 1: Write the failing tests** (`package integration_test`):
  - `TestSource_FullThenContinue`: `SET a 1`; `DialSource`, `PSync("",0)` → `Full`, payload non-empty. Read with `Next` until the running offset equals the master's `master_repl_offset` after `SET b 2`. Close; dial again, `PSync(replid, off)` → not `Full`, and the next command after `SET c 3` is `SET c 3`.
  - `TestSource_AuthRequired`: server with `requirepass pw`; no password → error contains `NOAUTH`; with `pw` → works.
  - `TestSource_AckReachesServer`: attach, `SET a 1`, read it with `Next`, call `Ack` with the running offset; within 3 s `INFO replication` shows `sink0:…offset=<that offset>` equal to `master_repl_offset`. (A sink is excluded from WAIT, so WAIT cannot be used here.)
  - `TestSource_NotDistCache`: with `testutil.StartRedis` (skip when unavailable) → `errors.Is(err, ErrNotDistCache)`.
- [ ] **Step 2: Run and see them fail:** `go test ./src/internal/sinkcore/integration -run Source` → FAIL.
- [ ] **Step 3: Implement** with `resp.NewReader` (`MaxBulkLen = 1<<62`), `ReadLine`, `ReadRaw`, `ReadCommand`; read deadlines of 60 s like the replica.
- [ ] **Step 4: Run and see them pass.**
- [ ] **Step 5: Commit** `feat(sinkcore): PSYNC client that identifies itself as a sink`

---

### Task 7: Driver interface and the jsonl driver

**Files:**
- Create: `src/internal/sinkcore/driver.go`, `src/internal/sinkcore/jsonl/jsonl.go`, `src/internal/sinkcore/jsonl/image.go`
- Test: `src/internal/sinkcore/jsonl/jsonl_test.go`

**Interfaces:**
- Produces:
  ```go
  // in sinkcore
  type Caps struct{ Transactional bool }
  type Driver interface {
      Open(ctx context.Context, cfg map[string]string) error // keys: "dsn", "table-prefix", "sink-name"
      Capabilities() Caps
      Migrate(ctx context.Context) error
      LoadState(ctx context.Context, sink string) (State, bool, error)
      Apply(ctx context.Context, b *Batch) error // atomic with b.State when Transactional
      BeginResync(ctx context.Context, st State) (Resync, error)
      Close() error
  }
  type Resync interface {
      Put(ctx context.Context, changes []Change) error
      Finish(ctx context.Context, st State) error // delete rows with epoch < st.Epoch, store st
  }
  var ErrPrefixOwned = errors.New("table prefix owned by another sink") // wrapped: `table prefix dc_ already belongs to sink "<name>"`
  func Register(name string, newDriver func() Driver) // panics on duplicates
  func LookupDriver(name string) (Driver, error)
  func DriverNames() []string
  // BeforeStateHook, when non-nil (tests only), runs inside Apply after the
  // data rows are written and before the state row; an error aborts the batch.
  var BeforeStateHook func(ctx context.Context) error

  // package jsonl ("jsonl" registered in init)
  type Image struct {
      Keys  map[sinkcore.DBKey]Row
      State sinkcore.State
  }
  type Row struct{ Type string; Value json.RawMessage; Size int64; Truncated bool; ExpireAt int64; Epoch, Offset int64 }
  func ReadImage(r io.Reader) (*Image, error)
  ```
- Line format, one JSON object per line: `{"op":"upsert","db":0,"key":<string or {"$b64":…}>,"type":…,"value":<Change.JSON()>,"size":…,"truncated":…,"expires_at":<ms or null>,"epoch":…,"offset":…}`, `{"op":"delete","db":…,"key":…,"epoch":…,"offset":…}`, `{"op":"flushdb","db":…}`, `{"op":"flushall"}`, `{"op":"swapdb","db":…,"other":…}`, `{"op":"resync","epoch":…}`, `{"op":"resync-done","epoch":…}`, `{"op":"state","state":{…}}`. `dsn` is a file path (appended to, `fsync` after each batch) or `-` for stdout. `LoadState` returns the last `state` line of the file (none for stdout). Caps: not transactional; the state line is written after the data. `ReadImage` replays the lines, applying the same `(epoch, offset)` guard and the epoch sweep at `resync-done`.

- [ ] **Step 1: Write the failing tests.**
  - `TestJSONL_RoundTrip`: Apply a batch with an upsert of each type, a delete and each barrier; `ReadImage` gives the expected `Keys` and `State`.
  - `TestJSONL_ReplayIsNoOp`: Apply the same batch twice → same image.
  - `TestJSONL_OlderChangeIgnored`: `(epoch 1, offset 100)` then `(epoch 1, offset 50)` for the same key → image keeps offset 100; `(epoch 2, offset 10)` wins over `(1, 100)`.
  - `TestJSONL_ResyncSweep`: rows at epoch 1; resync epoch 2 puts one of them → after `resync-done` only that row is left.
  - `TestJSONL_LoadState`: after two batches, `LoadState` returns the second state; for `-` it returns `false`.
  - `TestRegistry`: `LookupDriver("jsonl")` works; unknown name → error listing `DriverNames()`.
- [ ] **Step 2: Run and see them fail.**
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run and see them pass.**
- [ ] **Step 5: Commit** `feat(sinkcore): driver interface and a jsonl driver`

---

### Task 8: The sink loop: apply, cut, write

**Files:**
- Create: `src/internal/sinkcore/sink.go`
- Test: `src/internal/sinkcore/integration/oracle_test.go` (helpers), `src/internal/sinkcore/integration/sink_test.go`

**Interfaces:**
- Consumes: Tasks 2–7.
- Produces:
  ```go
  type Config struct {
      Name          string        // sink name; default "default"
      Source        SourceConfig
      Driver        string        // registered name
      DriverConfig  map[string]string
      Filter        Filter
      Databases     int           // default 16
      BatchInterval time.Duration // default 200ms
      BatchKeys     int           // default 10000
      BatchBytes    int64         // default 32 MiB
      MaxValueBytes int64         // default 16 MiB
      CheckpointPath     string        // default "sink.dcs"; "" disables
      CheckpointInterval time.Duration // default 60s
      MetricsAddr   string        // default "" (off)
      Log           *slog.Logger
  }
  func (c *Config) Defaults() // fills zero values with the defaults above
  type Sink struct{ /* … */ }
  func New(cfg Config) (*Sink, error)
  // Run attaches and streams until ctx is done; then it commits a last cut,
  // writes a checkpoint and closes the driver. It reconnects on source errors
  // (1 s, doubling to 30 s) and returns only on ctx cancel or a fatal error
  // (ErrPrefixOwned, ErrNotDistCache, a failed Migrate).
  func (s *Sink) Run(ctx context.Context) error
  func (s *Sink) Metrics() Metrics // Task 10 fills in the HTTP side
  type Metrics struct {
      State string // "connecting", "full-sync", "rebuilding", "streaming"
      ShadowOffset, SQLOffset, SQLLagBytes int64
      SQLLagSeconds float64
      Epoch int64
      Batches, ChangesWritten, FullResyncs, PartialResyncs, DBErrors int64
      LastBatchChanges int
      LastBatchDuration time.Duration
  }
  ```
- Loop (one apply goroutine, one writer goroutine):
  - Apply goroutine: `Source.Next` → track MULTI depth from the command name (`MULTI` +1, `EXEC`/`DISCARD` −1) → `Shadow.Apply` (except `PING`, `REPLCONF`) → `Tracker.AddBytes(n)` → advance the shadow offset. A cut happens only at depth 0, when no batch is in flight, and when one of: `BatchInterval` elapsed since the last cut and something is pending; pending keys ≥ `BatchKeys`; pending bytes ≥ `BatchBytes`. It also wakes on a ticker so an idle stream still cuts. A `REPLCONF ACK <shadow offset>` goes out every second.
  - Cut: `Tracker.Take()`, then for each key `Shadow.View` → upsert (`DecodeValue`) or delete; each `Reload` db adds every key from `Shadow.ScanDB`. All changes carry the cut offset and the current epoch. `Batch.State` carries replid, cut offset, epoch, filter hash. The batch goes to the writer.
  - Writer: `Driver.Apply`; on error increment `DBErrors`, hand the `Pending` back to the apply goroutine (`Tracker.Requeue`), wait (100 ms doubling to 10 s), then the next cut is retaken from the shadow. On success update `SQLOffset` and, if a checkpoint is waiting for this offset, publish it (Task 9).
  - `SQLLagSeconds` = now − oldest uncommitted change (0 when none); `SQLLagBytes` = shadow offset − SQL offset.
- In this task, startup always does a full sync (`PSync("",0)`) into a new epoch using the Task 9 rebuild path stubbed as: `BeginResync`, `Put` everything from `Shadow.Snapshot` in chunks of 5000, `Finish`. Task 9 adds resume and the checkpoint.

- [ ] **Step 1: Write the oracle helpers** in `oracle_test.go`:
  - `startSink(t, addr string, mutate func(*sinkcore.Config)) (path string, stop func())`: jsonl to a temp file, `BatchInterval` 20ms, `CheckpointPath` in `t.TempDir()`.
  - `waitSynced(t, s *sinkcore.Sink, c *testutil.Client)`: waits until `Metrics().SQLOffset >= master_repl_offset` read after the last write.
  - `assertMatches(t, c *testutil.Client, path string, f sinkcore.Filter)`: for every db 0–15, `SCAN` all keys; for each key `DUMP` → `storage.DecodeValue` → `sinkcore.DecodeValue` → `Change.JSON()`, `TYPE`, and `PEXPIRETIME`; compare with `jsonl.ReadImage`'s row (JSON bytes, type, expiry); also no image row for a key the server lacks or the filter excludes.
- [ ] **Step 2: Write the failing tests** in `sink_test.go`:
  - `TestSink_OracleByFamily`, one subtest per family, each starting from an empty server and running its script, then `waitSynced` and `assertMatches`:
    - `strings`: `SET`, `INCR`, `INCRBYFLOAT`, `APPEND`, `SETRANGE`, `GETEX … PX`, `GETDEL`, `MSET`, `SETBIT`, `BITOP AND`
    - `lists`: `RPUSH`, `LINSERT`, `LSET`, `LMOVE`, `LTRIM`, `LPOP` to empty
    - `hashes`: `HSET`, `HINCRBYFLOAT`, `HDEL`, `HEXPIRE` (field TTL), binary field
    - `sets`: `SADD`, `SINTERSTORE`, `SMOVE`, `SPOP`
    - `zsets`: `ZADD` with `+inf`, `ZINCRBY`, `ZUNIONSTORE`, `GEOADD`, `ZREMRANGEBYRANK`
    - `hll`: `PFADD`, `PFMERGE`
    - `streams`: `XADD`, `XDEL`, `XTRIM` (metadata only)
    - `keys`: `RENAME`, `COPY … DB 3`, `MOVE`, `DUMP`+`RESTORE`, `EXPIRE`, `PERSIST`, `SORT … STORE`, `UNLINK`
    - `tx-and-scripts`: `MULTI`/`EXEC`, `EVAL` writing two keys, `FUNCTION LOAD` + `FCALL`
    - `barriers`: `FLUSHDB`, `SWAPDB 0 1`, `FLUSHALL`, writes after each
    - `expiry`: `SET k v PX 50`, wait 200 ms, `GET k` (lazy DEL) → row gone
    - `swapdb-dbs-filter`: filter DBs `[0]`; keys in db 0 and 5; `SWAPDB 0 5` → db 0 image equals server db 0
    - `include-exclude`: include `user:*`, exclude `user:tmp:*`; `RENAME user:tmp:1 user:1` makes `user:1` appear
  - `TestSink_MultiIsAtomicInBatches`: a recording driver wraps jsonl; 500 rounds of `MULTI; SET a i; SET b i; EXEC`; every recorded batch that holds `a` or `b` holds both with equal values.
  - `TestSink_DriverOutageCatchesUp`: a wrapper driver fails every `Apply` for 2 s; writes continue meanwhile; afterwards image matches, `DBErrors > 0`, `FullResyncs == 1` (the initial sync only), and the server's `INFO replication` shows `connected_sinks:1` the whole time.
  - `TestSink_LagMetrics`: with a driver that sleeps 300 ms per Apply, `SQLLagSeconds > 0` while writing and returns to 0 after `waitSynced`.
- [ ] **Step 3: Run and see them fail:** `go test ./src/internal/sinkcore/integration -run Sink` → FAIL.
- [ ] **Step 4: Implement `New` and `Run`.**
- [ ] **Step 5: Run and see them pass:** `go test -race ./src/internal/sinkcore/...` → PASS. A failing oracle subtest names a command whose post-image is wrong: fix the observer call site (Task 2) rather than special-casing the sink.
- [ ] **Step 6: Commit** `feat(sinkcore): stream into a shadow and write coalesced post-images in batches`

---

### Task 9: Checkpoint, resume and rebuild

**Files:**
- Create: `src/internal/sinkcore/resume.go`
- Modify: `src/internal/sinkcore/sink.go`
- Test: `src/internal/sinkcore/resume_test.go` (unit), `src/internal/sinkcore/integration/resume_test.go`

**Interfaces:**
- Produces:
  ```go
  const checkpointAux = "distcache-sink" // aux record: JSON {"name","replid","offset"}
  type checkpointInfo struct{ Name, ReplID string; Offset int64 }
  // startPlan decides how to start from the SQL state and the checkpoint.
  type startPlan struct {
      LoadCheckpoint bool
      PSyncID        string // "" = full sync
      PSyncOffset    int64
      ReplayUntil    int64  // no cut commits until the shadow offset reaches this (the SQL offset)
      Rebuild        bool   // filter hash changed: rebuild from the local shadow after replay
  }
  func planStart(sql State, haveSQL bool, cp checkpointInfo, haveCP bool, name, filterHash string) startPlan
  ```
- Rules: `LoadCheckpoint` only when SQL state exists, the checkpoint exists and is readable, `cp.Name == name`, `cp.ReplID == sql.ReplID`, `cp.Offset <= sql.Offset`, and SQL is not `ResyncInProgress`. Then `PSyncID = cp.ReplID`, `PSyncOffset = cp.Offset`, `ReplayUntil = sql.Offset`, `Rebuild = sql.FilterHash != filterHash`. Otherwise a full sync.
- Checkpoint: the snapshot instant is taken inside a cut (`Shadow.WriteSnapshot` with `cut` running while the apply goroutine is at that cut's offset), written to `<path>.tmp`, fsynced, and **renamed to `<path>` only after the batch for that cut is committed**. A failed commit leaves the old checkpoint in place. Taken every `CheckpointInterval` and at clean shutdown.
- Full sync / rebuild (`+FULLRESYNC`, or `Rebuild`): epoch E+1; `BeginResync` commits `ResyncInProgress=true` with the new epoch; `Put` every filtered key from `Shadow.Snapshot` taken at offset O in chunks of 5000; `Finish(State{Offset:O, Epoch:E+1, ResyncInProgress:false, …})`. Cuts are not committed until `Finish` returns; the tracker keeps collecting.
- `+CONTINUE <id>` with a different id: the new replid goes into the next batch's state.

- [ ] **Step 1: Write the failing tests.**
  - Unit `TestPlanStart`, table: no SQL → full; SQL + no checkpoint → full; matching → load with `ReplayUntil == sql.Offset`; `cp.Offset > sql.Offset` → full; other replid → full; other name → full; `ResyncInProgress` → full; filter hash differs → load + `Rebuild`.
  - `TestSink_RestartResumesFromCheckpoint`: run, write 1000 keys, wait, stop (ctx cancel); write 100 more; restart → `PartialResyncs == 1`, `FullResyncs == 0` on the second run; the server's `sync_partial_ok` grew by 1 and `sync_full` did not; image matches.
  - `TestSink_CheckpointBehindSQLReplays`: `CheckpointInterval` 1h, so the only checkpoint is the one after the first cut (offset X); write more and wait until SQL is at Y > X; stop without the shutdown checkpoint (unexported test switch `skipFinalCheckpoint`, exposed through `export_test.go`); restart → resumes from X, no batch is committed with an offset below Y (recording driver), image matches.
  - `TestSink_BacklogOverflowRebuilds`: server `repl-backlog-size 16kb`; stop sink; delete 10 keys and write 1 MiB; restart → `FullResyncs == 1`, image epoch = previous + 1, deleted keys gone, image matches.
  - `TestSink_FilterChangeRebuildsLocally`: run with all keys; restart with include `user:*` → server `sync_full` unchanged, image holds only `user:*` keys, state `FilterHash` updated.
  - `TestSink_SourceRestartedOffsetsReset`: server without persistence; sink synced at a large offset; restart the server on the same port (fresh replid, small offset), write `SET after 1` → `FullResyncs` grows, image has `after` and nothing older.
  - `TestSink_CheckpointLoadsAsDumpFile`: copy `sink.dcs` as `dump.dcs` into a new server's dir → it starts and `DBSIZE` and every value match the source.
- [ ] **Step 2: Run and see them fail.**
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run and see them pass:** `go test -race ./src/internal/sinkcore/...`.
- [ ] **Step 5: Commit** `feat(sinkcore): resume from a local checkpoint and rebuild after a full resync`

---

### Task 10: Metrics endpoint

**Files:**
- Create: `src/internal/sinkcore/metrics.go`
- Test: `src/internal/sinkcore/metrics_test.go` (unit, `httptest`)

**Interfaces:**
- Produces:
  ```go
  func (s *Sink) Handler() http.Handler // GET /metrics (Prometheus text 0.0.4), GET /status (JSON of Metrics)
  // ListenMetrics binds addr; a bare ":port" binds 127.0.0.1:port.
  func ListenMetrics(addr string) (net.Listener, error)
  ```
- Prometheus names (all gauges/counters with `sink="<name>"`): `distcache_sink_shadow_offset`, `distcache_sink_sql_offset`, `distcache_sink_sql_lag_bytes`, `distcache_sink_sql_lag_seconds`, `distcache_sink_epoch`, `distcache_sink_batches_total`, `distcache_sink_changes_written_total`, `distcache_sink_full_resyncs_total`, `distcache_sink_partial_resyncs_total`, `distcache_sink_db_errors_total`, `distcache_sink_last_batch_changes`, `distcache_sink_last_batch_seconds`, `distcache_sink_up{state="…"} 1`.
- `Run` starts the listener when `MetricsAddr != ""`.

- [ ] **Step 1: Write the failing tests:** `TestMetrics_Text` (every name above present once, `# TYPE` lines, no DSN or password from the config in the body), `TestMetrics_StatusJSON` (decodes into `Metrics`), `TestListenMetrics_LoopbackDefault` (`":0"` → address starts with `127.0.0.1:`).
- [ ] **Step 2: Run and see them fail.** **Step 3: Implement.** **Step 4: Run and see them pass.**
- [ ] **Step 5: Commit** `feat(sinkcore): Prometheus and JSON metrics endpoint`

---

### Task 11: The `src/sink` module and the `distcache-sink` command

**Files:**
- Create: `src/sink/go.mod`, `src/sink/cmd/distcache-sink/main.go`, `src/sink/cmd/distcache-sink/flags.go`, `src/sink/cmd/distcache-sink/flags_test.go`, `src/sink/internal/sinktest/sinktest.go`
- Modify: `Makefile`, `.github/workflows/ci.yml`, `.golangci.yml` if it lists paths

**Interfaces:**
- `go.mod`: `module github.com/rabbicse/distcache/src/sink`, `go 1.27`, `replace github.com/rabbicse/distcache => ../..`, `require github.com/rabbicse/distcache v0.0.0-00010101000000-000000000000`.
- Usage: `distcache-sink run [flags]`, `distcache-sink version` (prints `server.Version`), `distcache-sink help`.
- `run` flags: `--source host:port` (default `127.0.0.1:6379`), `--source-password-file`, `--name` (default `default`), `--target jsonl|sqlite|postgres` (required), `--target-dsn` (only for `jsonl` and `sqlite`; for `postgres` it is refused with `use --target-dsn-file or DISTCACHE_SINK_TARGET_DSN; a DSN on the command line shows up in ps`), `--target-dsn-file`, `--table-prefix` (default `dc_`), `--databases` (16), `--include` and `--exclude` (repeatable), `--dbs` (comma list), `--batch-interval`, `--batch-keys`, `--batch-bytes` and `--max-value-bytes` (sizes accept `kb`/`mb`/`gb` like redis.conf, via `config.ParseMemory` or its equivalent), `--checkpoint`, `--checkpoint-interval`, `--metrics-addr`, `--log-level`, `--log-format text|json`.
- Env: `DISTCACHE_SINK_SOURCE_PASSWORD`, `DISTCACHE_SINK_TARGET_DSN`. A file wins over the env var; a trailing newline in a file is trimmed.
- Logger: `logger.New` wrapped with `sinkcore.NewRedactingHandler(h, sourcePassword, dsnPassword, fullDSN)`. Startup logs `RedactDSN(dsn)` only. SIGINT/SIGTERM cancel the run context.
- `sinktest` (module-internal test helpers):
  ```go
  func StartServer(t testing.TB, mutate func(*config.Config)) (*server.Server, string) // wraps testutil
  func StartSink(t testing.TB, cfg sinkcore.Config) *sinkcore.Sink                    // runs until t.Cleanup
  func WaitSynced(t testing.TB, s *sinkcore.Sink, addr string)
  func PostgresDSN(t testing.TB) string // SINK_PG_DSN; skips when unset unless SINK_PG_REQUIRED=1 (then t.Fatal)
  func TablePrefix(t testing.TB) string // "t<8 random hex>_", tables dropped in t.Cleanup by the caller's driver test
  ```
- Makefile: `build` also runs `cd src/sink && go build -o ../../bin/distcache-sink ./cmd/distcache-sink`; new `build-sink`, `test-sink` (`cd src/sink && go test -race -count=1 ./...`); `lint` also runs in `src/sink`. CI: lint job lints `src/sink` and adds a step `Root module has no dependencies` (`! grep -q '^require' go.mod`); `test-linux` runs `make test-sink`; `test-other` (macOS) runs `make test-sink`.

- [ ] **Step 1: Write the failing tests** (`flags_test.go`, package `main`):
  - `TestParse_Defaults`: `run --target jsonl --target-dsn -` → a `sinkcore.Config` with every default from Global Constraints.
  - `TestParse_PostgresDSNFlagRefused`: `--target postgres --target-dsn x` → the exact error above.
  - `TestParse_SecretsFromFileAndEnv`: password file with `"pw\n"` → `pw`; env used when no file; file wins.
  - `TestParse_Sizes`: `--batch-bytes 64mb` → 67108864.
  - `TestRun_NeverLogsSecrets`: run against an in-process server with `requirepass s3cretpw` given by file and a jsonl target, plus a deliberately wrong DSN file for `postgres` pointing at a closed port with password `dsnpw`; capture the log output → neither `s3cretpw` nor `dsnpw` appears (run the jsonl case to sync, the postgres case to fail).
- [ ] **Step 2: Run and see them fail:** `cd src/sink && go test ./cmd/...` → FAIL.
- [ ] **Step 3: Implement**, `go mod tidy` in `src/sink`.
- [ ] **Step 4: Run:** `make build-sink test-sink` → PASS; `./bin/distcache-sink run --target jsonl --target-dsn - --source <a running server>` prints upsert lines when keys are set; `grep -c '^require' go.mod` at the root → 0.
- [ ] **Step 5: Commit** `feat(sink): distcache-sink command in its own module`

---

### Task 12: Driver conformance suite and the SQLite driver

**Files:**
- Create: `src/sink/drivertest/drivertest.go`, `src/sink/driver/sqlite/sqlite.go`, `src/sink/driver/sqlite/schema.go`, `src/sink/driver/sqlite/sqlite_test.go`
- Modify: `src/sink/cmd/distcache-sink/main.go` (blank import), `src/sink/go.mod` (`modernc.org/sqlite`)

**Interfaces:**
- Produces:
  ```go
  package drivertest
  type Harness struct {
      Open  func(t *testing.T, prefix, sinkName string) sinkcore.Driver // opened, migrated
      Query func(t *testing.T) *sql.DB                                  // read side
      Dialect string // "sqlite" or "postgres": decides how expires_at is compared
  }
  func Run(t *testing.T, h Harness) // runs every case below as a subtest
  ```
- Cases in `Run`: `MigrateTwice`; `ApplyAndLoadState`; `ReplayIsNoOp` (same batch twice → same rows, same `updated_at`); `OlderChangeIgnored`; `NewerEpochWinsOverLargerOffset` (`(2,10)` beats `(1,100)`); `DeleteGuarded` (a delete at an older `(epoch,offset)` leaves the row); `FlushDB`, `FlushAll`, `SwapDBWithCollidingKeys` (key `k` in both dbs, values swap); `ResyncSweep`; `BinaryKey` (`"\xff\x00"` round-trips, `key_text` NULL); `NumAndKeyText`; `Truncated` (`value` and `str_value` NULL, `truncated` true, `size` set); `LiveKeysView` (expired row hidden, others shown); `PrefixOwnedByAnotherSink` (second sink name on the same prefix → `errors.Is(err, sinkcore.ErrPrefixOwned)` with the exact message); `NoStateWithoutData` (`sinkcore.BeforeStateHook` returns an error → neither rows nor state changed); `StateWithoutDataImpossible` (same, checking the state row specifically).
- SQLite schema (prefix `p`): `pkeys(db INTEGER, key BLOB, key_text TEXT, type TEXT NOT NULL, value TEXT, str_value BLOB, num_value REAL, size INTEGER NOT NULL, truncated INTEGER NOT NULL, expires_at INTEGER /* unix ms */, epoch INTEGER NOT NULL, updated_offset INTEGER NOT NULL, updated_at TEXT NOT NULL, value_hash BLOB NOT NULL, PRIMARY KEY(db,key)) WITHOUT ROWID`; index on `key_text`; `psink_state(sink_name TEXT PRIMARY KEY, replid, offset, epoch, filter_hash, schema_version, resync_in_progress, updated_at)`; `pschema_version(version INTEGER)`; view `plive_keys` = `WHERE expires_at IS NULL OR expires_at > CAST(unixepoch('subsec')*1000 AS INTEGER)`.
- Writes: DSN is a file path; pragmas `journal_mode=WAL`, `synchronous=NORMAL`, `busy_timeout=5000`; `SetMaxOpenConns(1)`; one transaction per batch with prepared statements; upsert `ON CONFLICT(db,key) DO UPDATE SET … WHERE (pkeys.epoch, pkeys.updated_offset) < (excluded.epoch, excluded.updated_offset)`; `updated_at` and value columns keep their old values when `value_hash` is unchanged (only `epoch`/`updated_offset` move). SWAPDB: `UPDATE SET db = -(db+1) WHERE db IN (a,b)`, then `UPDATE SET db = CASE -(db+1) WHEN a THEN b ELSE a END WHERE db < 0`. Resync chunks commit one transaction per `Put`.

- [ ] **Step 1: Write `drivertest.Run`** with every case, and `TestSQLite` calling it with a temp file.
- [ ] **Step 2: Run and see it fail:** `cd src/sink && go test ./driver/sqlite` → FAIL.
- [ ] **Step 3: Implement**, register `"sqlite"`, add the blank import to the command.
- [ ] **Step 4: Run and see it pass**, then `go run ./cmd/distcache-sink run --target sqlite --target-dsn /tmp/x.db` against a server and `sqlite3 /tmp/x.db 'select key_text,type,value from dc_keys'` (if `sqlite3` is installed) shows the keys.
- [ ] **Step 5: Commit** `feat(sink): SQLite driver and a shared driver conformance suite`

---

### Task 13: The Postgres driver

**Files:**
- Create: `src/sink/driver/postgres/postgres.go`, `src/sink/driver/postgres/schema.go`, `src/sink/driver/postgres/postgres_test.go`
- Modify: `src/sink/cmd/distcache-sink/main.go` (blank import), `src/sink/go.mod` (`github.com/jackc/pgx/v5`), `.github/workflows/ci.yml`

**Interfaces:**
- Consumes: `drivertest.Run`, `sinktest.PostgresDSN`, `sinktest.TablePrefix`.
- Schema (prefix `p`, current schema): as SQLite but `key bytea`, `value jsonb`, `str_value bytea`, `num_value double precision`, `size bigint`, `truncated boolean`, `expires_at timestamptz`, `epoch bigint`, `updated_offset bigint`, `updated_at timestamptz DEFAULT now()`, `value_hash bytea`; index `pkeys_key_text` on `key_text text_pattern_ops`; `CREATE OR REPLACE VIEW plive_keys … WHERE expires_at IS NULL OR expires_at > now()`. Migrations run in one transaction under `pg_advisory_xact_lock(hashtext('distcache-sink:' || prefix))`.
- Apply: one transaction: barriers first; `CopyFrom` into `ON COMMIT DROP` temp tables (`p_stage_up`, `p_stage_del`); `INSERT … SELECT … ON CONFLICT (db,key) DO UPDATE … WHERE (t.epoch, t.updated_offset) < (excluded.epoch, excluded.updated_offset)`; `DELETE … USING p_stage_del d WHERE … AND (t.epoch, t.updated_offset) < (d.epoch, d.updated_offset)`; `sinkcore.BeforeStateHook`; upsert the state row. Same SWAPDB algorithm as SQLite. Connection via `pgxpool`; errors are returned without the DSN.
- CI `test-linux`: service `postgres: image postgres:17, env POSTGRES_PASSWORD: sinktest, ports 5432:5432, health check pg_isready`; job env `SINK_PG_DSN: postgres://postgres:sinktest@127.0.0.1:5432/postgres?sslmode=disable` and `SINK_PG_REQUIRED: "1"`.

- [ ] **Step 1: Write `TestPostgres`** calling `drivertest.Run` (prefix per test from `sinktest.TablePrefix`, tables and view dropped in cleanup), and `TestPostgres_ErrorsHideDSN` (wrong password `nopepw` → error text has no `nopepw`).
- [ ] **Step 2: Run and see it fail** with `SINK_PG_DSN` set (the controller provides it): `cd src/sink && go test ./driver/postgres` → FAIL. Without it: SKIP; with `SINK_PG_REQUIRED=1` and no DSN: FAIL with `SINK_PG_DSN is required`.
- [ ] **Step 3: Implement**, register `"postgres"`.
- [ ] **Step 4: Run and see it pass** with `SINK_PG_DSN`.
- [ ] **Step 5: Commit** `feat(sink): Postgres driver with COPY batches`

---

### Task 14: Functional scenarios

**Files:**
- Create: `src/test/functional/sink_test.go`, `src/sink/test/functional/doc.go`, `src/sink/test/functional/scenarios_test.go`
- Modify: `Makefile` (`test-functional` also runs `cd src/sink && go test -race -count=1 ./test/functional/...`)

- [ ] **Step 1: Write the root scenario** `TestSink_BesideAReplica` (jsonl): an app writes sessions to a master with one replica and one sink; `WAIT 1 1000` returns 1; `INFO replication` shows `connected_slaves:1` and `connected_sinks:1`; `ROLE` lists one replica; the replica's data and the jsonl image both match the master.
- [ ] **Step 2: Write the sink-module scenarios**, each run against SQLite and, when `SINK_PG_DSN` is set, Postgres (`for _, target := range targets(t)`):
  - `TestScenario_SessionStore`: 200 `HSET session:<id> user … plan …` with `EX 3600`, 20 sessions deleted, 10 expire (short TTL; read them to trigger DEL). An analyst query (`SELECT value->>'plan', count(*) FROM dc_live_keys WHERE key_text LIKE 'session:%' GROUP BY 1` on Postgres; `json_extract(value,'$.plan')` on SQLite) matches counts computed from the app's own record.
  - `TestScenario_Leaderboard`: `ZINCRBY board` from 50 players; the SQL zset JSON in score order equals `ZRANGE board 0 -1 WITHSCORES`.
  - `TestScenario_Counters`: `INCRBY page:<n>` from 20 goroutines; `SELECT sum(num_value) FROM dc_keys WHERE key_text LIKE 'page:%'` equals the sum of `GET`s.
- [ ] **Step 3: Run:** `make test-functional` → PASS (Postgres variants SKIP without the DSN).
- [ ] **Step 4: Commit** `test(functional): sink scenarios queried as an analyst would`

---

### Task 15: End to end with the built binaries

**Files:**
- Create: `src/sink/test/e2e/doc.go`, `src/sink/test/e2e/helpers_test.go`, `src/sink/test/e2e/e2e_test.go`
- Modify: `Makefile` (`test-e2e` also runs `cd src/sink && go test -race -count=1 ./test/e2e/...`)

**Interfaces:**
- Helpers build `distcache-server` (from the repository root, `../../../..`) and `distcache-sink` into a temp dir once per package (`TestMain`), and start processes with free ports and `--web-port 0`. A stdlib TCP proxy (`newProxy(t, target) (addr string, cut func(), restore func())`) sits between the sink and Postgres.

- [ ] **Step 1: Write the tests** (SQLite unless noted):
  - `TestE2E_ServerKillAndRestart`: server with `--appendonly yes`; kill -9 the server, restart it on the same dir and port; the sink reconnects (partial if the replid and offset survive, otherwise a full resync) and SQL matches the server.
  - `TestE2E_SinkKill9Resumes`: kill -9 the sink after a checkpoint; write more; restart → the server's `sync_partial_ok` grew and `sync_full` did not; SQL matches.
  - `TestE2E_PostgresOutage` (Postgres, through the proxy): cut for 30 s while a writer runs; the sink keeps `connected_sinks:1` on the server; after restore, SQL matches within 10 s, and the sink's `/status` shows `full_resyncs` unchanged.
  - `TestE2E_AttachToReplica`: master → replica (`--replicaof`) → sink attached to the replica with `repl-backlog-size 64mb` on the replica; writes to the master appear in SQL; the master's INFO shows no sink, the replica's shows `connected_sinks:1`.
  - `TestE2E_SignalsShutDownCleanly`: SIGTERM → exit code 0, `sink.dcs` present and newer than the start.
- [ ] **Step 2: Run:** `make test-e2e` (with `SINK_PG_DSN` for the outage test) → PASS.
- [ ] **Step 3: Commit** `test(e2e): sink processes against real server processes`

---

### Task 16: Load

**Files:**
- Create: `src/sink/test/load/doc.go`, `src/sink/test/load/sink_load_test.go` (`//go:build load`)
- Modify: `Makefile` (`test-load` also runs `cd src/sink && go test -tags load -count=1 -timeout 60m -v ./test/load/...`), `.github/workflows/ci.yml` (short run with `LOAD_DURATION=2s`)

**Interfaces:**
- Knobs: `LOAD_ADDR`, `LOAD_PASSWORD`, `LOAD_DURATION` (5s), `LOAD_CLIENTS` (50), `LOAD_PIPELINE` (16), `LOAD_SINK_LAG_MAX` (default 5s), `LOAD_REPORT`. Target: Postgres when `SINK_PG_DSN` is set, else SQLite.

- [ ] **Step 1: Write the scenarios:**
  - `TestLoad_SinkKeepsUp`: a sustained mix (SET, INCR, HSET, ZADD, LPUSH+LTRIM, DEL, EXPIRE) over 10,000 keys. Invariants: the server's `sync_full` grows by exactly 1 (the initial sync) for the whole run; `sql_lag_seconds` sampled every 100 ms never exceeds `LOAD_SINK_LAG_MAX`; after writes stop, SQL equals the server (`assertMatches`-style comparison over SQL rows); no client errors.
  - `TestLoad_SlowDatabaseDoesNotTouchServer` (Postgres only): a trigger `BEFORE INSERT OR UPDATE ON <prefix>keys FOR EACH STATEMENT EXECUTE FUNCTION pg_sleep_trigger()` sleeping 200 ms. Run the same mix twice, once with the trigger and once without, both with the sink attached. Invariants: the sink stays attached (`connected_sinks:1` throughout), no full resync beyond the initial one, SQL converges after writes stop. The report lists server p50/p99 for both runs as measured; the test asserts p99 only when `LOAD_P99_MAX` is set.
- [ ] **Step 2: Run:** `make test-load LOAD_DURATION=5s` → PASS; record the reported numbers as measured in the task report.
- [ ] **Step 3: Commit** `test(load): sink lag and server latency under sustained writes`

---

### Task 17: Smoke, release archives and deployment files

**Files:**
- Create: `src/sink/test/smoke/doc.go`, `src/sink/test/smoke/smoke_test.go` (`//go:build smoke`), `deploy/docker/Dockerfile.sink`, `deploy/docker/docker-compose.sink.yml`, `deploy/systemd/distcache-sink.service`, `deploy/kubernetes/overlays/sink/kustomization.yaml`, `deploy/kubernetes/overlays/sink/sink-deployment.yaml`
- Modify: `Makefile` (`test-smoke` also runs the sink smoke; new `docker-sink`), `scripts/release.sh`, `.github/workflows/ci.yml` (package job), `.github/workflows/release.yml` if it builds images

**Interfaces:**
- Smoke: without `SMOKE_ADDR` it builds both binaries and runs a local server; with `SMOKE_ADDR` it runs only when `SMOKE_SINK=1` (uses `SMOKE_PASSWORD`). Steps: start `distcache-sink run --target sqlite` against the target, `SET smoke:sink:<rand> v`, poll SQLite for the row (≤ 10 s), `DEL` it, poll until the row is gone, stop the sink. Total under 30 s.
- `release.sh`: each archive also holds `distcache-sink` built with `(cd src/sink && CGO_ENABLED=0 GOOS=… GOARCH=… go build -trimpath -ldflags "$LDFLAGS" -o "$stage/distcache-sink$ext" ./cmd/distcache-sink)`; Linux archives also hold `distcache-sink.service`. The header comment lists the new binary.
- `Dockerfile.sink`: same two-stage pattern as `Dockerfile` (distroless static, nonroot, `/data` for `sink.dcs`), `ENTRYPOINT ["/distcache-sink"]`, `CMD ["run","--checkpoint","/data/sink.dcs"]`. `make docker-sink` builds `distcache-sink:dev`.
- Compose: `distcache` + `postgres:17` + `distcache-sink` with the DSN in a secret file and `repl-backlog-size 64mb` on the server.
- Kubernetes overlay `sink`: a Deployment of one `distcache-sink` pointed at the replica service from the `replication` overlay, DSN and password from a Secret mounted as files, metrics on 127.0.0.1.

- [ ] **Step 1: Write the smoke test**; run `make test-smoke` → PASS.
- [ ] **Step 2: Packaging:** `make dist` → every archive lists `distcache-sink` (`tar -tzf dist/*linux-amd64.tar.gz | grep distcache-sink`); `make docker-sink` builds; `docker run --rm distcache-sink:dev version` prints the version; `kubectl kustomize deploy/kubernetes/overlays/sink` renders. If a `GOOS/GOARCH` pair cannot build modernc sqlite, stop and report it rather than dropping the target.
- [ ] **Step 3: CI package job:** build the sink image, run the container smoke with `SMOKE_SINK=1`, render the new overlay.
- [ ] **Step 4: Commit** `build: ship distcache-sink in release archives, an image and deployment examples`

---

### Task 18: Documentation

**Files:**
- Create: `docs/guides/05-sink.md`
- Modify: `docs/architecture.md` (new section "Sinks" after "6. Replication"), `docs/diagrams/src/replication.sequence.json` and `docs/diagrams/replication.svg` (a sink lane; regenerate with `scripts/diagrams.sh` when `ARCHIFY` is available, otherwise edit the JSON and say the SVG needs regenerating), `docs/redis-compatibility.md` (`REPLCONF capa sink`, `sink-name`, the INFO lines), `docs/testing.md` (the sink module's suites, `SINK_PG_DSN`, `SINK_PG_REQUIRED`, `LOAD_SINK_LAG_MAX`, `SMOKE_SINK`), `CLAUDE.md` (the `src/sink` module, `make build-sink test-sink`, root stays stdlib-only), `README.md` (one sentence and a link), `docs/features.md` if it lists features

- [ ] **Step 1: Write the guide:** what the sink is and is not (not the primary store, off the write path, one-way); quick start with SQLite and with Postgres (compose file); flag reference with defaults matching Global Constraints; filters; schema reference with example queries for both databases (`value->>'field'`, `json_extract`, `dc_live_keys`); lag metrics and the endpoint; resume, checkpoint and resync behaviour; sizing (RAM equals the dataset; `repl-backlog-size 64mb`; attach to a replica); security (secrets by file or env, protected mode needs `requirepass`, no TLS yet so use a private network or tunnel, `sink.dcs` is plaintext until encryption at rest lands, the SQL copy is plaintext unless the database encrypts it); `sink.dcs` loads as `dump.dcs` for recovery.
- [ ] **Step 2: Check:** every default and flag name in the docs matches `distcache-sink help` output; links resolve (`grep -o '](\.[^)]*)' … | xargs test -e`).
- [ ] **Step 3: Full check:** `go vet ./...`, `gofmt -l src` empty, `make test test-sink test-e2e test-smoke`, `make test-load LOAD_DURATION=2s`, and with `SINK_PG_DSN` set `SINK_PG_REQUIRED=1 make test-sink`. All PASS.
- [ ] **Step 4: Commit** `docs: distcache-sink guide, architecture and compatibility notes`

---

## Later (not in this plan)

- **Phase 2:** stream entries table; member tables per prefix (`dc_hash_fields`, `dc_set_members`, `dc_zset_members`, `dc_stream_entries`) with row deltas for HSET/HDEL/SADD/SREM/ZADD/ZREM/ZINCRBY/XADD/XDEL; typed per-prefix tables with a `cast-error` policy; `max-value-bytes` tuning; a resync `swap` mode; a resync that skips unchanged rows entirely (seen-set sweep) so Postgres writes no new row versions for them; sinks on the web console's Replication page.
- **Phase 3:** `distcache-sink restore` from the generic table; TLS to the source once the server supports it.
- **Phase 4:** MySQL, Kafka (franz-go), ClickHouse, Cassandra drivers behind build tags.
- `sink.dcs` adopts the encryption-at-rest key source once the `encryption-at-rest` branch is merged.
