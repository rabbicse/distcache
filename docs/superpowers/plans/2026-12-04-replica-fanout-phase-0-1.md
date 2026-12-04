# Replica fan-out, phases 0 and 1: Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Measure the replica fan-out baseline (phase 0), then make the master's per-write replication work independent of the replica count with one shared stream buffer read by per-replica writer goroutines (phase 1), keeping the replication stream byte-for-byte identical.

**Architecture:** `propagate` keeps its signature, call sites and `everActive` early return. It encodes each unit outside `p.mu` into a pooled buffer that leaves 64 bytes of headroom for a `SELECT`; under `p.mu` it adds the `SELECT` if needed and copies the bytes once into a linked list of 64 KiB blocks (`replStream`). The backlog is the newest whole blocks that cover `repl-backlog-size`. Each replica is a cursor (block, position) with its own writer goroutine that parks on a condition variable and sends with `writev` (`net.Buffers`), waiting 50 µs to batch small writes when it wrote recently. PSYNC `+CONTINUE` only places a cursor. `PING`/`GETACK` are appended once. Output limits, which part A enforces on the append path today, move to the server cron's 100 ms slot and measure each replica's usage as `end - sent`. `repl-backlog-ttl` drops the stream and clears `everActive`.

**Tech Stack:** Go 1.27, stdlib only (root module); go-redis only in the separate `src/test/e2e` module; bash + Docker for `scripts/bench-cluster.sh` (run by the controller only).

**Spec:** `docs/superpowers/specs/2026-12-04-replica-fanout-design.md` (approved, binding; its line numbers refer to `51cc533`, this plan refers to current master `21a07d0`).

## Global Constraints

- Root module: stdlib only. No new dependency anywhere except what `src/test/e2e/go.mod` already has.
- Idiomatic Go names; every file created or touched has a file-level doc comment and every new type/func a doc comment. `golangci-lint` style already in the repo: unchecked results are written `_ = f()` / `_, _ = fmt.Fprintf(...)` with a `// best-effort: ...` comment where the repo does that.
- The replication stream (bytes, order, `SELECT` placement, MULTI/EXEC wrapping, PING, GETACK, every offset, `+FULLRESYNC <id> <off>`, `+CONTINUE <id>`) stays **byte-for-byte identical**; `TestReplicationStream_Golden` (Task 1) must pass after every task.
- No regression on the 0-replica, AOF-off path: `if len(cmds) == 0 || !p.everActive.Load() { return }` stays the **first statement** of `propagate`, with nothing added before it. T4: `scripts/bench-compare.sh` new/old ≥ **0.97** at every point (median of 5); `make microbench` allocs/op unchanged, ns/op within 5%.
- Performance first: a change that slows the no-replica path is rejected; report regressions as measured.
- Lock order: `ioMu` → `p.mu` → `wakeMu` (`wakeMu` only after `p.mu` is released). Also `replication.mu` → `p.mu` (as `promote` already does), never the reverse. Writer goroutines take only `wakeMu` and `c.writeMu`, never `p.mu` or `ioMu`.
- Decided (spec §14): approach A only (B is not in this plan); `repl-backlog-ttl` default **3600** s; coalescing window fixed **50 µs**, threshold **16 KiB**, no config; T1 and T2 both binding; sinks, F2/spill full sync (phase 3) and the replica apply loop (phase 2) are out of scope. The cursor type must stay usable by a future sink (no replica-only assumptions inside `replStream`/`replCursor`).
- Implementers run only local `go build ./...`, `go vet ./...`, `go test` (including `-race`) and `bash -n`. **Never** Docker, ssh, `scripts/bench-*.sh` or the remote host: those steps belong to the controller (Tasks 5 and 14).
- Commits: authored by the repo's configured git user, message in the repo's `type(scope): summary` style, **no** `Co-Authored-By` and **no** "Generated with" trailers.
- Default values copied from the spec: replica output limit `256mb 64mb 60` (already the default in `config/obuf.go`); block size 64 KiB; writev batch ≤ 1 MiB or 64 slices; GETACK frame `*3\r\n$8\r\nREPLCONF\r\n$6\r\nGETACK\r\n$1\r\n*\r\n` (37 bytes); PING frame `*1\r\n$4\r\nPING\r\n` (14 bytes).

## Review Focus

1. **A unit bigger than a block** (a 1 MiB `SET` value, an EXEC or EVAL whose effects exceed 64 KiB) must reach every replica intact and contiguous. Pinned by `TestReplStream_AppendAcrossBlocks` (Task 6) and the 300 KiB `SET` in the golden workload (Task 1).
2. **Databases above the pre-encoded `SELECT` range** (db 16 to `databases-1`, `databases` set large) must get the same `SELECT` bytes as today. Pinned by `TestPutSelect_LargeDB` and the db 63 steps in the golden workload (Tasks 7, 1).
3. **`CONFIG SET repl-backlog-size` while replicas lag** (shrink below the current history, then grow) must trim only whole blocks behind the window, never a block a cursor still reads, and PSYNC must follow the new size. Pinned by `TestReplStream_LimitChangesLive` (Task 6) and `TestPsync_ContinueAtWindowBoundaries/after_shrink` (Task 8).
4. **A replica closing at any moment** (parked, in the middle of `writev`, during `wait_bgsave`, during a TTL expiry) must not leak its writer goroutine or keep stream memory alive. Pinned by `TestReplicaWriter_NoGoroutineLeak` (Task 8) and `TestReplBuffers_ReturnToWindowAfterReplicasLeave` (Task 9).
5. **Attach racing the TTL expiry** must end with either a working partial or a full resync, never a replica that follows a dropped stream or keeps the old replid with new history. Pinned by `TestBacklogTTL_RaceWithAttach` (Task 10).

---

## File map

| File | Responsibility |
|---|---|
| `src/internal/server/replstream.go` (new) | `streamBlock`, `replStream` (append, window, lookup, wake protocol), `replCursor` |
| `src/internal/server/replwriter.go` (new) | `replicaConn` writer goroutine: park, coalesce, `writev`, advance |
| `src/internal/server/propagate.go` | encode outside `p.mu`, pooled buffers, `SELECT` headroom; `feedLocked` feeds the stream; wake after unlock |
| `src/internal/server/replication.go` | `backlog` type and `sender`/`enqueue` removed; attach (full and partial), PING, GETACK, resets, INFO, TTL |
| `src/internal/server/obuf.go` | replica usage = `end - sent`; limit check from the cron; counted-once replica memory |
| `src/internal/server/server.go` | cron 100 ms slot calls `checkReplicaLimits` while replicas exist |
| `src/internal/server/cmd_server.go` | INFO memory `mem_total_replication_buffers` |
| `src/internal/config/config.go` | `repl-backlog-ttl`, `repl-disable-tcp-nodelay` become real params |
| `src/internal/testutil/client.go` | `(*Client).ReadRaw` |
| `src/cmd/distcache-bench/nullreplica.go`, `replicaapply.go` (new), `main.go` | `--null-replica`, `--replica-apply` modes |
| `scripts/bench-cluster.sh` | `REPLICA_MODE=real|null`, `NODES`, `SETUPS=apply` |
| tests | listed per task |

---

## Phase 0

### Task 1: Golden recording of the replication stream (captured before any encoder change)

**Files:**
- Create: `src/internal/server/replstream_golden_test.go` (package `server_test`)
- Create: `src/internal/server/testdata/replstream.golden` (generated, binary)
- Modify: `src/internal/testutil/client.go` (add `ReadRaw`)

