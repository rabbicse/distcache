# Replica fan-out phases 2 and 4: replica apply loop and lock-free append — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Make a DistCache master with replicas keep its write rate and tail latency (lock-free append to the replication stream, spec §5.2, phase 4), and make a replica apply the stream at least twice as fast (spec §5.6, phase 2), keeping Redis's strict replication order.

**Architecture:** On the master, a write no longer takes the propagator lock `p.mu` while it holds its shard locks: it pushes its pre-encoded unit onto an atomic stack (one CAS, the ordering point), and whoever holds or wins `p.mu` drains the stack into the AOF buffer and the shared stream. Every other `p.mu` holder drains first, so offsets, WAIT targets, snapshot cuts and AOF acknowledgements see every pushed write. On the replica, `streamFromMaster` stops re-encoding, allocating and taking `p.mu` per command: it counts consumed bytes and publishes offset and forwarded bytes once per read batch.

**Tech Stack:** Go 1.27, stdlib only.

**Spec:** docs/superpowers/specs/2026-12-04-replica-fanout-design.md (approved 2026-12-04). Phase 1 results: docs/benchmarks.md "Replica fan-out phase 1 (2026-12-07)". The §6.9 gate for B tripped in phase 1: 4 null replicas 0.79× (< 0.90) and `p.mu` 30.5% of mutex wait (> 10%).

## Global Constraints

- Root module stdlib only; no new dependencies.
- `if len(cmds) == 0 || !p.everActive.Load() { return }` stays the **first statement** of `propagate`, nothing added before it (G2). T4: `scripts/bench-compare.sh` new/old ≥ **0.97** at every point (median of 5), AOF off and `everysec`; `make microbench` allocs/op unchanged, ns/op within 5%.
- The replication stream stays byte-for-byte identical (`replstream_golden_test.go` passes unchanged).
- Strict order: a replica applies and forwards commands in exactly the master's order. No parallel apply (spec non-goal; open question 8 is the user's).
- Replies acknowledging a write with `appendfsync everysec`/`no` go out only after its AOF bytes reached the kernel (`ackGate` contract); `appendfsync always` keeps the inline write+fsync path.
- Lock order stays `replication.mu` → `p.mu`, `ioMu` → `p.mu`; shard locks may be held when taking `p.mu`, never the reverse.
- Every file touched: file-level doc comment, doc comments on declarations, idiomatic Go names. Commits authored by Md Mehedi Hasan, no Co-Authored-By or "Generated with" trailers.
- Targets for the gate (Task 6): T2 ≥ **90%**, T3 ≤ **1.5×**, T4 as above, T5 replica apply ≥ **2×** the phase 1 rate on the same host, T6 ≤ Redis + **2 ms** (reported as measured if missed), T1 reported.

## Review Focus

1. `CONFIG SET appendfsync always` ↔ `everysec` while 50 clients write: no byte lost, duplicated or reordered in the AOF or the stream → Task 4 test `TestPushAppend_FsyncModeSwitchUnderLoad`.
2. A write pushed while another goroutine holds `p.mu` for an admin path (INFO, ROLE, cron PING), and then no further writes: it must still reach replicas promptly → Task 4 test `TestPushAppend_NoStrandedUnit`.
3. Units in different databases (MULTI/EXEC with SELECT inside, writes to db 0 and db 3 interleaved from many clients): every unit carries the right SELECT → Task 4 test `TestPushAppend_InterleavedDatabases`.
4. AOF rewrite or full sync starting while units are pushed but not drained: the snapshot cut plus the stream after it contain every write exactly once → Task 4 test `TestPushAppend_SnapshotCutSeesPushed`.
5. A sub-replica full sync or AOF rewrite starting on a replica in the middle of an applied batch: no command lands both in the snapshot and in the stream after it → Task 2 test `TestApply_SubReplicaSyncDuringApplyNoDuplicates`.
6. `REPLCONF GETACK` in the middle of a batch the replica read in one go: the ACK reports the offset including the GETACK and nothing after it → Task 2 test `TestApply_GetAckMidBatchExactOffset`.

---

### Task 1: `resp.Reader` counts consumed bytes

**Files:**
- Modify: `src/internal/resp/reader.go`
- Test: `src/internal/resp/reader_test.go`

