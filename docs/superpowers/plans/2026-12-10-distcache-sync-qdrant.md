# distcache-sync with a Qdrant target: implementation plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A separate program that mirrors chosen vector sets from DistCache into Qdrant and can load them back.

**Architecture:** `distcache-sync` attaches as a replica, applies the stream to an in-process mirror server, tracks which elements changed, and at each batch cut writes their current state to Qdrant over REST. Positions are acknowledged only after Qdrant confirms.

**Tech Stack:** Go 1.27 standard library (`net/http`, `encoding/json`, `crypto/sha1`); Qdrant REST API.

**Spec:** [docs/superpowers/specs/2026-12-10-vector-search-qdrant-gpu-design.md](../specs/2026-12-10-vector-search-qdrant-gpu-design.md), §4. Background: `2026-12-04-write-behind-sync-design.md` on branch `write-behind-sync-design` (§4 replica handshake, §7, §10).

**Depends on:** vector sets (`wave2/vectorset`) merged into master. Tasks 1 to 4 can be built before that; Tasks 5 to 8 need it.

## Global Constraints

- Root module stays standard library only.
- No existing server function changes behaviour; the only server addition is `src/internal/server/embed.go`, which `distcache-server` never calls.
- Secrets come from files or the environment, never argv, and are never logged.
- Batch defaults: 500 points or 200 ms. Every Qdrant write uses `wait=true`.
- Point ID: UUIDv5 of `(db, key, element)`. Payload fields: `_key`, `_element`, `_db`, `_norm`, `_quant`, `_gen`, `attr`. Distance `Cosine`.
- No change is dropped silently: skipped keys are logged and counted on the status page; a rejected request stops the sync.
- Commits by the configured git user, no trailers. Doc comment on every file and func.
- Implementers run `go build`, `go vet`, `go test` locally only; Docker and Qdrant tests run on the test server by the controller.

## Simplification against the spec

A restart of `distcache-sync` does a full resync with mark-and-sweep. The mirror is in memory, and checkpointing it to resume partially is left for later. The state directory holds only the generation number.

## Review Focus

1. A key or element name that is not valid UTF-8: stored base64 with payload `_enc:"base64"` and restored byte for byte (Task 4, Task 8).
2. A key overwritten with another type (`SET docs:1 x`) or renamed outside the rule's pattern: its points are deleted (Task 5).
3. A collection that already exists with a different dimension: the key is skipped and reported, other keys keep syncing (Task 4, Task 6).
4. Qdrant down for minutes while writes continue: the replication link stays drained, memory grows only with distinct changed elements, and all changes arrive after recovery (Task 6).
5. An element added and removed within one batch: Qdrant ends without it (Task 5).

---

## File structure

| File | Responsibility |
|---|---|
| `src/internal/server/embed.go` | exported hooks to run a server as an in-process mirror |
| `src/internal/vsync/link.go` | replica side of replication: handshake, snapshot, command stream, ACK |
| `src/internal/vsync/config.go` | config file and key rules |
| `src/internal/vsync/qdrant/client.go` | Qdrant REST calls |
| `src/internal/vsync/dirty.go` | which keys and elements a command changed |
| `src/internal/vsync/engine.go` | batching, planning, full sync, position, retry |
| `src/internal/vsync/status.go` | HTTP status |
| `src/internal/vsync/restore.go` | Qdrant to DistCache |
| `src/cmd/distcache-sync/main.go` | flags and wiring |

### Task 1: Mirror server hooks

**Files:** Create `src/internal/server/embed.go`; test `src/internal/server/embed_test.go`.

**Interfaces — Produces:**
```go
func NewMirror(cfg *config.Config, log *slog.Logger) *Server        // New without Start; replica mode, so it never expires keys itself
func (s *Server) LoadMirror(r *bufio.Reader) error                  // empties the keyspace, then loadSnapshot
func (s *Server) ApplyReplicated(args [][]byte) error               // runs as the master link would; error if the reply is an error
func CommandKeys(args [][]byte) (keys []string, ok bool)            // from the command table's positions and Keys funcs
```
Reads go through the existing `(*Server).NewSession()` and `Session.Exec`.