**Interfaces:**
- Produces: `func (c *Client) ReadRaw(n int64) ([]byte, error)`: reads exactly `n` bytes from the client's underlying buffered reader (the same one `ReadSnapshot` reads from) with a 20 s deadline, then clears the deadline.
- Produces (test helpers, package `server_test`, used again by Tasks 8, 9): `func recordStream(t *testing.T, addr string) *streamRecorder` (sends `PSYNC ? -1`, parses `+FULLRESYNC <id> <off>`, reads the snapshot) with fields `ID string`, `Start int64` and method `func (r *streamRecorder) ReadTo(t *testing.T, end int64) []byte` (reads the stream up to master offset `end`, returns everything read since `Start`); `func splitFrames(t *testing.T, b []byte) [][]byte` (splits a stream into top-level `*N` multibulk frames, fails on anything else); `func dropPings(frames [][]byte) [][]byte`.

- [ ] **Step 1: Write the test** `TestReplicationStream_Golden` with flag `var updateGolden = flag.Bool("update-golden", false, "rewrite testdata/replstream.golden")`:
  - Server: `testutil.StartServerOpts` with `Mutate: func(c *config.Config) { c.Databases = 64 }`; clock injected with `s.SetClock(func() time.Time { return time.UnixMilli(clock.Load()) })`, `clock` an `atomic.Int64` starting at `1_767_225_600_000`; `DEBUG SET-ACTIVE-EXPIRE 0` before recording.
  - `rec := recordStream(t, addr)` before the workload, so the stream starts at the cut (`lastDB = -1`, leading `SELECT 0`).
  - Workload on one client, in this order, every reply checked to be non-error: `SET a 1`, `SET b 2`, `SELECT 3`, `SET c 3`, `INCR c`, `SELECT 0`, `DEL a`, `SET e v EX 100`, `EXPIRE b 50`, `SET p v PX 1`, then `clock.Add(10_000)` and `GET p` (lazy-expiry `DEL`), `LPUSH l a b c`, `RPOP l`, `LMOVE l l2 LEFT RIGHT`, `HSET h f v f2 v2`, `HDEL h f`, `SADD s x y`, `SREM s x`, `ZADD z 1 a 2 b`, `ZINCRBY z 5 a`, `XADD st 1-1 f v`, `XADD st * f v`, `XTRIM st MAXLEN 1`, `SETBIT bm 7 1`, `PFADD hll a b c`, `GEOADD g 13.361389 38.115556 Palermo`, `APPEND a xyz`, `SETRANGE a 1 Q`, `GETDEL c`, `SET big <300 KiB of 'x'>`, `MULTI` / `SET m1 1` / `SELECT 5` / `INCR m1` / `EXEC`, `SELECT 0`, `EVAL "redis.call('SET',KEYS[1],ARGV[1]) redis.call('INCR',KEYS[2])" 2 ek1 ek2 v`, `FUNCTION LOAD "#!lua name=golib\nredis.register_function('gset', function(keys, args) return redis.call('SET', keys[1], args[1]) end)"`, `FCALL gset 1 fk fv`, `PUBLISH ch msg`, `SELECT 15`, `SET hi 1`, `SELECT 63`, `SET top 1`, `SELECT 0`, `SWAPDB 0 1`, `WAIT 0 0`, `FLUSHDB`, `FLUSHALL`, `SET last 1`.
  - `end := infoInt(master_repl_offset)`; `got := bytes.Join(dropPings(splitFrames(t, rec.ReadTo(t, end))), nil)` (PINGs are dropped because their position depends on the cron).
  - With `-update-golden`: write `got` to `testdata/replstream.golden` and return. Otherwise compare with the file; on mismatch report the index of the first differing frame and both frames `%q`.
- [ ] **Step 2: Write** `TestReplicationStream_SelectStructureMatchesRedis` (not parallel; `t.Skip` unless `testutil.StartRedis(t)` returns ok): run `SET a 1`, `SELECT 3`, `SET c 3`, `INCR c`, `SELECT 0`, `DEL a`, `MULTI`/`SET m 1`/`INCR m`/`EXEC` against both servers with a `recordStream` on each; assert the frame lists, after `dropPings`, are equal.
- [ ] **Step 3: Run it, expect failure**

  Run: `go test ./src/internal/server -run 'TestReplicationStream_' -count=1`
  Expected: FAIL, `open testdata/replstream.golden: no such file or directory` (Redis subtest SKIP without a local Redis).
- [ ] **Step 4: Generate the golden on the unchanged code**

  Run: `go test ./src/internal/server -run TestReplicationStream_Golden -count=1 -update-golden`, then the same command without the flag, three times (`-count=3`).
  Expected: PASS each time (the recording is deterministic). If a run differs, fix the workload (time or randomness leaked in), never the server.
- [ ] **Step 5: Commit** (only these three files; `git diff --stat` shows nothing under `src/internal/server/*.go` except the new test)

```bash
git add src/internal/server/replstream_golden_test.go src/internal/server/testdata/replstream.golden src/internal/testutil/client.go
git commit -m "test(replication): golden recording of the replication stream"
```

### Task 2: `distcache-bench --null-replica N`

**Files:**
- Create: `src/cmd/distcache-bench/nullreplica.go`, `src/cmd/distcache-bench/nullreplica_test.go`
- Modify: `src/cmd/distcache-bench/main.go` (flag, mode switch, `signal.NotifyContext` for SIGINT/SIGTERM)

**Interfaces:**
- Produces: `type NullReplicaConfig struct { Addr string; Replicas int; Duration time.Duration }`; `type NullReplicaStats struct { Bytes int64 }` (stream bytes discarded, all replicas); `func RunNullReplicas(ctx context.Context, cfg NullReplicaConfig, log io.Writer) (NullReplicaStats, error)`.
- Behaviour: per replica one TCP connection: `PSYNC ? -1`; skip empty lines (Redis keepalive `\n`) before `+FULLRESYNC <id> <off>` and before the `$<len>` header; discard `len` payload bytes (no trailing CRLF); then read into a 256 KiB buffer forever, counting bytes; a ticker sends `REPLCONF ACK <off + counted>` every second. Writes `null-replica: N online` to `log` once every replica has passed its payload. Ends when `ctx` is done or `Duration` (if > 0) elapses; `main` prints `null-replica,<bytes>` to stdout. `--null-replica 0` (default) keeps today's benchmark mode. Works against Redis (no `capa eof` is sent, so Redis uses `$<len>` framing).

- [ ] **Step 1: Write the failing tests**
  - `TestNullReplica_AttachesAndAcks`: in-process DistCache; `RunNullReplicas` with `Replicas: 2` in a goroutine; wait until `INFO replication` shows two `slaveN:` lines with `state=online`; 100 `SET`s; `WAIT 2 2000` returns `:2`; cancel ctx; stats `Bytes > 0`, error nil.
  - `TestNullReplica_SkipsKeepaliveNewlines`: a fake master (`net.Listen`) answers `PSYNC` with `+FULLRESYNC x 0\r\n\n\n$3\r\nabc*1\r\n$4\r\nPING\r\n`; assert it receives `REPLCONF ACK 14` within 2 s.
  - `TestRealMain_NullReplicaFlag`: `realMain([... "--null-replica", "1", "--duration", "300ms"])` against an in-process server returns nil and stdout matches `^null-replica,\d+\n$`.
- [ ] **Step 2: Run, expect FAIL** `go test ./src/cmd/distcache-bench -run 'NullReplica' -count=1` → `undefined: RunNullReplicas`.
- [ ] **Step 3: Implement** `RunNullReplicas` and the flag (`fs.Int("null-replica", 0, "attach N replicas that discard the stream and ACK every second, then wait")`).
- [ ] **Step 4: Run, expect PASS** (same command, and `go vet ./src/cmd/distcache-bench`).
- [ ] **Step 5: Commit** `feat(bench): --null-replica mode attaches discarding replicas`.

### Task 3: `distcache-bench --replica-apply N`

**Files:**
- Create: `src/cmd/distcache-bench/replicaapply.go`, `src/cmd/distcache-bench/replicaapply_test.go`
- Modify: `src/cmd/distcache-bench/main.go`