**Interfaces:**
- Produces: `func (r *Reader) Consumed() int64` — total bytes of every command or value returned so far (including the terminating CRLFs, blank lines and empty multibulks skipped), monotonic, not safe for concurrent use.

- [ ] **Step 1: Write the failing test** `TestReader_Consumed`: feed `"*1\r\n$4\r\nPING\r\n\r\n*3\r\n$3\r\nSET\r\n$1\r\nk\r\n$3\r\nabc\r\n*0\r\nPING\r\n"`; after each `ReadCommand` assert `Consumed()` equals the byte offset just past that command (14, then 16+29=45 after the blank line and SET, and so on — compute the expected values from the literal with `strings.Index` in the test, not by hand). Include a bulk split across two underlying reads (use `iotest.OneByteReader`).
- [ ] **Step 2: Run** `go test ./src/internal/resp -run TestReader_Consumed` → FAIL (undefined).
- [ ] **Step 3: Implement** a `consumed int64` field incremented in `readLine` (line length + CRLF) and `readBulk` (n + CRLF).
- [ ] **Step 4: Run** `go test ./src/internal/resp` → PASS; `go test -run ^$ -bench ReadCommand -benchmem -count 5 ./src/internal/resp` before and after: allocs/op unchanged, ns/op within 5%.
- [ ] **Step 5: Commit** `feat(resp): Reader.Consumed counts the bytes of each command read`.

### Task 2: Replica apply loop (spec §5.6)

**Files:**
- Modify: `src/internal/server/replication.go` (`streamFromMaster`, the reader size at the `resp.NewReader(conn, 64*1024)` call, the ack goroutine)
- Test: create `src/internal/server/replapply_test.go`

**Interfaces:**
- Consumes: `(*resp.Reader).Consumed()` (Task 1).
- Produces: nothing new outside `streamFromMaster`; `masterOffset`, `offsetValue()`, INFO `slave_repl_offset` keep their meaning.

Behavior to implement (from spec §5.6, decided):
- Reader buffer 256 KiB (`256 << 10`).
- No `SetReadDeadline` per command: the 1 Hz ack goroutine also calls `conn.SetReadDeadline(time.Now().Add(60 * time.Second))`; set it once before the loop.
- `lastIO` stored once per batch. A batch ends when `br.Buffered() == 0` after a command, or at GETACK.
- Command name checks with `bytes.EqualFold(args[0], bPing)` etc., no `strings.ToLower`, no allocation.
- Offset: the batch's byte count is `br.Consumed()` delta. At the end of a batch, one call publishes it: add `func (p *propagator) feedApplied(n int64, raw []byte, selectDB int)` in `propagate.go`; it takes `p.mu` once, adds `n` to `p.offset` when `!active()`, otherwise feeds `raw` (whose length must equal `n`) exactly as `feedRaw` does; it sets `lastDB` from `selectDB` when ≥ 0. Then `r.masterOffset.Store(...)` once.
- `raw` is built only while `p.everActive.Load()` is true (the replica has its own sub-replicas, AOF or rewrite): append `resp.AppendCommand(rawBuf, args...)` for every command of the batch into one reused buffer; otherwise `raw` is nil. (Re-encoding equals the master's bytes for canonical input, which is what masters send; this is today's behavior.)
- `selectDB` for the batch is the db of the last SELECT in it.
- GETACK: end the batch including the GETACK's own bytes, publish, then `sendAck()`.
- `feedRaw` stays for other callers.
- Snapshot cuts exclude a half-published batch: add `applyMu sync.Mutex` to `replication`. `streamFromMaster` holds it from the first command of a batch until that batch is published. Every path that starts a consumer and takes a snapshot cut on this node must take `applyMu` before its snapshot barrier while `r.isReplica()`: the sub-replica full sync in `attachReplica`, `openAOF` + its rewrite, `rewriteAOF`. Lock order: `applyMu` → shard locks / snapshot barrier → `p.mu`. A batch is bounded by one read buffer (256 KiB), so a cut waits at most one batch. This also closes today's one-command window, where a command is applied but `feedRaw` has not yet counted it when the cut happens.