- [ ] Write `TestMirrorAppliesStream`: apply `SELECT 1`, `SET k v PXAT 1` and `MULTI`/`HSET h f 1`/`EXEC`; a session on DB 1 still reads `k` = `v` (no expiry in a mirror) and `h.f` = `1`.
- [ ] Write `TestMirrorLoadsSnapshot`: encode a snapshot from a normal test server, `LoadMirror` it twice, `DBSIZE` equals the source's.
- [ ] Write `TestApplyReplicatedReportsError`: `ApplyReplicated` of `NOSUCHCMD` returns a non-nil error; `CommandKeys` of `RENAME a b` returns `[a b]`.
- [ ] Run `go test ./src/internal/server -run Mirror`; expect build failure. Implement. Run again; expect PASS.
- [ ] `go build ./src/cmd/distcache-server && go tool nm distcache-server | grep -c NewMirror` prints `0`. Commit.

### Task 2: Replication link

**Files:** Create `src/internal/vsync/link.go`; test `link_test.go`.

**Interfaces — Produces:**
```go
type LinkConfig struct { Addr, Password string; Timeout time.Duration }
type Handler interface {
	FullSync(replID string, offset int64, snapshot *bufio.Reader) error
	Command(args [][]byte, endOffset int64) error
}
// RunLink connects and delivers until ctx ends or an error; ack() supplies the offset sent every second.
func RunLink(ctx context.Context, cfg LinkConfig, h Handler, ack func() int64) error
```

- [ ] Write `TestLinkDeliversSnapshotThenCommands` against `testutil.StartServer`: write `SET a 1` before connecting and `SET b 2` after; the handler gets one `FullSync` then `SET b 2`, and `endOffset` equals the server's `master_repl_offset`.
- [ ] Write `TestLinkAcksCommittedOffset`: `ack` returns 0; `INFO replication` shows the replica at `offset=0`.
- [ ] Write `TestLinkAuth`: with `requirepass`, a wrong password returns an error containing `WRONGPASS`, and the error text does not contain the password.
- [ ] Implement the handshake in §4 of the background document (`AUTH`, `PING`, `REPLCONF listening-port 0`, `REPLCONF capa eof capa psync2`, `PSYNC ? -1`). Run tests; expect PASS. Commit.

### Task 3: Config and rules

**Files:** Create `src/internal/vsync/config.go`; test `config_test.go`.

**Interfaces — Produces:**
```go
type Rule struct { Pattern, Collection string }
type Config struct { Source, SourcePasswordFile, QdrantURL, QdrantAPIKeyFile, StateDir, StatusAddr string; BatchPoints int; BatchDelay time.Duration; Rules []Rule }
func Load(path string) (*Config, error)
func (c *Config) RuleFor(key string) (Rule, bool)   // first match; glob semantics of ds.Match
```
Directives, redis.conf style: `source`, `source-password-file`, `qdrant-url`, `qdrant-api-key-file`, `state-dir`, `status-addr` (default `127.0.0.1:7381`), `batch-points` (500), `batch-delay-ms` (200), `sync vectorset "<glob>" collection <name>`.