**Interfaces:**
- Produces: `type ReplicaApplyConfig struct { Addr, Listen string; Commands, KeySpace, DataSize int; Format string; Timeout time.Duration }` (`Format` is `auto`, `dcsnap` or `rdb`); `type ReplicaApplyResult struct { Commands int; Bytes int64; Seconds, CommandsPerSec float64 }`; `func RunReplicaApply(cfg ReplicaApplyConfig) (ReplicaApplyResult, error)`.
- Behaviour (spec §4.5 method): build the burst first (`SET key:<i % KeySpace> <DataSize x 'x'>`, `i < Commands`; `KeySpace 0` means `key:<i>`). Listen on `Listen` (default `127.0.0.1:0`). Over a control connection detect the format when `auto` (`INFO server` contains `distcache_version:` → `dcsnap`, else `rdb`) and send `REPLICAOF <listen host> <listen port>`. Accept the replica; answer `PING` with `+PONG`, `AUTH`/`REPLCONF` with `+OK`, `PSYNC` with `+FULLRESYNC <40 hex> 0\r\n$<len>\r\n<payload>`. Payloads: `dcsnap` = an empty snapshot from `storage.NewEncoder(&buf)` + `Close()`; `rdb` = `"REDIS0009"` + `0xFF` + eight zero bytes (checksum 0 = not checked). Poll the control connection until `master_link_status:up`. Then start the clock, write the burst followed by `REPLCONF GETACK *` through a 1 MiB `bufio.Writer`, and stop the clock at the first `REPLCONF ACK <n>` with `n ≥ burst length` (both servers order the ACK after every earlier command). Finally `REPLICAOF NO ONE`. `main` prints `replica-apply,<commands/s>,<seconds>,<bytes>`. Flags: `--replica-apply N`, `--replica-apply-listen addr`, `--snapshot-format auto|dcsnap|rdb`; `-r`, `-d` reused.

- [ ] **Step 1: Write the failing tests**
  - `TestReplicaApply_DistCache`: in-process server; `Commands: 20000, KeySpace: 1000, DataSize: 3`; result `Commands == 20000`, `CommandsPerSec > 0`; afterwards the server answers `DBSIZE` `:1000` and `GET key:999` `"xxx"` and `INFO replication` `role:master`.
  - `TestReplicaApply_Redis` (not parallel; skip unless `testutil.StartRedis`): same assertions with `Format: "auto"` resolving to `rdb`.
  - `TestReplicaApply_EmptyPayloads`: the `dcsnap` payload decodes with `storage.DecodeWithAux` to zero keys; the `rdb` payload is exactly `REDIS0009\xff\x00\x00\x00\x00\x00\x00\x00\x00`.
- [ ] **Step 2: Run, expect FAIL** `go test ./src/cmd/distcache-bench -run 'ReplicaApply' -count=1` → `undefined: RunReplicaApply`.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run, expect PASS**, plus `go vet ./src/cmd/distcache-bench`.
- [ ] **Step 5: Commit** `feat(bench): --replica-apply mode measures a replica's apply rate`.

### Task 4: `scripts/bench-cluster.sh`: null replicas, 1-replica row, apply probe

**Files:**
- Modify: `scripts/bench-cluster.sh`

**Interfaces:**
- Consumes: `distcache-bench --null-replica N` (Task 2), `--replica-apply N` (Task 3).
- Produces (environment): `REPLICA_MODE=real|null` (default `real`, so the published setup is unchanged); `NODES` (default `"1 2 3 5"`, which adds the 1-replica row); `SETUPS` gains `apply`; `APPLY_CPU` (default `0`).

- [ ] **Step 1: Edit the script**
  - Build `distcache-bench` for linux next to `distcache-server` into `$WORK/w`.
  - The `for n in 1 3 5` loop becomes `for n in $NODES`; pass `REPLICA_MODE`, `NODES` and `APPLY_CPU` through `env_args`.
  - `replicas()` with `REPLICA_MODE=null`: start only the master; run `docker run -d --rm --name "$P-nullrep" --network host --cpuset-cpus "$CLIENT_CPUS" -v "$W":/w:ro "$IMAGE" /w/distcache-bench -h 127.0.0.1 -p 7101 --null-replica $((n-1))` when `n > 1`; wait (up to 30 s) until the master's `INFO replication` has `n-1` lines with `state=online`; run the P1 and P16 `SET` benches; skip catch-up and "GET all nodes"; the CSV `setup` column is `replicas-null` so medians never mix with `real`. `cleanup` already removes `$P-*`.
  - `SETUPS=apply`: for `kind in distcache redis`, start node 7101 with `SERVER_CPUS=$APPLY_CPU` (one hyperthread) and run `distcache-bench -h 127.0.0.1 -p 7101 --replica-apply 2000000 -r 100000 -d 3 --replica-apply-listen 127.0.0.1:7199` on `CLIENT_CPUS`; print `apply,1,<kind>,replica-apply SET,<rate>,,`.
  - Update the header comment's environment list.
- [ ] **Step 2: Verify syntax** `bash -n scripts/bench-cluster.sh` → no output, exit 0 (and `shellcheck scripts/bench-cluster.sh` if installed: no new warnings). Do not run the script.
- [ ] **Step 3: Commit** `feat(bench): bench-cluster null replicas, 1-replica row and apply probe`.

### Task 5 (controller only): Phase 0 baseline on the Linux host

Not for implementers. Run when the host is free, same image and Redis 8.4.8 as the published run, master at the commit after Task 4.

- [ ] `SETUPS=replicas REPS=3 scripts/bench-cluster.sh` (real; 0/1/2/4 replicas).
- [ ] `SETUPS=replicas REPLICA_MODE=null REPS=3 scripts/bench-cluster.sh` (fan-out only).
- [ ] `SETUPS=apply REPS=3 scripts/bench-cluster.sh` (c_r for both servers).
- [ ] c_m: `SETUPS=replicas NODES=1 REPS=3` with `SERVER_CPUS=0`, `SERVER_CPUS=0,1` and `SERVER_CPUS=0,1,4,5`; fit throughput against threads.
- [ ] Also `go test -race ./src/internal/server -run 'TestReplicationStream_' -count=1` on the host; a non-deterministic golden there blocks phase 1.
- [ ] Record the medians, p50/p99, c_m and c_r as measured in `docs/benchmarks.md` (new subsection under "One master with replicas", raw file under `bench/results/`), replacing the spec §9 estimates only in that section; commit `docs(bench): replica fan-out phase 0 baseline`.

---

## Phase 1

### Task 6: `replStream`: the shared block stream

**Files:**
- Create: `src/internal/server/replstream.go`, `src/internal/server/replstream_test.go` (package `server`)