- [ ] **Step 1: Write the failing tests** in `replapply_test.go` (internal package `server`, a master and replica via `testutil` or the existing helpers in `replfanout_test.go`):
  - `TestApply_OffsetMatchesMasterAfterMixedStream`: master gets 10,000 mixed writes (SET, MULTI/EXEC, SELECT 3 writes, EXPIRE, a script) from 8 clients; then `WAIT 1 5000` returns 1, master `master_repl_offset` == replica `slave_repl_offset`, and `DEBUG DIGEST` (or per-db `DBSIZE` + key dump comparison helper already used in replica tests) equal.
  - `TestApply_ChainedReplicaGetsIdenticalBytes`: master → replica A → replica B (B recorded with the `recordStream` helper from `replstream_golden_test.go`); after the same workload, B's received bytes after its full sync equal A's received bytes from the same offset.
  - `TestApply_GetAckMidBatchExactOffset`: a fake master (`net.Pipe` or a listener) sends, in one `Write`, `SET a 1`, `REPLCONF GETACK *`, `SET b 2`; the ACK the replica sends carries an offset equal to the bytes of the first two commands (after the full-sync handshake offset).
  - `TestApply_SubReplicaSyncDuringApplyNoDuplicates`: master gets `INCR c<i%64>` from 16 clients for 2 s; during it, replica A gets a sub-replica B (`REPLICAOF` A) and `BGREWRITEAOF` with `appendonly yes` on A; after the load stops and `WAIT` settles, every counter is equal on master, A, B, and in A's reloaded AOF.
  - `BenchmarkApplySet`: fake master streams N pre-encoded `SET k<i> v` over loopback TCP to a replica in-process; reports ns/op and allocs/op per applied command.
- [ ] **Step 2: Run** `go test ./src/internal/server -run TestApply_ -count=1` → the GETACK test may pass or fail on old code; record. Run `BenchmarkApplySet -count 5` on old code and save the numbers in the report.
- [ ] **Step 3: Implement** as described above.
- [ ] **Step 4: Run** `go test ./src/internal/server -run 'TestApply_|Repl|Psync|Wait' -race -count=1` → PASS; `BenchmarkApplySet -count 5`: allocs/op lower than before (target: 0 from the loop itself; whatever `processCommand` allocates remains), ns/op reported.
- [ ] **Step 5: Commit** `perf(replication): replica applies the stream without per-command encode, lock and deadline`.

### Task 3: `p.mu` discipline helpers (no behavior change)

**Files:**
- Modify: `src/internal/server/propagate.go`, `src/internal/server/replication.go`, `src/internal/server/replwriter.go`, and every other non-test file in `src/internal/server` that calls `p.mu.Lock()` / `propagator.mu.Lock()` (find with `grep -n 'mu.Lock()' src/internal/server/*.go | grep -i 'propagat\|p\.mu'`).
- Test: create `src/internal/server/propagate_lock_test.go`