- [ ] Write `TestLoad` (the spec's three-line example parses, defaults filled), `TestLoadRejects` (unknown directive, no `sync` line, bad collection name: each an error naming the line number) and `TestRuleFor` (`docs:*` matches `docs:1`, not `doc:1`; first rule wins).
- [ ] Implement, using `secretfile` for the two files. Run; PASS. Commit.

### Task 4: Qdrant client

**Files:** Create `src/internal/vsync/qdrant/client.go`; test `client_test.go` against an `httptest` fake that records requests.

**Interfaces — Produces:**
```go
type Point struct { ID string; Vector []float32; Payload map[string]any }
func New(baseURL, apiKey string) *Client
func PointID(db int, key, element string) string
func (c *Client) EnsureCollection(ctx, name string, dim int) error        // creates with Cosine and indexes _key, _db, _gen; ErrDimension if it exists with another size
func (c *Client) Upsert(ctx, coll string, pts []Point) error
func (c *Client) Delete(ctx, coll string, ids []string) error
func (c *Client) DeleteKey(ctx, coll string, db int, key string) error    // filter on _db and _key
func (c *Client) DeleteDB(ctx, coll string, db int) error
func (c *Client) DeleteStale(ctx, coll string, gen uint64) error          // every point whose _gen != gen
func (c *Client) Scroll(ctx, coll string, offset string, limit int) (pts []Point, next string, err error)
type StatusError struct { Code int; Body string }                          // Retryable() true for 429 and 5xx
func EncodeName(s string) (value string, base64 bool)
func DecodeName(value string, base64 bool) (string, error)
```
Requests: `PUT /collections/{c}`, `PUT /collections/{c}/index`, `PUT /collections/{c}/points?wait=true`, `POST /collections/{c}/points/delete?wait=true`, `POST /collections/{c}/points/scroll`; header `api-key`.

- [ ] Write `TestPointIDStable` (same input same ID, UUID version 5 format, `(0,"a:b","c")` differs from `(0,"a","b:c")`: length-prefix the parts).
- [ ] Write `TestUpsertRequest`, `TestDeleteKeyFilter` (exact method, path, JSON body, `api-key` header).
- [ ] Write `TestEnsureCollectionDimension` (fake reports size 4, asking 8 returns `ErrDimension`).
- [ ] Write `TestErrors` (503 is retryable, 400 is not; the API key never appears in `err.Error()`) and `TestNameRoundTrip` with `"\xff\x00k"`.
- [ ] Implement. Run `go test ./src/internal/vsync/qdrant`; PASS. Commit.

### Task 5: Change tracking

**Files:** Create `src/internal/vsync/dirty.go`; test `dirty_test.go`.

**Interfaces — Consumes:** `server.CommandKeys`. **Produces:**
```go
type KeyID struct { DB int; Key string }
type KeyDirty struct { Whole bool; Elements map[string]struct{} }
type DirtySet struct { Keys map[KeyID]*KeyDirty; FlushDBs map[int]bool; db int; inMulti bool }
func (d *DirtySet) Observe(args [][]byte) error
func (d *DirtySet) Cuttable() bool        // false inside MULTI
func (d *DirtySet) Take() DirtySet        // returns the changes and resets them, keeping db
```

| Command | Effect |
|---|---|
| `VADD`, `VREM`, `VSETATTR` | that element |
| `FLUSHDB`, `FLUSHALL`, `SWAPDB` | `FlushDBs` for each database touched (`SWAPDB` also marks both for re-upsert) |
| `MOVE`, `COPY … DB n` | whole key in both databases |
| `SELECT`, `MULTI`, `EXEC`, `PING`, `REPLCONF`, `PUBLISH` | state only |
| any other command with keys | whole key, for every key |

- [ ] Write a table test `TestObserve` with one row per table line above, including `VADD k REDUCE 2 VALUES 3 1 2 3 el CAS Q8 SETATTR {}` and `VADD k FP32 <12 bytes> el` yielding element `el`.
- [ ] Write `TestAddThenRemoveSameBatch` (one element entry; the planner decides from the mirror) and `TestNotCuttableInsideMulti`.
- [ ] Implement. Run; PASS. Commit.

### Task 6: Engine

**Files:** Create `src/internal/vsync/engine.go`, `status.go`; test `engine_test.go` with a real source server, the mirror, and the fake Qdrant (move the fake into `qdrant/qdranttest`).

**Interfaces — Consumes:** Tasks 1 to 5. **Produces:**
```go
func NewEngine(cfg *Config, q *qdrant.Client, log *slog.Logger) (*Engine, error)
func (e *Engine) Run(ctx context.Context) error
type Status struct { Generation uint64; ReceivedOffset, CommittedOffset int64; LagSeconds float64; Points, Deletes int64; Skipped map[string]string; LastError string }
```
Planning at a cut: for `Whole` keys, `DeleteKey` then upsert every element if the key is still a vector set matching a rule; for elements, upsert if present in the mirror, else delete. One batch in flight; the applier keeps applying and accumulating while it commits. Retryable errors back off 100 ms doubling to 10 s; other errors stop `Run`. Full sync: increment generation (saved to `state-dir/generation`), upsert everything in scope with `_gen`, then `DeleteStale` per collection.

- [ ] Write `TestSyncAddUpdateRemove`: `VADD`, `VSETATTR`, `VREM`, `DEL`, `RENAME`, `FLUSHALL`, `PEXPIRE` 10 ms; after each, `eventually` the fake's points equal the vector sets' contents.
- [ ] Write `TestFullSyncSweepsStale`: a point with an old `_gen` is gone after start.
- [ ] Write `TestOutageThenRecover`: fake returns 503 while 10,000 `VADD`s on 100 elements run; committed offset does not advance; after recovery the fake holds exactly 100 points.
- [ ] Write `TestDimensionMismatchSkipsKey` (`Status.Skipped` names the key; another key still syncs) and `TestRejectedRequestStops` (400 makes `Run` return an error).
- [ ] Implement; serve `Status` as JSON on `status-addr`. Run `go test -race ./src/internal/vsync/...`; PASS. Commit.

### Task 7: Program, docs and real Qdrant

**Files:** Create `src/cmd/distcache-sync/main.go`, `docs/guides/06-qdrant-sync.md`; test `src/internal/vsync/real_test.go` (skips unless `QDRANT_URL` is set). Modify `Makefile` (build target), `README.md` (documentation table).

**Interfaces — Consumes:** `Load`, `NewEngine`. Usage: `distcache-sync <config-file>`.

- [ ] Implement `main` with signal handling. `go run ./src/cmd/distcache-sync /nonexistent` exits 1 naming the file.
- [ ] Write `TestRealQdrant`: sync 1,000 vectors, delete 100, count 900 points via `Scroll`.
- [ ] Write the guide: config, attaching to a replica (recommended) and why, status page, delivery guarantees, limits. Commit.
- [ ] Controller, on the test server: run a `distcache-qdrant` container, run the test with `QDRANT_URL`, and measure master `SET` throughput with the sync attached to a replica against the replica alone (gate: at least 97%). Record in the guide.

### Task 8: Restore

**Files:** Create `src/internal/vsync/restore.go`; test `restore_test.go`; modify `main.go`.

**Interfaces — Consumes:** `Client.Scroll`, `DecodeName`.
```go
type RestoreOptions struct { Collection, Target, PasswordFile string; Replace bool }
func Restore(ctx context.Context, q *qdrant.Client, o RestoreOptions) (restored int, err error)
```
Usage: `distcache-sync restore --config <file> --collection docs --to 127.0.0.1:6379 [--replace]`. Sends `VADD key VALUES n … element <quant> SETATTR attr` in pipelines of 500, each vector multiplied by `_norm`.

- [ ] Write `TestRestoreRoundTrip`: sync, `FLUSHALL` the source after stopping the engine, restore; `VCARD`, `VEMB` (within 1e-2) and `VGETATTR` match, including a non-UTF-8 element name.
- [ ] Write `TestRestoreRefusesExistingKey` (error names the key, nothing written to it) and the `Replace` case (key deleted once, then filled).
- [ ] Implement. Run; PASS. Add to the guide. Commit.