**Interfaces:**
- Produces:
  - `const streamBlockSize = 64 << 10`
  - `type streamBlock struct { next atomic.Pointer[streamBlock]; start int64; data [streamBlockSize]byte }`. Fields are in this order so the GC's pointer scan covers only the header. `start` is the stream position (0-based count of earlier bytes) of `data[0]`. Every block except the tail holds exactly `streamBlockSize` bytes.
  - `type replStream struct` with, under `propagator.mu`: `on bool`, `tail *streamBlock`, `tailN int`, `window []*streamBlock` (oldest first); lock-free: `end atomic.Int64` (position after the last published byte, equals `p.offset` while `on`), `waiters atomic.Int32`, `wakes atomic.Int64` (broadcasts taken, for tests), `wakeMu sync.Mutex`, `cond sync.Cond` (`cond.L = &wakeMu`, set by `newPropagator`).
  - `func (s *replStream) reset(pos int64)`: starts (or restarts) the stream at `pos`: `on = true`, one empty block at `pos` as tail and window, `end = pos`. Caller holds `p.mu` and has closed every cursor of the old stream.
  - `func (s *replStream) drop()`: `on = false`, `tail`/`window` released. Caller holds `p.mu`.
  - `func (s *replStream) append(b []byte, limit int64)`: copies `b` into the tail, chaining new blocks (`next` stored before `end` moves past the full block), stores `end` once at the end, then trims: `for len(window) > 1 && end - window[1].start >= limit { drop window[0] }` (nil the dropped slot). Caller holds `p.mu`.
  - `func (s *replStream) first() int64`: `window[0].start`. Caller holds `p.mu`, `on` is true.
  - `func (s *replStream) cursorAt(pos int64) (replCursor, bool)`: ok iff `first() <= pos <= end`. Block index `(pos - window[0].start) / streamBlockSize`, clamped to the last block (a cursor at `end` of a full tail sits at offset `streamBlockSize` and follows `next` later).
  - `func (s *replStream) wake()`: `if waiters.Load() > 0 { wakeMu.Lock(); wakes.Add(1); cond.Broadcast(); wakeMu.Unlock() }`. Called after `p.mu` is released.
  - `func (s *replStream) wakeAll()`: the same broadcast without the waiter check (close paths).
  - `func (s *replStream) wait(pos int64, dead *atomic.Bool)`: `wakeMu.Lock(); waiters.Add(1); for end.Load() == pos && !dead.Load() { cond.Wait() }; waiters.Add(-1); wakeMu.Unlock()`. The atomics are sequentially consistent, so either the waiter sees the new `end` or the appender sees the waiter: no lost wake-up.
  - `type replCursor struct { blk *streamBlock; pos int64 }`
  - `func (c *replCursor) appendBuffers(bufs net.Buffers, end int64, maxBytes, maxSlices int) net.Buffers`: appends sub-slices of `data` from `pos` up to `min(end, pos+maxBytes)`, at most `maxSlices` slices, following `next`; does not move the cursor.
  - `func (c *replCursor) advance(n int64)`: moves `pos` by `n`, following `next`.
- Deviation from spec §6.1 (recorded): no per-block `used` atomic; readers never read past `end`, so `end` alone publishes the bytes (one atomic store per append instead of two).

- [ ] **Step 1: Write the failing tests** (all run with `-race` in Step 4)
  - `TestReplStream_AppendAcrossBlocks`: `reset(1000)`; append three slices totalling `2*streamBlockSize+10` with a position-dependent byte pattern; `end == 1000+2*streamBlockSize+10`; `len(window) == 3` with `limit = 1<<30`; reading all buffers from `cursorAt(1000)` returns exactly the input. Also append one 300 KiB slice and read it back from its start position.
  - `TestReplStream_TrimAtExactLimit`: `reset(0)`, `limit = 2*streamBlockSize`; append `3*streamBlockSize` bytes → `len(window) == 2`, `first() == streamBlockSize`, `end-first() == 2*streamBlockSize`; append 1 byte → `len(window) == 3`, `end-first() == 2*streamBlockSize+1`.
  - `TestReplStream_CursorLookup`: `cursorAt(first())`, `cursorAt(end)` ok; `cursorAt(first()-1)`, `cursorAt(end+1)` not ok; `pos = streamBlockSize-1` lands in `window[0]`, `pos = streamBlockSize` in `window[1]`; with `end` exactly `k*streamBlockSize`, a cursor at `end` reads the next appended bytes correctly.
  - `TestReplStream_TrimmedBlockStaysReadable`: cursor at 0, append `5*streamBlockSize` with `limit = streamBlockSize`; the window no longer holds block 0, and the cursor still reads all `5*streamBlockSize` bytes exactly.
  - `TestReplStream_LimitChangesLive`: append 8 blocks with limit 8 blocks; one more append with limit 2 blocks trims to 2-3 blocks; a cursor placed before the shrink still reads everything; a later append with limit 8 blocks does not trim until history reaches 8 blocks again.
  - `TestReplStream_AppendBuffersLimits`: with 3 MiB pending, one `appendBuffers(nil, end, 1<<20, 64)` call returns ≤ 1 MiB in total and ≤ 64 slices; with `maxBytes` large and 100 pending blocks it returns exactly 64 slices.
  - `TestReplStream_NoLostWakeup`: one appender appends 1 byte and calls `wake()` `n` times (`n = 1_000_000`, `100_000` with `-short`); one reader loops `wait(pos, &dead); pos = end.Load()`; after the appender finishes, the reader reaches `end` within 5 s, otherwise fail with "lost wake-up at pos".
  - `TestReplStream_WakeOnlyWithWaiters`: 1000 appends plus `wake()` with nobody parked → `wakes.Load() == 0`.
- [ ] **Step 2: Run, expect FAIL** `go test ./src/internal/server -run TestReplStream -count=1` → `undefined: replStream`.
- [ ] **Step 3: Implement** `replstream.go` as specified (nothing else uses it yet).
- [ ] **Step 4: Run, expect PASS** `go test -race ./src/internal/server -run TestReplStream -count=1`.
- [ ] **Step 5: Commit** `feat(replication): shared block stream with cursors and a lost-wake-up-free park`.

### Task 7: Encode outside `p.mu` into pooled buffers

**Files:**
- Modify: `src/internal/server/propagate.go`
- Create: `src/internal/server/propagate_encode_test.go` (package `server`)

**Interfaces:**
- Produces:
  - `const selectRoom = 64`: headroom at the front of every encode buffer; the longest `SELECT` (19-digit db) is 42 bytes.
  - `func encodeUnit(dst []byte, cmds []propagatedCommand, wrap bool) []byte`: `dst` already holds `selectRoom` bytes. Appends `MULTI` when `wrap`, each command preceded by a `SELECT` when its db differs from the **previous command's** db (never for `cmds[0]`), and `EXEC` when `wrap`.
  - `func putSelect(buf []byte, db int) int`: writes the `SELECT db` frame so it ends at index `selectRoom` and returns its start; dbs 0-15 copy from a pre-encoded table `selectFrames [16][]byte`, larger dbs encode into a stack array.
  - `var encodeBufs sync.Pool` of `*[]byte` (new: cap 512); `func getEncodeBuf() *[]byte`; `func putEncodeBuf(bp *[]byte)`: drops buffers with cap > 64 KiB; when `poisonEncodeBufs.Load()` it fills `(*bp)[:cap]` with `0xEE` before `Put`.
  - `var poisonEncodeBufs atomic.Bool`: test hook.
- `propagate` becomes (the first statement is unchanged):

```go
if len(cmds) == 0 || !p.everActive.Load() { return }
wrap = wrap || len(cmds) > 1
bp := getEncodeBuf()
buf := encodeUnit((*bp)[:selectRoom], cmds, wrap)
// ioMu for always, as today
p.mu.Lock()
if p.active() {
	from := selectRoom
	if cmds[0].db != p.lastDB { from = putSelect(buf, cmds[0].db) }
	p.lastDB = cmds[len(cmds)-1].db
	p.feedLocked(buf[from:], inline)   // one contiguous feed: one AOF write in always mode
}
p.mu.Unlock()
*bp = buf
putEncodeBuf(bp)
```

`feedLocked` copies every byte it keeps (`aofBuf` append, `rewrite.Write`, backlog, replica queues) and the inline AOF write is synchronous, so the buffer may go back to the pool once `p.mu` is released.