**Interfaces:**
- Produces: `func (p *propagator) lock()` and `func (p *propagator) unlock()`. In this task they are exactly `p.mu.Lock()` / `p.mu.Unlock()`; Task 4 gives them the drain behavior. Every acquisition of `p.mu` outside these two functions (and `TryLock` inside Task 4's push path) goes through them.

- [ ] **Step 1: Write the failing test** `TestPropagatorLock_OnlyThroughHelpers`: parse every non-test `.go` file in the package with `go/parser`, and fail listing file:line for any selector call `X.mu.Lock`, `X.mu.Unlock`, `X.mu.TryLock` where X's text is `p`, `s.propagator`, `r.server.propagator` or any expression ending in `propagator`, outside the bodies of `lock`, `unlock` and (later) `tryDrain`. (A textual check on the AST is enough; it must not flag `r.mu`, `sh.mu`, `ackMu`.)
- [ ] **Step 2: Run** → FAIL listing the current call sites.
- [ ] **Step 3: Implement** the two helpers and convert every call site, including `defer p.mu.Unlock()` → `defer p.unlock()`.
- [ ] **Step 4: Run** `go test ./src/internal/server -count=1` and `go vet ./...` → PASS.
- [ ] **Step 5: Commit** `refactor(propagate): take the propagator lock through lock/unlock`.

### Task 4: Lock-free append (spec §5.2)

**Files:**
- Modify: `src/internal/server/propagate.go`
- Test: create `src/internal/server/propagate_push_test.go`

**Interfaces:**
- Consumes: `lock()`/`unlock()` (Task 3).
- Produces:
  - `type pushedUnit struct { buf []byte; db0, dbLast int; next *pushedUnit }` — pooled (replaces the `*[]byte` in `encodeBufs`; `buf` keeps the `selectRoom` headroom).
  - `pending atomic.Pointer[pushedUnit]`, `pushedBytes, fedBytes atomic.Int64` (payload bytes excluding SELECTs inserted at drain).
  - `func (p *propagator) drainLocked() int` (mu held; returns units drained), `func (p *propagator) tryDrain()`.
  - `drainSignal chan struct{}` (cap 1) and a drain goroutine started with the AOF writer / first stream attach, stopped on `server.done`.

Algorithm (decided):
- `propagate`, after the unchanged first statement: when `appendfsync` is `always`, keep the current path (ioMu, then `lock()`, which drains first, then feed inline). Otherwise encode into a pooled `pushedUnit`, `pushedBytes.Add(len payload)`, push with a CAS loop onto `pending` **while the caller still holds its shard locks** (the push is the ordering point), then `tryDrain()` and return. No `p.mu.Lock()` on this path.
- `drainLocked`: `list := pending.Swap(nil)`; reverse to FIFO; for each unit, if `active()`, insert SELECT via `putSelect` when `db0 != lastDB`, set `lastDB = dbLast`, `feedLocked(unit payload, false)`; always `fedBytes.Add(len payload)` and return the unit to the pool; repeat swapping until `pending` is nil or 256 units were drained in this call.
- `lock()`: `p.mu.Lock(); p.drainLocked()`. `unlock()`: `p.mu.Unlock()`, then if `pending.Load() != nil` call `tryDrain()`; if any units were drained, `p.stream.wake()`.
- `tryDrain()`: loop: if `pending.Load() == nil` return; if `!p.mu.TryLock()` return (the holder drains in its `unlock`); `n := drainLocked()`; `p.mu.Unlock()`; wake; if this call has drained ≥ 256 units in total and `pending` is still non-nil, send on `drainSignal` (non-blocking) and return, so a client goroutine never drains for others for long; the drain goroutine runs `lock(); unlock()` per signal.
- `ackGate`: before reading `aofQueued`, if `fedBytes.Load() < pushedBytes.Load()`: with `wait`, `lock(); unlock()` (drains everything pushed so far, including this client's units, so `aofQueued` covers them); without `wait`, return false.
- WAIT's target, `offsetValue`, ROLE/INFO offsets, PSYNC, `expireBacklog`, snapshot cuts and `closeAOF` already take `lock()` after Task 3, so they see every pushed unit.

- [ ] **Step 1: Write the failing tests** in `propagate_push_test.go`:
  - `TestPushAppend_NoMuOnWritePath`: with a replica attached and `everysec` AOF, hold `p.mu` from the test goroutine; a `SET` from a client returns `+OK` within 1 s (old code blocks until the test releases it). Release, then assert the SET reaches the AOF file and the replica.
  - `TestPushAppend_NoStrandedUnit`: hold `p.mu`; run one `SET` (returns, AOF off, replica attached); release with `p.unlock()`; within 100 ms, without other writes, the replica has the key.
  - `TestPushAppend_InterleavedDatabases`: 16 clients, half writing to db 0 and half to db 3, plus MULTI/EXEC units switching dbs; then a replica's per-db contents equal the master's and the recorded stream parses with every command in the db its SELECT says.
  - `TestPushAppend_FsyncModeSwitchUnderLoad`: 50 clients `INCR` distinct counters for 2 s while another goroutine toggles `CONFIG SET appendfsync always`/`everysec` every 50 ms; then reload the AOF into a fresh server (`loadAOF` via `testutil.StartServer` with the same dir) and assert every counter equals the number of `+OK`/integer replies its client received.
  - `TestPushAppend_SnapshotCutSeesPushed`: under 16 writing clients, attach a replica (full sync) and trigger `BGREWRITEAOF`; after quiescing, replica contents == master, and reloaded AOF == master.
  - `TestPushAppend_AckGateCoversOwnUnit`: `everysec`, `writerPaused` set (test hook), hold `p.mu` from another goroutine for 50 ms while a client sends `SET`; the reply must not arrive before the AOF file contains the SET (poll the file size after reading the reply).
  - Existing: `replstream_golden_test.go`, crash e2e `TestCrashKeepsEveryAcknowledgedWrite*`, `TestPropagate_*` poison tests all pass unchanged.
- [ ] **Step 2: Run** `go test ./src/internal/server -run TestPushAppend_ -count=1` → `NoMuOnWritePath` FAILS (times out) on Task 3's code; others may pass; record which.
- [ ] **Step 3: Implement** as above.
- [ ] **Step 4: Run** `go test ./src/internal/server -race -count=3 -run 'PushAppend|Propagate|Repl|Psync|Wait|AOF|Aof|Backlog'`, `go test ./src/internal/... ./src/test/functional/... -count=1`, `cd src/test/e2e && go test -run 'Crash|Replica' -count=2` → PASS. `go test -run ^$ -bench 'PropagateReplicas|ParallelSet|Pipeline16' -benchmem -count 5 ./src/internal/server` before/after in the report; allocs/op must not rise.
- [ ] **Step 5: Commit** `perf(propagate): writes push their unit onto a lock-free stack; the lock holder drains it`.

### Task 5: Benchmark replicas on their own CPUs

**Files:**
- Modify: `scripts/bench-cluster.sh`, `docs/benchmarks.md` ("How it was measured" note only)

**Interfaces:**
- Produces: env `REPLICA_CPUS` (default: same as `SERVER_CPUS`, so the published setup is unchanged). When set, replica containers are pinned to it and the master to `SERVER_CPUS`.

- [ ] **Step 1: Implement** the variable and print the CPU layout in the run header.
- [ ] **Step 2: Verify** `bash -n scripts/bench-cluster.sh`; `shellcheck` if installed; dry-run `SETUPS=replicas NODES=3 REPS=1 SERVER_CPUS=0,4 REPLICA_CPUS=1,5` on the controller's host (controller runs it on .50).
- [ ] **Step 3: Commit** `bench(cluster): REPLICA_CPUS pins replicas apart from the master`.

### Task 6 (controller only): Gate on the Linux host

Not for implementers. Same host, image, Go and Redis versions as phase 1; build from a clean detached checkout; variants alternate; note the host's load average per run.

- [ ] T4: `REPS=5 scripts/bench-compare.sh old=<phase 1 merge> new=<branch> redis`, AOF off and `everysec`, plus microbench on the host ×5.
- [ ] T2 (n=10,000,000, the phase 1 `inner.sh` method): 0/1/4 null replicas ×3, master CPU µs/op, mutex profile.
- [ ] T5: `distcache-bench --replica-apply` probe, old vs new, ×3.
- [ ] T1, T3, T6: `SETUPS=replicas REPS=3`, NODES 1 3 5, shared CPUs (published setup) and `SERVER_CPUS=0,4 REPLICA_CPUS=1,5`.
- [ ] WAIT latency (`waitlat`, 2 and 4 replicas, ×3) and T7 (paused replica + control).
- [ ] Crash e2e ×3 on the host.
- [ ] Record as measured in `docs/benchmarks.md` + `bench/results/`; commit `docs(bench): replica fan-out phases 2 and 4 results`.

---

## Amendment (2026-12-07): apply pipeline and parallel apply

Added after the T5 probe measured 1.6x. Spec: `docs/superpowers/specs/2026-12-07-replica-parallel-apply-design.md` (read it; it is the authority for Tasks 7 and 8). Task 4b (fewer allocations per parsed command) is recorded in the ledger. Task 6 runs after Task 8, and its T5 line becomes: apply probe old vs new at `APPLY_CPU=0`, at `APPLY_CPU=0,1,4,5` with workers 1, and with workers 4; T5 is judged on the 4-CPU runs. T1/T3 are also run with `replica-apply-workers 4`.

### Task 7: Replica apply pipeline (reader and applier goroutines, strict order)

**Files:**
- Modify: `src/internal/server/replication.go` (`streamFromMaster` and helpers); create `src/internal/server/replapply.go` for the batch type, free list and the two stages if that keeps `replication.go` readable
- Test: `src/internal/server/replapply_test.go`, `src/internal/server/export_test.go`

**Interfaces:**
- Consumes: `resp.Reader.ReadCommand`/`Consumed`/`Buffered`, `linkReader.reads`, `p.feedApplied(n, raw, selectDB)`, `r.applyMu`, `replReadBufSize`, the `SetReplReadTimeout` test hook.
- Produces: an applier that takes a `*replBatch` and applies it in order; Task 8 dispatches the same batch to workers. Keep the per-command record (`args`, the `Consumed` mark after it) in the batch so Task 8 can reuse it.

- [ ] **Step 1: Write the failing tests:** `TestApplyPipeline_ReadErrorPublishesParsed` (fake master writes K complete commands then a truncated one and closes; the replica's offset equals exactly the bytes of the K commands and the K keys exist); `TestApplyPipeline_NoGoroutineLeak` (connect/drop the link 20 times; `runtime.NumGoroutine` returns to within +2 of the baseline). The existing `TestApply_StalledCommandKeepsLink`, `TestApply_SilentMasterTimesOut`, `TestApply_LongStreamPublishesBoundedBatches` keep passing unchanged.
- [ ] **Step 2: Run** them; the leak and read-error tests may already pass on the old loop. Note which.
- [ ] **Step 3: Implement** per the spec "Stage 1": bounded channel, at most 4 batches in flight, batch reuse through a free list (no allocation per batch in steady state), error batch last, GETACK ends its batch and is answered by the applier after publish, forwarding bytes built by the reader, clean shutdown.
- [ ] **Step 4: Verify:** `go test ./src/internal/server -race -count=3 -run 'Apply|Repl|Psync|Wait|Getack|AOF|Backlog'`; `go test ./src/internal/... ./src/test/functional/...`; `cd src/test/e2e && go test -run 'Crash|Replica' -count=1 ./...`; `BenchmarkApplySet` count 5 before/after at `-cpu 1` and default: at most 5% slower at `-cpu 1`, allocs/op not higher.
- [ ] **Step 5: Commit** `perf(replication): replicas read and apply the stream on separate goroutines`.

### Task 8: Opt-in parallel apply (`replica-apply-workers`)

**Files:**
- Modify: `src/internal/config/config.go` (`intParam("replica-apply-workers", ..., 1, 64)`, default 1, live), `src/internal/server/replapply.go` (dispatch, workers), `scripts/bench-cluster.sh` (`APPLY_ARGS`: extra server args for `apply_probe`, default empty), the doc that describes replicas (ordering guarantee with workers > 1), `deploy/distcache.conf` (commented entry), `docs/commands.md` only if `make docs-commands` changes it
- Test: `src/internal/server/replapply_test.go`, config tests

**Interfaces:**
- Consumes: Task 7's batch and applier; `keysInto` and the command table flags to classify; the keyspace shard index of a key.
- Produces: `replica-apply-workers` (1 = Task 7 behaviour exactly).

- [ ] **Step 1: Write the failing tests:**
  - `TestParallelApply_DatasetMatchesMaster`: workers 4; 50 clients on the master write interleaved SET/INCR/APPEND/HSET/LPUSH/EXPIRE across 10,000 keys in db 0 and db 3, with MULTI/EXEC blocks, MSET across shards and one FLUSHDB of db 3 mid-run. After `WAIT 1 0`, the replica's dump of every key (type, value, TTL present or not) equals the master's.
  - `TestParallelApply_PerKeyOrder`: INCR and APPEND sequences on 100 keys; the final values equal the master's.
  - `TestParallelApply_GetackCountsAppliedOnly`: a GETACK after a batch reports an offset at which every command of that batch is visible on the replica.
  - `TestParallelApply_ConfigSwitchUnderLoad`: CONFIG SET `replica-apply-workers` 1↔8 every 50 ms during the dataset test; the datasets are still equal at the end.
  - A config param test: range, default 1, CONFIG GET/SET/REWRITE.
- [ ] **Step 2: Run** them to see them fail (the config param is missing).
- [ ] **Step 3: Implement** per the spec "Stage 2": dispatch rule, barrier for everything else, per-worker master `Client` whose db follows SELECT barriers, wait for idle workers at batch end before publish, worker panic recovered and returned to the applier.
- [ ] **Step 4: Verify:** all Task 7 commands, plus `-race -count=3 -run ParallelApply`; `BenchmarkApplySetWorkers/{1,2,4}` count 5; `bash -n scripts/bench-cluster.sh`; `make docs-commands` is clean if it applies.
- [ ] **Step 5: Commit** `feat(replication): replica-apply-workers applies single-key writes on per-shard workers`.