- [ ] **Step 1: Write the failing tests**
  - `TestEncodeUnit_MatchesLegacyEncoder`: the test file holds `legacyEncode(lastDB int, cmds []propagatedCommand, wrap bool) (out []byte, newLastDB int)`, copied verbatim from the encoding loop of `propagate` at `21a07d0`. Table: lastDB ∈ {-1, 0, 3}; units: one cmd db 0; one cmd db 3; wrap forced with one cmd; two cmds dbs [0,0]; three cmds [3,0,3]; db 15, 16, 9999, `math.MaxInt32`. For each, `putSelect` + `encodeUnit` output equals `legacyEncode` and the new `lastDB` matches.
  - `TestPutSelect_LargeDB`: for db ∈ {0, 15, 16, 63, `math.MaxInt32`, `1<<62`}: `start >= 0` and `buf[start:selectRoom]` equals `resp.AppendCommand(nil, []byte("SELECT"), []byte(strconv.Itoa(db)))`.
  - `TestPropagate_PooledBuffersNotReused`: `poisonEncodeBufs.Store(true)` (restored in `t.Cleanup`); `cfg.Dir = t.TempDir()`, `cfg.AppendFsync = "everysec"`; `s := New(cfg, nil)`, `s.propagator.openAOF()`; 8 goroutines × 2000 `SET k:<g>:<i> v:<g>:<i>` through `s.NewSession()`; `closeAOF()`; parse the AOF with `resp.Reader`: exactly 16000 `SET` commands (plus `SELECT`s), each with its expected key and value, no `0xEE` byte anywhere.
  - `TestPropagate_NoAllocsAfterWarmup`: AOF on as above; `testing.AllocsPerRun(1000, func() { p.propagate(cmds, false) })` with a pre-built single `SET` returns `0`.
- [ ] **Step 2: Run, expect FAIL** `go test ./src/internal/server -run 'TestEncodeUnit|TestPutSelect|TestPropagate_' -count=1` → `undefined: encodeUnit` (and the alloc test would report ≥ 1 on the old code).
- [ ] **Step 3: Implement** as above; leave `feedLocked`'s backlog/replica part unchanged in this task.
- [ ] **Step 4: Run, expect PASS** the new tests plus `go test -race ./src/internal/server -run 'TestReplicationStream_Golden|TestPropagation_|TestAOF_|TestEncodeUnit|TestPutSelect|TestPropagate_' -count=1`.
- [ ] **Step 5: Commit** `perf(propagate): encode outside p.mu into pooled buffers`.

### Task 8: Replicas read the shared stream (writers, PSYNC, PING/GETACK, limits)

**Files:**
- Create: `src/internal/server/replwriter.go`, `src/internal/server/replfanout_test.go` (package `server_test`), `src/internal/server/replwriter_test.go` (package `server`)
- Modify: `src/internal/server/propagate.go`, `src/internal/server/replication.go`, `src/internal/server/obuf.go`, `src/internal/server/server.go`, `src/internal/server/client.go` (only if `removeReplica`'s call sites change), `src/internal/server/cmd_server.go` (`MEMORY STATS` `replication.backlog`)

**Interfaces:**
- Consumes: Task 6's `replStream`/`replCursor`; Task 7's `propagate`.
- Produces:
  - `propagator` gains `stream replStream`, `nreplicas atomic.Int32` and `noReplicasSince int64` (unix seconds, under `p.mu`, set when the count drops to 0; used in Task 10), and loses `backlog`. `func (p *propagator) active() bool` = `p.aofFile != nil || p.stream.on || p.rewrite != nil`. `func (p *propagator) backlogLimit() int64` = `max(cfg.ReplBacklogSize.Load(), 16<<10)`, read on every append, so `CONFIG SET repl-backlog-size` acts on the live window. `func (p *propagator) addReplicaLocked(rc *replicaConn)`, `func (p *propagator) removeReplicaLocked(rc *replicaConn)` (keep the map and `nreplicas` in step). `func (p *propagator) appendReplicasLocked(b []byte)`: `p.offset += len(b)`; `p.stream.append(b, p.backlogLimit())`; for PING and GETACK, which never reach the AOF.
  - `feedLocked`: AOF and rewrite as today; then `if p.stream.on { p.stream.append(buf, p.backlogLimit()) }`. No per-replica work. `propagate`, `feedRaw`, `replication.cron`'s PING and `waitReplicas`' GETACK call `p.stream.wake()` right after their `p.mu.Unlock()` (with `always` this is still inside `ioMu`; `wakeMu` is a leaf).
  - `type replicaConn struct { c *Client; stream *replStream; cur replCursor; sent atomic.Int64; preamble []byte; dead atomic.Bool; limit outputMeter; ready, closed chan struct{}; closeOnce sync.Once; ackOffset, ackTime atomic.Int64; port string; state atomic.Value; writes atomic.Int64 }`. `cur` is set under `p.mu` before `ready` is closed and is owned by the writer afterwards. `sent` mirrors `cur.pos` for other goroutines. `limit` is part A's meter, of which only the soft timer and `check` are used. `writes` counts `writev` calls, for tests.
  - `func newReplicaConn(c *Client, s *replStream) *replicaConn`
  - `func (r *replicaConn) pending() int64`: `stream.end.Load() - sent.Load()`, or 0 once `dead`.
  - `func (r *replicaConn) close()`: once: `dead.Store(true)`, `stream.wakeAll()`, `close(closed)`, `conn.Close()`.
  - `func (r *replicaConn) writeLoop()` (replwriter.go, replaces `sender`), with `const coalesceWait = 50 * time.Microsecond`, `coalesceBytes = 16 << 10`, `maxWriteBytes = 1 << 20`, `maxWriteSlices = 64`:

```text
wait for ready or closed; write preamble (if any) under c.writeMu
loop while !dead:
  e := stream.end.Load()
  if e < cur.pos: close; return            // stream reset under this cursor
  if e == cur.pos: stream.wait(cur.pos, &dead); continue
  if e-cur.pos < coalesceBytes && !held && time.Since(lastWrite) < coalesceWait:
      time.Sleep(coalesceWait); held = true; continue
  held = false
  v := cur.appendBuffers(bufs[:0], e, maxWriteBytes, maxWriteSlices)
  c.writeMu.Lock(); n, err := v.WriteTo(c.conn); c.writeMu.Unlock()   // writev on TCP/unix
  writes.Add(1); cur.advance(n); sent.Store(cur.pos); lastWrite = now
  if err != nil: close; return
```
  - `attachReplica`: a goroutine runs `writeLoop`. Partial: under `p.mu`, the replid/replid2/`secondOffset` checks as today, then `cursorAt(off-1)` (PSYNC offsets are 1-based); on success it sets `rc.cur`, `rc.sent`, `rc.preamble = "+CONTINUE " + id + "\r\n"` and `addReplicaLocked`, **releases `p.mu`**, then sets state `online` and closes `ready`. No copy and no network I/O under `p.mu`. Full: the snapshot cut runs `everActive.Store(true)`, `if !stream.on { stream.reset(p.offset) }`, `lastDB = -1`, `startOff = p.offset`, `rc.cur, _ = stream.cursorAt(startOff)`, `rc.sent.Store(startOff)`, `addReplicaLocked(rc)`. The bulk is still sent from the in-memory snapshot (F2 is phase 3). Then `online` and `close(ready)`.
  - `repl-disable-tcp-nodelay` is wired in Task 10, not here.
  - Resets: `discardHistory` and the replica-side `+FULLRESYNC` path call `stream.reset(0)` / `stream.reset(off)` when `stream.on`, after closing every attached replica (the `+FULLRESYNC` path did not close them before; a replica attached during the load would otherwise follow a reset stream).
  - INFO replication: `repl_backlog_size` = `backlogLimit()` when `on`, else 0; `repl_backlog_first_byte_offset` = `first()+1`; `repl_backlog_histlen` = `end - first()`. `backlogSize()` returns `backlogLimit()` when `on`, else 0.
  - `func (s *Server) checkReplicaLimits(now int64)` (obuf.go): snapshot `p.replicas` under `p.mu` into a reused slice; for each, `if rc.limit.check(rc.pending(), lim, now) { s.closeForOutputLimit(rc.c); s.replication.removeReplica(rc); rc.close() }`, where `lim = cfg.OutputLimit(config.ClassReplica)`. A replica in `wait_bgsave`/`send_bulk` has its cursor pinned at `startOff`, so it is checked the same way. `server.cron`'s ~100 ms branch calls it `if s.propagator.nreplicas.Load() > 0`. Overshoot between checks is at most the stream rate × 100 ms. The `enqueue` path's check is removed.
  - `outputMemory`/`clientOutput` read `rc.pending()` instead of `rc.out.bytes`; replica `oll` = `(pending + streamBlockSize - 1) / streamBlockSize`. `clientOutput`'s replica sum keeps today's per-replica meaning in this task; Task 9 changes it.
  - Removed: `type backlog`, `newBacklog`, `(*backlog).write/from`, `replicaConn.enqueue`, `replicaConn.sender`, `replicaConn.buf/nbuf/signal`, the `mu` field. The `obuf.go` file comment is updated (replica output now waits in the shared stream).

- [ ] **Step 1: Write the failing tests**
  - `replwriter_test.go` (package `server`, a real loopback TCP pair, the far end read by a goroutine):
    - `TestReplicaWriter_Coalesces`: one writer; 10,000 appends of a 37-byte frame in a tight loop, each followed by `wake()`; the reader receives exactly the 370,000 bytes in order; `rc.writes.Load() < 2500`.
    - `TestReplicaWriter_IdleWriteIsImmediate`: after 200 ms of no traffic, one append arrives within 5 ms.
    - `TestReplicaLimits_HardSoftAndCleared`: `limit = {Hard: 1000, Soft: 500, SoftSeconds: 2}`; drive `rc.sent` and `end` directly and call `checkReplicaLimits(now)`: pending 1001 → closed at once (`obufDisconnections == 1`); a second replica at pending 600: `now=100` not closed, `now=102` not closed, `now=103` closed; a third at 600 at `now=100`, back to 400 at `now=101` (timer cleared), 600 again at `now=102`, `now=104` not closed.
    - `TestReplicaLimits_WaitBgsave`: a replica in state `wait_bgsave` with its cursor pinned at `startOff` and `end - startOff > Hard` is closed and removed from `p.replicas`.
    - `TestReplicaWriter_NoGoroutineLeak`: 50 replicas attach (cursor + `writeLoop`) and close, half while parked and half while a 4 MiB backlog is being written; `runtime.NumGoroutine()` returns to the baseline ±5 within 2 s.
  - `replfanout_test.go` (package `server_test`, uses Task 1's `recordStream`):
    - `TestPsync_ContinueAtWindowBoundaries`: `CONFIG SET repl-backlog-size 16384`; recorder `R` attached first; write 300 KiB in 1 KiB `SET`s; read `ID`, `F = repl_backlog_first_byte_offset`, `H = repl_backlog_histlen`, `end = master_repl_offset`; `full := R.ReadTo(t, end)`. Subtests with a raw client sending `PSYNC ID <off>`: `first` (`off = F`), `inside` (`off = F + H/2`), `at_end` (`off = F + H`): reply `+CONTINUE ID`, and the next `end-(off-1)` bytes equal `full[(off-1)-R.Start:]`; `at_end` then receives a new `SET`'s frame exactly. `before_window` (`off = F - 1`): reply starts `+FULLRESYNC`. `after_shrink`: `CONFIG SET repl-backlog-size 16384` after first raising it to `1mb` and writing 2 MiB; the new `F` passes, `F - 1` gets `+FULLRESYNC`.
    - `TestPsync_ContinueWithReplID2AfterPromotion`: master M ← replica N ← raw recorder on N (gives N a stream); `REPLICAOF NO ONE` on N; `PSYNC <M's id> <N second_repl_offset>` to N → `+CONTINUE <N's new id>`; `PSYNC <M's id> <second_repl_offset+1>` → `+FULLRESYNC`.
    - `TestPsync_PartialResyncDoesNotStallWriters`: `CONFIG SET repl-backlog-size 64mb`; a recorder that reads; fill 32 MiB (`SET` 64 KiB values); 50 writer clients each record per-`SET` latency for 2 s; during that time 20 raw clients send `PSYNC <id> <F>` and never read; p99 of writer latency ≤ 20 ms, and every writer completes ≥ 1 `SET` per 100 ms window.
    - `TestReplication_GetackAppendedOnce`: 4 recorders; `X = master_repl_offset`; `WAIT 0 0`; `master_repl_offset == X+37`; each recorder's bytes at position `X` are exactly the GETACK frame, once.
    - `TestReplication_DigestsMatchUnderConcurrentWrites/{1,4}`: N in-process replicas; 16 writers for 1 s on 64 shared keys (INCR, LPUSH, HSET, DEL, `MULTI`/`INCR`/`EXEC`, `EVAL` of an INCR); `WAIT N 5000` = `:N`; `DEBUG DIGEST` equal on master and every replica.
  - Existing tests that must pass unchanged: `TestReplicationStream_Golden`, `TestPropagation_FirstReplicaUnderWritesLosesNothing`, `TestPropagation_EnablingAOFUnderWritesLosesNothing`, `TestReplicationHandshake_*`, `TestReplication_ReplicaAOFKeepsFullSyncData`, `TestAOF_ReplyAfterKernelWrite`, `TestAOF_BatchesKeepOrder`, `TestReplicaOutputLimit`, `TestClientOutputSums`, `TestUsedMemoryCountsOutput`, `TestReplica*` in `replication_harden_test.go`, the replication fuzz tests.
- [ ] **Step 2: Run, expect FAIL** `go test ./src/internal/server -run 'TestReplicaWriter|TestReplicaLimits|TestPsync_|TestReplication_Getack|TestReplication_Digests' -count=1` → compile errors (`newReplicaConn`, `checkReplicaLimits` undefined).
- [ ] **Step 3: Implement** as specified.
- [ ] **Step 4: Run, expect PASS**
  - `go test -race ./src/internal/server -count=1` (the whole package)
  - `go test ./src/test/functional -run Replication -count=1`
  - `go vet ./...`
- [ ] **Step 5: Commit** `perf(replication): replicas stream from one shared buffer with writev writers`.

### Task 9: Replication memory counted once; `mem_total_replication_buffers`

**Files:**
- Modify: `src/internal/server/obuf.go`, `src/internal/server/cmd_server.go`, `src/internal/server/propagate.go`
- Test: `src/internal/server/replwriter_test.go`, `src/internal/server/obuf_integration_test.go`

**Interfaces:**
- Produces: `func (p *propagator) replBuffers() (total, lagging int64)`, under `p.mu`: if `!stream.on`, `(0, 0)`. Otherwise `oldest = min(first(), min over live replicas of sent)`, `total = end - oldest` (INFO `mem_total_replication_buffers`), `lagging = total - (end - first())` (bytes kept only for replicas behind the backlog; INFO `mem_clients_slaves`, Redis 7 meaning).
- `clientOutput`'s replica term becomes `lagging` (one `p.mu` hold per call; `clientOutput` stays off the command path). `used_memory` therefore counts shared stream bytes once. CLIENT LIST `omem` per replica stays `pending()`.
- INFO memory gains `"mem_total_replication_buffers", total` placed right before `"mem_clients_slaves"`.

- [ ] **Step 1: Write the failing tests**
  - `TestReplBuffers_CountedOnce` (package `server`): stream with limit `streamBlockSize`; two replicas with `sent = 0`; append `3*streamBlockSize` → `total == end`, `lagging == end - (end-first())`; move one replica to `end` → `total` unchanged (the other still holds position 0); move both → `total == end-first()`, `lagging == 0`.
  - `TestReplBuffers_ReturnToWindowAfterReplicasLeave` (package `server_test`): 3 recorders, one never reads; write 8 MiB; close all three; within 2 s `mem_total_replication_buffers == repl_backlog_histlen` and `mem_clients_slaves == 0`.
  - `TestSlowReplica_DroppedAtHardLimitOthersStream` (in `obuf_integration_test.go`, reusing `stalledConn`): `client-output-buffer-limit replica 4mb 0 0`; one stalled `PSYNC ? -1` connection and two reading recorders; 64 `SET`s of 256 KiB; `client_output_buffer_limit_disconnections == 1`; `connected_slaves == 2`; both readers receive every byte up to `master_repl_offset`, equal to each other; afterwards `mem_total_replication_buffers == repl_backlog_histlen`.
- [ ] **Step 2: Run, expect FAIL** `go test ./src/internal/server -run 'TestReplBuffers|TestSlowReplica' -count=1` → `undefined: replBuffers` / missing INFO field.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run, expect PASS** the new tests plus `-run 'TestReplicaOutputLimit|TestUsedMemoryCountsOutput|TestClientOutputSums|TestMaxmemorySetRefreshesClientOutput'`, all with `-race`.
- [ ] **Step 5: Commit** `feat(replication): count shared replication memory once; mem_total_replication_buffers`.

### Task 10: `repl-backlog-ttl` (clears `everActive`) and `repl-disable-tcp-nodelay`

**Files:**
- Modify: `src/internal/config/config.go`, `src/internal/config/config_test.go`, `src/internal/server/replication.go`, `src/internal/server/replwriter.go`
- Create: `src/internal/server/repl_ttl_test.go` (package `server`), `src/internal/server/replnodelay_unix_test.go` (package `server`, `//go:build unix`)

**Interfaces:**
- Produces:
  - Config: `ReplBacklogTTL atomic.Int64` (default `3600`, `c.intParam("repl-backlog-ttl", &c.ReplBacklogTTL, 0, 1<<31)`, 0 = never); `ReplDisableTCPNoDelay atomic.Bool` (default false, `c.boolParam("repl-disable-tcp-nodelay", ...)`); `"repl-disable-tcp-nodelay"` removed from `ignoredParams`.
  - `func (r *replication) expireBacklog(now int64) bool`, called from `replication.cron()` with `s.unixTime.Load()`. It takes `r.mu`, then `p.mu`. It acts only if not a replica, `ttl > 0`, `stream.on`, `len(p.replicas) == 0` and `now - p.noReplicasSince >= ttl`. Then: `replID = randomHex(40)`, `replID2 = ""`, `secondOffset = -1`, `stream.drop()`, and **`everActive.Store(false)` only if `p.aofFile == nil && p.rewrite == nil`**. Returns whether it dropped. Safe because a writer that read `true` takes `p.mu` and finds `!p.active()`; setting it back to true is unchanged (inside a snapshot cut).
  - `func applyReplicaNoDelay(conn net.Conn, disable bool)`: `SetNoDelay(!disable)` on a `*net.TCPConn`, no-op otherwise. `writeLoop` calls it once, before the preamble, with `cfg.ReplDisableTCPNoDelay.Load()` (Redis applies it when the replica goes online).

- [ ] **Step 1: Write the failing tests**
  - `TestReplParams_Defaults` (config): `Get("repl-backlog-ttl")[0][1] == "3600"`, `Get("repl-disable-tcp-nodelay")[0][1] == "no"`; `Set("repl-backlog-ttl", "1", false)` → `ReplBacklogTTL.Load() == 1`; `Set("repl-backlog-ttl", "-1", false)` errors; `Set("repl-disable-tcp-nodelay", "yes", false)` → true; a config file line `repl-backlog-ttl 7` loads.
  - `TestBacklogTTL_ClearsEverActive`: ttl 10; under `p.mu`: `everActive` true, `stream.reset(0)`, `noReplicasSince = 100`; `expireBacklog(109)` false and nothing changed; `expireBacklog(110)` true: `!stream.on`, `!everActive.Load()`, `replID` changed, `replID2 == ""`, `secondOffset == -1`; then `s.Exec("SET","k","v")` leaves `p.offset` unchanged.
  - `TestBacklogTTL_KeepsWhenInUse`: no drop with a replica in `p.replicas`, with `isReplica`, or with ttl 0; with `aofFile` open (`openAOF` in a temp dir) the stream is dropped but `everActive` stays true; with `rewrite != nil` the same.
  - `TestBacklogTTL_RaceWithAttach` (package `server_test`): ttl 1; for 3 s, 4 writers run while a loop attaches a recorder, reads its sync and closes it, sleeping 0-1.5 s at random; then attach one real in-process replica, `WAIT 1 5000` = `:1`, `DEBUG DIGEST` equal. Run with `-race`.
  - `TestReplDisableTCPNoDelay` (unix): over a loopback TCP pair, `applyReplicaNoDelay(conn, true)` makes `getsockopt(TCP_NODELAY) == 0` (through `SyscallConn().Control` and `syscall.GetsockoptInt(fd, syscall.IPPROTO_TCP, syscall.TCP_NODELAY)`); `false` → `!= 0`.
- [ ] **Step 2: Run, expect FAIL** `go test ./src/internal/config ./src/internal/server -run 'TestReplParams|TestBacklogTTL|TestReplDisableTCPNoDelay' -count=1` → `undefined: expireBacklog` / unknown param.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run, expect PASS** with `-race`; also `go test ./src/internal/config -count=1` (the rewrite round-trip tests see the two new params).
- [ ] **Step 5: Commit** `feat(replication): repl-backlog-ttl frees the stream and the serialized path; repl-disable-tcp-nodelay`.

### Task 11: `BenchmarkPropagateReplicas` and the zero-allocation guard

**Files:**
- Create: `src/internal/server/propagate_bench_test.go` (package `server`; `bench_test.go` is package `server_test` and cannot call `propagate`)

**Interfaces:**
- Consumes: `replStream`, `replCursor`, `propagator.propagate`.
- Produces (test-only): `func attachNullReader(p *propagator) (stop func())`: under `p.mu` a cursor at `end`. Its goroutine loops `wait`, then `advance` to `end`, with no I/O. `stop` sets its dead flag and calls `wakeAll`.

- [ ] **Step 1: Write**
  - `BenchmarkPropagateReplicas/{0,1,2,4,8}`: `s := New(config.Default(), nil)`; under `p.mu`: `everActive.Store(true)`, `stream.reset(p.offset)`; attach N null readers; `b.ReportAllocs()`; `b.RunParallel`, each goroutine with its own pre-built `[]propagatedCommand{{db: 0, args: SET key:<g> xxx}}`, calling `p.propagate(cmds, false)`.
  - `TestPropagate_ZeroAllocsWithReaders`: for N ∈ {0, 4}: `testing.AllocsPerRun(2000, ...)` of one `propagate` = `0`.
- [ ] **Step 2: Run** `go test ./src/internal/server -run TestPropagate_ZeroAllocsWithReaders -count=1` → PASS, and `go test ./src/internal/server -run '^$' -bench BenchmarkPropagateReplicas -benchtime 200000x` → five lines, all `0 allocs/op`. On the laptop, ns/op for 8 readers should be within about 1.5× of 0 readers; report the numbers, do not tune for them.
- [ ] **Step 3: Commit** `test(bench): BenchmarkPropagateReplicas guards O(1)-in-N propagation`. (The controller adds the host's lines to `bench/results/microbench-baseline.txt` in Task 14.)

### Task 12: Functional, e2e and load coverage

**Files:**
- Modify: `src/test/functional/replication_test.go`, `src/test/e2e/replication_test.go`, `src/test/e2e/crash_ack_test.go`
- Create: `src/test/load/replicas_test.go` (`//go:build load`)

- [ ] **Step 1: Functional tests** (existing helpers `attach`, `replicationPair`, `syncReplica`, `infoField`, `waitFor`)
  - `TestReplication_FourReplicasFollowMixedWorkload`: 4 replicas; mixed workload over all types plus `MULTI`/`EXEC` and `EVAL`; `WAIT 4 5000` = `:4`; `DEBUG DIGEST` equal on all five.
  - `TestReplication_ReattachWithinBacklogIsPartial`: attach, write, `CLIENT KILL TYPE replica` on the master; the link comes back up; master `sync_partial_ok` +1, `sync_full` unchanged; data equal.
  - `TestReplication_ReattachAfterBacklogIsFull`: master `CONFIG SET repl-backlog-size 16384`; attach and sync; `CLIENT KILL TYPE replica` on the master, then at once write 512 KiB (the replica's `linkLoop` waits 1 s before it reconnects, so the window has moved past its offset); link up again; `sync_full` +1, `sync_partial_ok` unchanged; data equal. (`REPLICAOF NO ONE` is not used here: promotion rotates the replica's replid, which forces a full sync whatever the backlog holds.)
  - `TestReplication_BacklogTTLThenReattach`: master `CONFIG SET repl-backlog-ttl 1`; attach, then `REPLICAOF NO ONE` on the replica; within 5 s the master shows `repl_backlog_active:0` and a different `master_replid`; `SET x 1`; attach again → link up, `GET x` = `"1"`. (`everActive` itself is checked in Task 10's unit test, because functional tests cannot see it.)
- [ ] **Step 2: E2E tests** (real processes, `startProc`)
  - `TestFourReplicasSurviveKillUnderPipelinedLoad`: master + 4 replicas; go-redis pipelined writers (pipeline 16, 8 clients) for 3 s; at 1 s `SIGKILL` replica 2 and restart it on the same dir with `--replicaof`; after the load `WAIT 4 10000` = 4; `DEBUG DIGEST` equal on all.
  - `TestStoppedReplicaDroppedAtLimitThenResyncs`: master `--client-output-buffer-limit "replica 8mb 2mb 2"`; one replica; `SIGSTOP` it; write 32 MiB; master `client_output_buffer_limit_disconnections ≥ 1` and `connected_slaves:0` within 10 s; `SIGCONT`; link up, `WAIT 1 10000` = 1, digests equal.
  - `crash_ack_test.go`: `crashAndCheck` gains a `replicas int` parameter (existing calls pass 0); new `TestCrashKeepsEveryAcknowledgedWriteWithReplicas` runs `everysec`, conns 8, with 2 replica processes attached before the load. Every acknowledged key is present after the master's restart.
- [ ] **Step 3: Load scenario** `TestReplicas`: skips with `LOAD_ADDR` (external); `LOAD_REPLICAS` (default 2) in-process replicas of the in-process target; pipelined `SET`/`INCR` writers for `LOAD_DURATION`; invariants: 0 errors, `WAIT N 10000` = N, every replica's `slave_repl_offset` = master's `master_repl_offset`, `DEBUG DIGEST` equal, master `mem_total_replication_buffers ≤ backlog + 256 MiB + 64 KiB` on every 100 ms sample.
- [ ] **Step 4: Run locally**
  - `go test ./src/test/functional -run Replication -count=1` → PASS
  - `cd src/test/e2e && go test -run 'Replica|Replicas|Crash' -count=1` → PASS (local processes only, no Docker)
  - `LOAD_DURATION=5s go test -race -tags load ./src/test/load -run TestReplicas -count=1` → PASS
- [ ] **Step 5: Commit** `test(replication): fan-out functional, e2e and load coverage`.

### Task 13: Documentation

**Files:**
- Modify: `docs/architecture.md` (diagrams at lines ~23-24, ~57, ~145, ~197: "backlog → replica sender" becomes "shared stream → replica writers (cursors)"; PSYNC continues from a cursor), `docs/redis-compatibility.md` (`repl-backlog-ttl` and `repl-disable-tcp-nodelay` now real, with Redis defaults; `client-output-buffer-limit` replica usage = bytes behind the stream end, checked every 100 ms, overshoot ≤ stream rate × 100 ms), `docs/guides/05-security.md` (same limit semantics; `mem_total_replication_buffers`; `mem_clients_slaves` now counts only bytes beyond the backlog), `deploy/distcache.conf` (`repl-backlog-ttl 3600`, `# repl-disable-tcp-nodelay no` beside `repl-backlog-size`), `docs/release-notes.md` (unreleased section: shared replication buffer; the soft limit now acts on lag measured in the shared stream; new INFO field; the two params).

- [ ] **Step 1: Edit** the files above. Claim no performance numbers; Task 14 records them.
- [ ] **Step 2: Verify** `go test ./src/internal/config -count=1` (if a docs-vs-params test exists it passes) and `make docs-commands && git diff --exit-code docs/commands.md` (no command changed).
- [ ] **Step 3: Commit** `docs(replication): shared stream, repl-backlog-ttl, replica limits`.

### Task 14 (controller only): Phase 1 gate on the Linux host

Not for implementers. Same host, image, Go and Redis versions as Task 5; variants alternate; medians of 3 (bench-compare: 5).

- [ ] T2: `SETUPS=replicas REPLICA_MODE=null REPS=3`, `SET` P16 with 4 null replicas ≥ **90%** of DistCache 0-replica P16, same session.
- [ ] T3: `SETUPS=replicas REPS=3` (real), `SET` P16 p99 with 2 and 4 replicas ≤ **1.5×** the 0-replica p99, same session. Also WAIT latency (`WAIT 1 0` after each `SET`, P1), reported.
- [ ] T4: `REPS=5 scripts/bench-compare.sh old=<Task 4 commit> new=<branch> redis` with AOF off and `appendfsync everysec`: new/old ≥ **0.97** at every point; `make microbench` vs `bench/results/microbench-baseline.txt`: allocs/op unchanged, ns/op within 5%; append the `BenchmarkPropagateReplicas` lines to the baseline.
- [ ] T6: catch-up after burst ≤ Redis + 2 ms.
- [ ] T7: 4 real replicas, one `SIGSTOP`ped: master RSS growth ≤ hard limit + 10%; the paused replica is dropped at the hard limit or after 60 s over the soft limit; the others are unaffected.
- [ ] T1 (binding, reported as measured even though phase 2 is expected to be needed for 2 replicas): P16 and P1 with 2 and 4 real replicas against Redis in the same session.
- [ ] Durability: `cd src/test/e2e && go test -run Crash -count=3` on the host.
- [ ] 6.9 gate input: mutex profile of the 4-null-replica P16 run (share of write-path wait on `p.mu`), recorded for the B decision.
- [ ] Record everything as measured in `docs/benchmarks.md` plus a raw file in `bench/results/`; commit `docs(bench): replica fan-out phase 1 results`.

---

## Self-review notes

- Spec coverage: §6.1 → Task 6; §6.2 → Tasks 7, 8; §6.3 → Task 8 (+ nodelay in Task 10); §6.4 PSYNC/INFO → Task 8, TTL → Task 10, INFO memory → Task 9; §6.5 → Tasks 8, 9; §6.6 → Task 8; §10 phase 0 → Tasks 2-5; §10 phase 1 matrix → Task 14; §11 unit/integration/functional/e2e/load/bench → Tasks 1, 6-12. Out of scope by decision: §5.5 F2, §5.6, §6.7, §6.9.
- Recorded deviations: no per-block `used` atomic (Task 6); BenchmarkPropagateReplicas in an internal test file (Task 11); limits checked in the existing cron slot rather than a new ticker (Task 8); `mem_clients_slaves` takes Redis 7's counted-once meaning (Task 9); the backlog holds whole blocks, so `repl_backlog_histlen` may exceed `repl-backlog-size` by under 64 KiB, and `CONFIG SET repl-backlog-size` now acts on the live window (Task 8).
