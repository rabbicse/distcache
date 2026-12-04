# Replica fan-out: design

**Approved 2026-12-04** with every recommendation in section 14 (A first, B only behind the 6.9 gate; `repl-backlog-ttl` 3600 s; T1 and T2 both binding). Nothing here is implemented yet.

**Since this was written:** secure-by-default part A (merged at `de01e7d`) already enforces `client-output-buffer-limit` for replicas, counts replica output in `used_memory`, and streams the replica's full-sync payload to a file. Section 6.5 builds on that code instead of adding a new check, and the line numbers below refer to `51cc533`, not current master.
Code read at master `51cc533`; line numbers refer to that commit. Scope: the root module (stdlib only).

The local numbers in section 4 come from throwaway probes on an Apple M1 (8 cores, macOS, Go 1.27.3).
They were run in this worktree and deleted afterwards; none of that code is committed. They show where
the time goes and how the costs grow. They are **not** results for the Linux test host: macOS loopback
syscalls cost more than Linux's, and the M1 cores are faster than the i7-4790's. No Docker run or
benchmark was made on 192.168.0.50 for this document.

Related specs: [durability design](2026-12-04-durability-design.md) (group commit plan, WAITAOF),
[durability data-loss fixes](2026-12-04-durability-dataloss-fixes-report.md) (AckGate, `aofQueued`/`aofWritten`,
`ioMu`), [distcache-sink design](2026-12-04-distcache-sink-design.md) (approved; attaches as a replica),
[encryption at rest](2026-12-04-encryption-at-rest-design.md) (no plaintext data on disk).

## 1. Intent

DistCache exists to be fast. One node matches or beats one Redis node, but with replicas attached the master
loses most of its write throughput. `docs/benchmarks.md:302-318` ("One master with replicas", run of
2026-12-02, `scripts/bench-cluster.sh`, i7-4790, every server container on the same four hardware threads
`0,1,4,5`, `redis-benchmark` 8.4.8 on the other four, `-c 50 -r 100000`, `--threads 2`, medians of three
rounds, thousands of operations per second):

| Nodes | `SET` on the master, pipeline 16: DistCache / Redis | `SET`, no pipelining: DistCache / Redis | Replicas caught up after a burst: DistCache / Redis |
|---|---:|---:|---:|
| 1 (no replicas) | 889 / 888 | 145 / 133 | — |
| 3 (2 replicas) | 228 / 666 | 100 / 114 | 7 ms / 6 ms |
| 5 (4 replicas) | 135 / 421 | 80 / 107 | 13 ms / 12 ms |

p99 from the raw file (`bench/results/2026-12-02-linux-i7-4790-multi-node.md:66-84`), pipeline 16:
DistCache 4.26 / 19.84 / 31.49 ms for 0 / 2 / 4 replicas, Redis 1.81 / 2.02 / 3.25 ms.

With pipelined writes DistCache keeps 26% of its single-node rate with 2 replicas and 15% with 4; Redis keeps
75% and 47%. This design removes the part of that loss that grows with the replica count. It does not slow
the no-replica path, and it keeps the replication stream byte-for-byte what it is today.

## 2. Goals, non-goals, targets

Goals:
- G1. Master work per write does not grow with the number of replicas: one encode, one copy, no per-replica
  work under any shared lock.
- G2. No change to the no-replica, AOF-off path: the same instructions run before the `everActive` check
  (`propagate.go:95`).
- G3. The path stops paying for replication once replicas are gone (today it pays forever).
- G4. Full sync stops holding the whole snapshot in master memory.
- G5. Memory for slow replicas is bounded once, not once per replica, and `client-output-buffer-limit replica`
  is enforced.
- G6. The replica's own apply loop costs less CPU per command. In the published benchmark the replicas share
  the master's CPUs, so their cost shows up in the master's number.

Non-goals: cluster mode; parallel apply on replicas (open question 8); TLS; Redis RDB compatibility of the
full-sync payload (it stays DCSNAP); making reads scale across nodes (the GET column of the same table).

Targets (pass/fail details in section 10):
- T1, the published setup (shared CPUs): DistCache ≥ Redis in the same session, median of 3, for `SET` P16
  and P1 with 2 and 4 replicas. With the published Redis numbers that means at least **666k / 421k** (P16)
  and **114k / 107k** (P1).
- T2, the master alone (replicas cost nothing to the master's CPUs; section 10): with 4 replicas the master
  keeps **≥ 90%** of its 0-replica `SET` P16 rate. Today, measured locally, it keeps 27%.
- T3, latency: `SET` P16 p99 with 2 and 4 replicas **≤ 1.5×** DistCache's own 0-replica p99 in the same
  session (today 4.7× and 7.4×).
- T4, no regression: 0 replicas, AOF off, and AOF `everysec`: ratio ≥ 0.97 against master in
  `bench-compare.sh` (median of 5), and the microbenchmarks in `make microbench` unchanged in allocs/op.
- T5, the replica apply loop: ≥ 2× today's commands per second on one replica (measured locally today:
  709k `SET`/s, 1.41 µs each).

T1 is the user's requirement. Section 9 explains why the master-side work alone is not expected to reach T1
at 2 replicas on shared CPUs, and why phase 2 (the replica apply loop) is required for it.

## 3. How it works today (code read at 51cc533)

### 3.1 The write path

1. A write command runs under its shard locks. A single-shard write that cannot block usually runs on the
   shard's combiner (`dispatch.go:306-320`, `storage.Keyspace.Combine`). `Ctx.RunLocked` calls the handler,
   then `flushUnit`, with the shard lock still held (`dispatch.go:792-796`). Other paths call `flushUnit` at
   `dispatch.go:360` and `:392`. MULTI/EXEC propagates the whole unit, wrapped, at `cmd_tx.go:121-123`.
   Expiry `DEL`s come in at `dispatch.go:574` and `expire.go:145`.
2. `flushUnit` (`dispatch.go:559-567`) calls `propagator.propagate`.
3. `propagate` (`propagate.go:94-131`):
   - returns at once if `everActive` is false (`:95`). This is the no-replica, AOF-off fast path: one atomic
     load.
   - otherwise takes `ioMu` for `appendfsync always` (`:98-102`) and then **`p.mu`, one process-wide
     mutex** (`:103-104`);
   - encodes the commands into a **new** slice under `p.mu` (`var buf []byte` and `resp.AppendCommand(buf, …)`,
     `:108-129`), plus `SELECT` and `MULTI`/`EXEC` when needed. That is at least one allocation per write;
   - calls `feedLocked` (`:155-169`): adds to `p.offset`, appends to the AOF buffer (`writeAOF`, `:217-222`),
     copies into the backlog ring (`backlog.write`, `replication.go:54-65`), and then, **for every replica**,
     calls `r.enqueue(buf)` (`:165-167`).
4. `replicaConn.enqueue` (`replication.go:99-112`) takes the replica's own mutex, **appends a copy** to
   `r.buf`, checks the 256 MiB limit (`replicaOutputLimit`, `:97`) and does a non-blocking send on
   `r.signal`. All of this runs inside `p.mu`, inside the shard lock.
5. Each replica has a `sender` goroutine (`replication.go:121-144`). On a signal it swaps out `r.buf`, sets it
   to `nil` (`:130-131`; the next `enqueue` grows a new slice from zero), and writes it with one `write(2)`
   under `c.writeMu`.

The three claims in the brief, checked:
- **"Once any replica attaches, every write takes one global lock."** True. The brief's line numbers
  (`propagate.go` around 45-53) are out of date after the durability fix: the flag is declared at
  `propagate.go:62-69` and checked at `:95`. `everActive` is set to `true` at `replication.go:340` (first
  full sync), `propagate.go:191` (AOF opened), `:421` (rewrite) and `:530` (AOF swap). Nothing ever sets it
  back to `false`. The backlog is never freed either: `p.backlog` is assigned at `replication.go:342` and
  `:649` and never set to `nil`. So a master that had one replica, once, pays the serialized path until it
  restarts. The same lock is already taken on every write whenever the AOF is on.
- **"Each write is copied to every replica."** True: `propagate.go:165-167` → `replication.go:101`. Counting
  the backlog, a write is copied 1 + N times, and N sends go to N channels, all under `p.mu`.
- **"Full sync builds the whole snapshot in memory."** True: `replication.go:336-348` encodes into a
  `bytes.Buffer` through `writeSnapshot` (`persistence.go:118-130`) and writes it at `:360-365`. The cut
  function adds the replica to `p.replicas` (`:346`), so every write made during the encode and the transfer
  is also copied into `rc.buf`, up to 256 MiB. Two replicas syncing at once build two snapshots one after
  the other, because `snapMu` serializes them (`storage/keyspace.go:777-790`, released at `:836-846`). The
  replica side also reads the whole payload into memory (`ReadRaw(n)`, `replication.go:632`) before loading
  it (`:678-689`).

More costs found on the way:
- **Partial resync blocks every writer.** `attachReplica` holds `p.mu` while `backlog.from` copies the
  requested range one byte at a time with a modulo per byte (`replication.go:68-80`, called at `:312`), and
  while it does a blocking network write of `+CONTINUE` (`:313-315`). With the 64 MiB backlog that the sink
  design recommends, that is tens of milliseconds with every write stalled behind it.
- **Replication PING and WAIT's GETACK** go through the same `p.mu` and the same per-replica copies
  (`replication.go:219-233`, `:416-423`). WAIT polls every 5 ms (`:449`).
- **The replica's apply loop** (`replication.go:754-789`) does all of this for every command: a
  `SetReadDeadline` (`:755`), a `time.Now` (`:766`), re-encodes the parsed command into a new slice
  (`raw := resp.AppendCommand(nil, args...)`, `:767`), lower-cases the name into a new string (`:768`), runs
  the full dispatcher, takes `p.mu` in `feedRaw` (`:787`, `propagate.go:135-151`), and takes it again in
  `offsetValue` (`:788`, `replication.go:491-495`).
- `client-output-buffer-limit` is parsed and stored but not enforced (`config/config.go:593-597`), and
  `repl-diskless-sync*` is ignored (`config.go:396`). There is no `repl-backlog-ttl`.

### 3.2 What the AOF path already does (and must keep doing)

`writeAOF` appends to `p.aofBuf` under `p.mu` and bumps `aofQueued` (`propagate.go:217-222`). The batch is
written outside `p.mu`, under `ioMu` (`writeBatch`, `:280-311`), by the `aofWriter` goroutine or by a client
about to reply (`ackGate`, `:264-274`, installed as `resp.Writer.AckGate`, `client.go:106`). A reply leaves
only once `aofWritten ≥` the `aofQueued` it saw. `ioMu` is always taken before `p.mu`. None of this involves
replicas: like Redis, a reply never waits for a replica.

## 4. Where the time goes (local probes, macOS M1)

All probes ran an in-process master (`testutil.StartServer`) with 50 client goroutines. Each client sends
`SET key:<rand % 100000> xxx` with pipeline 16 or 1. Each data point is 2 s after a 0.3 s warm-up. A
"discard" replica is a raw TCP connection that sends `PSYNC ? -1` and throws away everything it receives, so
it costs the process almost no CPU. A "real" replica is a second in-process DistCache.

### 4.1 Throughput against replica count

| Replicas | discard, P16 | real, P16 | discard, P1 | real, P1 |
|---:|---:|---:|---:|---:|
| 0 | 958,904 | 1,050,867 | 133,189 | 132,856 |
| 1 | 430,406 | 451,675 | 118,959 | 112,705 |
| 2 | 348,359 | 289,713 | 111,638 | 102,489 |
| 4 | 260,100 | 216,789 | 102,325 | 90,929 |

The collapse happens with replicas that do no work at all (discard), so it happens on the master side:
4 replicas that cost the process almost nothing take P16 from 959k to 260k (27%). This matches the shape on
the Linux host (889k → 135k with 4 real replicas). Real replicas cost a further 17-20% because they share
the process's CPUs.

### 4.2 Where the CPU goes, 4 discard replicas, P16

CPU profile, 2.7 s run, 12.35 s of samples: **44% is inside `replicaConn.sender`**, nearly all of it in
`write(2)`. 22% is client serving (reads, parsing, replies, commands).

Send-side counters, added for the probe:

| Replicas (P16) | bytes per `write(2)` | `write(2)` per SET per replica | P16 SET/s |
|---:|---:|---:|---:|
| 1 | 157 | 0.235 | 387,977 |
| 2 | 132 | 0.280 | 305,158 |
| 4 | 163 | 0.226 | 206,772 |

An encoded `SET` here is about 37 bytes, so each sender writes about **4 commands per syscall** and parks and
wakes once per syscall. Redis writes to each replica once per event-loop iteration, and with 50 pipelining
clients one iteration covers hundreds of commands.

Mutex profile, same run: 62.7 s of waiting in 2.7 s. **47.3 s of it is on `p.mu` in `propagate`**, and
15.3 s on shard `RWMutex`es. Goroutines wait on `p.mu` while holding their shard lock (and on the combiner,
for every request queued on that shard), so the global lock's queue spreads into the shard locks. That is a
convoy.

### 4.3 What each fix buys alone

Batching the sends only (the sender sleeps 50 µs or 200 µs when it has less than 64 KiB pending), discard
replicas, P16:

| Replicas | no delay | 50 µs | 200 µs | `write(2)` per SET per replica at 200 µs |
|---:|---:|---:|---:|---:|
| 1 | 387,977 | 434,697 | 445,672 | 0.009 |
| 2 | 305,158 | 356,020 | 361,455 | 0.012 |
| 4 | 206,772 | 266,147 | 312,573 | 0.014 |

Syscalls fall 16-26×, but throughput rises only 15-51%. Batching is necessary but not enough: the work under
`p.mu` is still O(N).

The global lock with no replicas. "Detached" means that a replica attached once and then left: `everActive`
and the backlog stay, the replica set is empty, and each write takes `p.mu`, allocates, encodes and copies
into the backlog. Paired runs (the baseline is noisy on macOS):

| Run | detached, today | 0 replicas, same session | detached, encode moved out of `p.mu` | 0 replicas, same session |
|---|---:|---:|---:|---:|
| a | 541,857 | 853,638 | 693,195 | 834,597 |
| b | 505,537 | 708,722 | 717,448 | 812,573 |

Even without replicas, the stuck flag costs 29-37% (63-71% of the fast path). Encoding outside the lock into
a reused buffer brings it to 83-88% of the fast path.

### 4.4 The serialized section in isolation (sketch, not DistCache code)

A standalone benchmark in a scratch module: `RunParallel` on 8 Ps; each operation does some work outside any
lock, then publishes a 37-byte `SET` (ns/op, three runs):

| Variant | light work, 8 goroutines | ~1 µs work, 48 goroutines |
|---|---:|---:|
| No publish (the no-replica path) | 65 | 283-465 |
| Today, 0 replicas: lock, allocate and encode, ring copy | 425-454 (3 allocs) | 955-1,113 |
| Today, 1 / 2 / 4 replicas | 577-612 / 728-737 / 1,204-1,216 | — |
| Shared buffer: encode outside, lock, one copy, atomic publish | 289-309 (0 allocs) | 740-807 |
| Lock-free ordered publish (atomic reserve, then wait for the predecessor to commit) | — | 15,767-28,047 |

- Today's serialized cost grows linearly with N, by about 190 ns per replica on this machine. The shared
  buffer's cost does not depend on N.
- A mutex with a one-copy critical section still caps out at roughly 1.3M publishes/s under heavy
  contention. That is above today's 0.9-1.0M/s demand, but not by much. This is why phase 4 exists.
- An in-order lock-free ring is 20-35× slower when goroutines outnumber Ps: a writer preempted between
  reserving and committing stalls everyone behind it. It is rejected (section 5.4).

### 4.5 The replica's apply loop

A fake master sends `+FULLRESYNC`, an empty DCSNAP, and then 2,000,000 `SET`s in one burst. One DistCache
replica applied them in 2.82 s: **708,726 SET/s, 1.41 µs per SET**, on one goroutine. Profile: read syscalls
32% (macOS-heavy), `processCommand` 18%, re-encoding `raw` 10.6%, `mallocgc` 11%, `time.Now` from
`SetReadDeadline` and `lastIO` 6.6%. About a third of the loop is overhead that phase 2 removes.

### 4.6 What this means for the published numbers

The Linux run has three costs on top of each other, and the published table cannot tell them apart:
1. Serialization on `p.mu` with O(N) work inside it, and its convoy into the shard locks (4.2, 4.4).
2. Small writes per replica: about 0.25 `write(2)` and one goroutine wake-up per SET per replica (4.2).
3. Replica CPU on the same four hardware threads. DistCache's master already uses all four threads at 0
   replicas (889k, about 4.5 thread-µs per SET). A Redis master uses one thread (about 1.1 µs per SET), so
   Redis has idle threads for its replicas, and DistCache has none.

Pure CPU sharing cannot explain 228k: for that, each DistCache replica would have to spend about 6.5
thread-µs per SET, roughly 4× the locally measured apply cost. Costs 1 and 2 dominate. Cost 3 is the
reason section 9 needs phase 2 to reach T1.

## 5. Approaches

### 5.1 A. Shared stream buffer, readers by offset (recommended)

This is like Redis 7.0's shared replication buffer. The ordered stream is held **once**, as a linked list
of fixed-size blocks. The backlog is the last `repl-backlog-size` bytes of that list. Each replica is a
cursor (block pointer, position, offset) with its own writer goroutine that sends straight from the blocks
with `writev`. Under `p.mu` a write only copies its encoded bytes once and publishes the new end offset.
Encoding moves out of `p.mu`.

- Pros: master work per write is O(1) in N (G1); no per-replica copies or channel sends; memory for lagging
  replicas is shared (G5); PSYNC `+CONTINUE` becomes "set the cursor", with no copy and no network I/O
  under `p.mu`; one structure serves replicas, chained replicas, sinks and the backlog. The stream bytes,
  their order and the offsets are unchanged.
- Cons: `p.mu` stays as the single point where order is decided (short, but global, see 4.4); there is new
  code for block lifetime and cursors; output-limit enforcement moves from the append path to a periodic
  check.

### 5.2 B. A plus a lock-free append (combining stack)

Same as A, but the write path does not take `p.mu`. While still holding its shard lock, the writer pushes a
node with its pre-encoded bytes (and its db) onto an atomic stack with one CAS. That CAS is the point that
fixes the order. Whoever wins a `TryLock` on the append lock drains the stack, reverses it, inserts
`SELECT`s from `lastDB`, and appends everything with one copy. The pattern is the same as the shard
combiner that already exists (`storage/combine.go`). The combiner can also publish a whole batch of
same-shard writes in one push.

- Pros: no mutex hand-off on the write path; contention turns into batching.
- Cons: the offset of a write is only known after the drain, so `ackGate` (`aofQueued`), WAIT's target and
  the durability plan's `syncTarget` must count pushed bytes separately from stream offsets; error and
  shutdown paths need a "drain before reading" rule; harder to reason about. It only pays if A's `p.mu`
  still shows up in the profile.

### 5.3 C. Keep per-replica queues, make them cheaper

Encode outside `p.mu`; reuse replica buffers instead of `nil`-ing them (`replication.go:131`); batch sends
with a short coalescing delay; `writev`.

- Pros: smallest change.
- Cons: still N copies and N channel operations per write under `p.mu`, and N × 256 MiB worst-case memory.
  Measured locally, batching alone takes 4 discard replicas from 207k to 313k against a baseline of about
  950k (4.3). It cannot reach T2.

### 5.4 Rejected

- **In-order lock-free ring** (atomic reserve, copy, wait for the predecessor to commit): collapses when
  goroutines outnumber Ps (4.4: 16-28 µs per op).
- **One stream per shard, or per-shard replication links**: changes the stream format and order that
  replicas and Redis tooling expect; MULTI/EXEC and scripts span shards.
- **Replicas tailing the AOF file**: needs the AOF on; the AOF's content differs (no PING/GETACK, rewrites
  reset it); adds disk to the replication path.

### 5.5 Full sync

- **F1, today**: encode into memory, then send. Master memory = encoded dataset per syncing replica, plus
  the stream copied during the sync.
- **F2, streamed with EOF framing (recommended)**: when the replica sent `REPLCONF capa eof` (DistCache
  replicas already do, `replication.go:596`), the master sends `$EOF:<40 random hex chars>\r\n`, then the
  DCSNAP bytes as the encoder produces them, then the 40 characters again, as Redis's diskless sync does.
  The encoder writes into a bounded chunk window (32 MiB). If the socket is slower and the window fills,
  chunks spill to a temp file in `dir`, so the snapshot never waits on the network. That matters because
  `snapMu` is held from `BeginSnapshot` to `EndSnapshot`, which blocks `lockall` writes (EVAL, FLUSHALL,
  `dispatch.go:299-302`) and every other snapshot. The time the barrier is held stays CPU-bound, as today.
  Replicas without `capa eof` keep F1. The replica side changes only to recognize the EOF framing; it still
  buffers the payload before loading (open question 6).
- **F3, Redis 8 `rdb-channel` replication** (the RDB on a second connection, the replica buffers the live
  stream itself): moves buffering off the master entirely, but it is a new protocol on both sides.
  `REPLCONF rdb-channel` is accepted and ignored today (`replication.go:249`). Later, if ever.

### 5.6 The replica's apply loop (needed for T1)

In `streamFromMaster`:
- Count the bytes the reader consumes instead of re-encoding each command (`:767`).
- Set the read deadline from the existing 1 Hz ACK ticker instead of once per command (`:755`). Keep
  `lastIO` as a coarse clock, stored once per read batch (`:766`).
- Compare the command name without allocating (`:768`).
- Publish the offset with one atomic store per batch of commands taken from one read buffer, instead of two
  `p.mu` round trips per command (`:787-788`). When this replica has its own consumers (sub-replicas, sink,
  AOF), forward the master's bytes per batch into its own shared buffer.
- `GETACK` still reports the exact offset that includes itself: the consumed-byte count is exact at that
  point (`:775-781`).
- Use a larger read buffer (256 KiB instead of 64 KiB, `:575`).

## 6. Recommended design

**A + F2 + 5.6, in phases (section 12); B only if the measurements after phase 1 call for it.** Details:

### 6.1 Structure

```go
// streamBlock holds a contiguous piece of the replication stream. Bytes
// [0, used) are immutable once published.
type streamBlock struct {
	start int64                       // stream offset of data[0]
	used  atomic.Int32                // published length
	next  atomic.Pointer[streamBlock] // set before the block's last byte is published
	data  [64 << 10]byte              // noscan for the GC
}

// replStream is the single copy of the ordered effect stream.
type replStream struct {
	// Under propagator.mu:
	tail   *streamBlock
	window []*streamBlock // backlog blocks, oldest first: offset → block by arithmetic
	// Lock-free for readers:
	end     atomic.Int64 // master_repl_offset after the last published byte
	waiters atomic.Int32 // writer goroutines parked on cond
	wakeMu  sync.Mutex
	cond    sync.Cond // on wakeMu
}
```

`propagator.backlog *backlog` and `replicaConn.buf/signal` are replaced. `p.offset` stays the source of truth
under `p.mu` and is mirrored into `end` at publish time. Blocks are reclaimed by the GC: a block stays alive
while the backlog window or any cursor can reach it. No refcounts. 64 KiB blocks at 40 MB/s of stream mean
about 600 allocations per second, all of them pointer-free.

### 6.2 Append (write path)

`propagate` keeps its signature, its call sites (all under shard locks) and the `everActive` early return,
unchanged:

1. After the `everActive` check and before `p.mu`, encode the commands into a scratch buffer from a
   `sync.Pool` (or a per-`Ctx` buffer), without `SELECT`. `MULTI`/`EXEC` wrapping is decided here, because it
   depends only on the unit.
2. Under `p.mu`: if `db != lastDB`, append the `SELECT` bytes first (pre-encoded for small dbs); then
   `feedLocked(body)`.
3. `feedLocked`: `offset += len`; AOF as today (`writeAOF`, `aofQueued`, the `ioMu` rules unchanged); rewrite
   buffer as today; **if replicas or a backlog exist, copy once** into `tail`, chaining new blocks; store
   `used`, then `end`; trim `window` to `repl-backlog-size` (whole blocks).
4. After unlocking `p.mu`: `if waiters.Load() > 0 { wakeMu.Lock(); cond.Broadcast(); wakeMu.Unlock() }`. This
   costs one atomic load when no writer is parked. A parked writer increments `waiters` under `wakeMu` and
   re-checks `end` before `Wait`. The atomics are sequentially consistent, so either the writer sees the new
   `end` or the appender sees the waiter: no lost wake-up.

The order is still decided under `p.mu`, inside the shard locks, as today, so per-key order, MULTI/EXEC and
script atomicity (one unit = one contiguous append), the `SELECT` placement and every offset are unchanged.
The stream bytes are exactly what `propagate` writes today.

### 6.3 Replica writer goroutine

It replaces `sender`, one per replica (and per sink):
- Loop: `e := end.Load()`. If `cursor == e`, park. Otherwise build `net.Buffers` from the cursor's block
  slices up to `e` (at most 1 MiB or 64 slices), write them with `writev` under `c.writeMu`, and advance the
  cursor.
- **Coalescing window**: when it wakes with less than 16 KiB pending and its previous write was less than
  50 µs ago, it waits once for up to 50 µs before writing. Under load this cuts syscalls 16-25× (4.3). At low
  load the replica is written at once, as today. It adds at most 50 µs of replication lag, and only under
  load. That is well under WAIT's 5 ms poll (`replication.go:449`). No new config (open question 3).
- `repl-disable-tcp-nodelay yes` (accepted and ignored today) becomes `SetNoDelay(false)` on replica sockets,
  as in Redis.
- States `wait_bgsave` → `send_bulk` → `online` stay. The cursor is created at the snapshot cut, and the
  writer starts streaming only after the bulk payload has been sent.

### 6.4 PSYNC, backlog, offsets

- `+CONTINUE`: under `p.mu`, check `replid`/`replid2`/`second_repl_offset` and the offset range against
  `window` as today (`replication.go:310-311`). Set the cursor to the block holding `off`, then **release
  `p.mu` before any network I/O**. The writer goroutine sends `+CONTINUE <id>\r\n` and then the stream. No
  `backlog.from` copy.
- `+FULLRESYNC <id> <off>`: the cut (all shards locked, inside `BeginSnapshot`) records `startOff = p.offset`
  and creates the cursor at that offset, as `replication.go:338-348` does today with `p.replicas[rc]`.
- INFO keeps Redis's field set and meanings: `master_repl_offset = p.offset`; `repl_backlog_active`;
  `repl_backlog_size` = configured; `repl_backlog_first_byte_offset` = start of the oldest window block + 1
  (1-based, as today); `repl_backlog_histlen` = bytes available for PSYNC. As in Redis 7, a lagging replica
  can keep older blocks reachable, but they leave the window, so PSYNC history stays limited to the backlog.
  New Redis 7 fields in INFO memory: `mem_total_replication_buffers` (= `end` − oldest byte reachable by the
  window or any cursor) and `mem_clients_slaves`.
- **`repl-backlog-ttl`** (new real parameter, Redis default 3600 s): in the 1 Hz replication cron, if the node
  is a master, no replicas and no sinks are attached, and the backlog has been idle that long, then do as
  Redis does: `changeReplID`, clear `replid2`, drop the stream (`tail`, `window`). If the AOF is off and no
  rewrite is running, also set **`everActive = false`** under `p.mu`. Setting it back to true works exactly as
  it does today (under `p.mu`, inside a snapshot cut, `propagate.go:62-68`), so a write either lands in the
  new snapshot or sees the flag. Setting it to false is safe because a writer that read `true` takes `p.mu`
  and finds `!p.active()` (`propagate.go:105`). This meets G3. The default 3600 s keeps Redis behaviour;
  open question 2 asks whether to shorten it.

### 6.5 Output-buffer limits (G5)

- Enforce `client-output-buffer-limit replica <hard> <soft> <seconds>` (default `256mb 64mb 60`, the string
  already returned at `config.go:595`). A replica's usage is `end − cursor.offset`, the bytes it still needs
  that the master holds. This is the same quantity Redis 7 accounts for.
- The check runs in a 100 ms ticker that runs only while replicas exist: hard limit → close; soft limit →
  close once it has been exceeded for `seconds`. Between ticks the overshoot is at most the stream rate ×
  100 ms (about 4 MB at 40 MB/s); this is documented. The 256 MiB constant at `replication.go:97` goes away.
- During a full sync the cursor is pinned at `startOff`, so a large dataset synced while writes are heavy
  can hit the hard limit and loop through full syncs. That is the same behaviour and the same remedy as
  Redis: raise the limit.
- Worst-case master memory for replication: `max(repl-backlog-size, hard limit) + 1 block`, **independent of
  the number of replicas**. Today it is the backlog + N × 256 MiB, plus N in-memory snapshots during full
  syncs. With F2, a full sync adds at most the 32 MiB window per syncing replica (the spill file is on disk).

### 6.6 WAIT, WAITAOF, REPLCONF ACK

- WAIT: `target = p.offset` read under `p.mu`; `REPLCONF GETACK *` is appended once to the shared stream
  (today: backlog + N copies, `replication.go:416-423`), so the bytes and offsets are the same. ACK
  handling is unchanged (`replication.go:250-256`, `:399-403`). Sinks stay excluded (sink design §4).
  Replacing the 5 ms poll with the blocking machinery is part of durability phase 5 (§6.3 there), not this
  design.
- WAITAOF: no change here. The FACK plan in the durability design (§6.3) is about the counters the master
  keeps per replica, which the cursor struct can hold.
- Replication PING (`replication.go:219-233`): one append to the shared stream, not N copies.

### 6.7 Chained replication and the sink

- On a replica, `feedRaw` appends the master's bytes, unchanged, to its own shared buffer when it has
  consumers (5.6 batches this per read buffer). Sub-replicas and sinks read from it with cursors as above.
- The sink (an approved design) is a replica with `capa sink`: it gets a cursor and a writer goroutine, the
  same limits, and stays out of `connected_slaves`, `ROLE` and WAIT. With F2 the sink design's caveat that the
  full-sync snapshot "is held in master memory" no longer applies. Attaching to a replica is still the
  documented default, to keep the sink's full syncs off the master's CPUs. A newly enforced soft limit could
  drop a sink that stalls for more than 60 s with more than 64 MiB of lag; open question 5.

### 6.8 Composition with the AOF and the durability plan

- Phase 1 leaves the AOF buffer, `aofQueued`/`aofWritten`, `ackGate`, `writeBatch`, `ioMu` and the
  `always` inline path exactly as they are. The only change on the AOF-on path is that encoding moves out of
  `p.mu`, which shortens it. That needs the durability kill tests again (section 11).
- Lock order is unchanged: `ioMu` → `p.mu` → (`wakeMu` after `p.mu` is released). Writer goroutines take
  only `wakeMu` and `c.writeMu`, never `p.mu` or `ioMu` on the send path.
- Durability group commit (durability §6.1 A) wants `propagate` to return "the stream offset of its last
  byte" as the client's `syncTarget`. That is the shared stream's offset space; the committer can later
  become one more cursor (open question 7). Phase 3 of the durability plan does not depend on this design,
  and this design does not depend on it.
- Encryption at rest: F2's spill file holds dataset bytes and must not be plaintext on disk when encryption
  is on. It is sealed with the at-rest key, as `sink.dcs` is planned to be. Until encryption lands, spill
  files are plaintext like every other file; the docs say so (open question 4).

### 6.9 Approach B gate

Do B only if, after phases 1 and 2, the T2 run with 4 discard replicas shows < 90% of 0 replicas **and**
the mutex profile puts more than 10% of the write path's wait time on `p.mu`. B also covers AOF-on
throughput, so durability phase 3 could share it.

## 7. Redis compatibility checklist

| Behaviour | Rule | How this design keeps it |
|---|---|---|
| Stream content | Same commands, `SELECT` placement, MULTI/EXEC wrapping, PING, GETACK | Encoding code unchanged; only where it runs changes. `lastDB` logic stays under `p.mu` |
| Stream order | Per-key order = execution order; MULTI/EXEC and scripts contiguous | Order still decided under `p.mu` inside shard locks; one unit = one append |
| Offsets | `master_repl_offset`, PSYNC offsets, `+FULLRESYNC <id> <off>` | `p.offset` unchanged; `end` mirrors it |
| PSYNC | replid/replid2/`second_repl_offset` rules, backlog range | Same checks against `window`; TTL expiry rotates the replid like Redis |
| INFO replication | Field set and meanings | Unchanged fields; histlen bounded by the window |
| WAIT / REPLCONF ACK / GETACK | Counted by acked offsets; GETACK propagated | Unchanged; GETACK appended once |
| Output limits | `client-output-buffer-limit replica 256mb 64mb 60` | Now enforced (was ignored) |
| Full sync framing | `$<len>` or `$EOF:<mark>` with `capa eof` | Both; EOF only for `capa eof` replicas. Payload stays DCSNAP |
| Config | `repl-backlog-ttl`, `repl-disable-tcp-nodelay` | Become real, with Redis defaults |

## 8. Memory bounds (summary)

| Item | Today | Proposed |
|---|---|---|
| Per write, per replica | one copy in `rc.buf` (+ growth after every drain) | none |
| Lagging replicas | N × up to 256 MiB | one shared range, ≤ hard limit (default 256 MiB) total |
| Backlog | `repl-backlog-size` ring, kept forever | window of blocks, freed after `repl-backlog-ttl` without replicas |
| Full sync, master | encoded dataset in RAM per syncing replica + stream copy | ≤ 32 MiB window per sync + spill file on disk; stream range shared |
| Full sync, replica | payload in RAM | unchanged (open question 6) |

## 9. Expected gain, with reasoning

**Master side (T2).** Today the serialized work per write grows by one copy, one mutex and one channel send
per replica, and each replica costs about 0.25 syscalls and wake-ups per SET (4.2, 4.4). With A the
serialized work is one copy with no allocation, the same for any N, and the writers make 0.01-0.03
`writev` per SET per replica (4.3). The local "detached + encode outside" path, which is what the master
does under A apart from the writers, ran at 83-88% of the 0-replica fast path in the same sessions (4.3). Expected on the Linux host: the master with 4 discard replicas at **85-95%** of its
0-replica rate (T2 asks ≥ 90%), against about 27% today. B, if needed, closes the rest.

**Published setup (T1), shared CPUs.** Once the contention is gone, the master's number is set by CPU:
T ≈ 4 threads / (c_m + N × c_r). Here c_m is the master's CPU per SET (889k on 4 threads → about 4.5
thread-µs, assuming the master is CPU-bound there, which the Redis Cluster run on the same CPUs reaching
1.3-1.5M suggests), and c_r is one replica's apply cost per SET on an i7 hyperthread. c_r on the host is not
measured. The local value is 1.41 µs on an M1 core; on the i7-4790 it is estimated at 2-3 µs. With A's
fan-out cost close to 0:

| c_r (thread-µs per SET) | 2 replicas | 4 replicas | Meaning |
|---:|---:|---:|---|
| 2.5 | 421k | 276k | Phase 1 only, estimated replica cost today |
| 1.25 | 571k | 444k | Phases 1 + 2 (5.6 halves the apply loop, T5) |
| 0.75 | 667k | 533k | What 2-replica parity needs |

So the expectation is:
- Phase 1 alone: about **1.8-2×** today (228k → 400-450k at 2 replicas, 135k → 250-280k at 4).
- Phases 1 + 2: **4-replica P16 above Redis** (about 440k vs 421k); **2-replica P16 about 15% short** (about
  570k vs 666k).
- Phase 2 must reach about 0.75 µs per replica SET on the host for 2-replica parity in this setup, or c_m
  must fall. Phase 0 measures c_m and c_r on the host before anything is built, so this table can be
  replaced with measured values.
- P1 rows: per-write syscalls and wake-ups per replica dominate there, and the coalescing window removes most
  of them. Parity (114k / 107k) is expected after phase 1, because at P1 rates CPU is not saturated.
- p99 (T3): today's 20-31 ms p99 comes from the `p.mu` convoy; without the convoy, p99 should fall back
  towards the 0-replica 4.3 ms.

These are estimates from local probes and a model; the only results that count are the host measurements
in section 10, reported as measured.

## 10. Measurement plan (Linux test host, 192.168.0.50)

Run only when the host is free. Same image, Go and Redis versions as the published run.

**Phase 0: baseline and model inputs (before any code).**
- `SETUPS=replicas scripts/bench-cluster.sh` with `REPS=3` on master: reproduces the table (0/2/4 replicas
  as 1/3/5 nodes). Add **1 replica** (nodes 1/2/3/5); the node list is `for n in 1 3 5` at `scripts/bench-cluster.sh:182`.
- c_r: a replica catch-up probe on the host, the 4.5 method run as a `distcache-bench` mode (`--replica-apply`,
  stdlib) against both servers. This gives each server's apply rate on one pinned hyperthread.
- c_m: run the master at 0 replicas pinned to 1, 2 and 4 threads and fit throughput against threads
  (no `perf` needed).

**New bench variant "fan-out only" (T2):** add `distcache-bench --null-replica N` (connects, `PSYNC ? -1`,
discards, sends `REPLCONF ACK` every second; works against Redis too). The master is pinned to
`SERVER_CPUS`, and the null replicas run on `CLIENT_CPUS` next to `redis-benchmark` (they use almost no CPU).
New env `REPLICA_MODE=real|null` in `bench-cluster.sh`, default `real` so the published setup is unchanged.

**Matrix per phase** (variants alternate, 3 rounds, medians, p50/p99 from `redis-benchmark --csv`):

| Axis | Values |
|---|---|
| Replicas | 0, 1, 2, 4 |
| Replica mode | real (published setup), null (fan-out only) |
| Load | `-c 50 -P 16`, `-c 50 -P 1`; `-t set -r 100000 -d 3` (as published) |
| AOF | off (published); `everysec` on the master for 0 and 2 replicas (composition check) |
| Servers | DistCache master (before), DistCache branch (after), Redis 8.4.8 |

Plus `scripts/bench-compare.sh old=master new=<branch> redis` with `REPS=5` for T4 (single node, its usual
command matrix), and `make microbench` against `bench/results/microbench-baseline.txt`.

**Pass / fail:**

| Id | Check | Pass |
|---|---|---|
| T1 | real replicas, P16 and P1, 2 and 4 replicas | DistCache median ≥ Redis median of the same session |
| T2 | null replicas, P16, 4 replicas | ≥ 90% of DistCache 0-replica P16, same session |
| T3 | real replicas, P16 p99, 2 and 4 replicas | ≤ 1.5× DistCache 0-replica p99, same session |
| T4 | bench-compare, 0 replicas, AOF off and `everysec` | new/old ≥ 0.97 at every point (median of 5); microbench allocs/op unchanged, ns/op within 5% |
| T5 | replica apply probe | ≥ 2× master's rate, same host |
| T6 | catch-up after burst | ≤ Redis + 2 ms (published: 7 vs 6 ms, 13 vs 12 ms) |
| T7 | memory: 4 real replicas, one paused with `SIGSTOP` | master RSS growth ≤ hard limit + 10%; paused replica dropped at the hard limit or after 60 s over soft; others unaffected |

Differences under about 5% (bench-compare) or 10% (bench-cluster, noisier) are noise, as the existing reports
say. If T1 at 2 replicas fails after phase 2 while T2 passes, report it as measured, with c_m and c_r, rather
than tuning the benchmark.

## 11. Test plan

**Unit** (`src/internal/server`, new `replstream_test.go`; package-internal where needed):
- Append across block boundaries; `end` and `used` publish order (run with `-race`); window trimming at
  exactly `repl-backlog-size`; offset → block lookup at the first, last and boundary bytes; a cursor on a
  trimmed block keeps its bytes readable.
- `SELECT` placement equal to today's for a scripted sequence of dbs, wraps and single commands. This is a
  golden test against the current encoder output, captured before the change.
- Wake protocol: no lost wake-up (park and append raced 10⁶ times); no wake-up taken when there are no
  waiters (counter).
- Limits: hard and soft (fake clock), cleared soft timer, limit during `wait_bgsave`.
- TTL: `everActive` cleared only with no replicas, AOF off and no rewrite; replid rotated; a later attach
  works.
- EOF framing: mark generation, mark split across reads on the replica side, a payload that contains the
  mark's prefix.

**Integration** (`src/internal/server`, in-process over TCP):
- The existing `TestPropagation_FirstReplicaUnderWritesLosesNothing` and
  `TestPropagation_EnablingAOFUnderWritesLosesNothing` (`propagation_activation_test.go:69,96`),
  `TestReplicationHandshake_*` (`persistence_cmd_test.go:152-198`), `TestReplication_ReplicaAOFKeepsFullSyncData`
  (`replica_aof_test.go:30`) and `TestAOF_ReplyAfterKernelWrite` (`aof_ack_test.go:22`): unchanged, must pass.
- **Byte-identical stream**: a raw PSYNC client records the stream while a fixed workload runs (all
  families, MULTI/EXEC, EVAL, FUNCTION, expiry, SELECT changes, SWAPDB, FLUSHALL). It is compared with the
  recording from master `51cc533` (golden file) and, for the commands both support, with Redis 8.4 through
  `testutil.StartRedis` (`SELECT`/order structure).
- Concurrent writers on overlapping keys with 0/1/4 replicas, then `DEBUG DIGEST`-style comparison (or a
  full `SCAN` + `DUMP` comparison) of master and replicas.
- PSYNC: `+CONTINUE` at the first byte of the window, inside, at `end`, one byte before the window (→ full
  sync), with `replid2` after promotion. A partial resync while 50 writers run must not stall them (p99 bound).
- WAIT with 0/1/4 replicas, timeout 0, sinks excluded; GETACK offsets exact.
- Slow replica (a reader that stops): dropped at the hard limit; fast replicas keep streaming; master memory
  stays bounded (`mem_total_replication_buffers`).
- Full sync with F2: EOF-framed to a `capa eof` replica, length-framed to a plain SYNC client
  (`TestReplicationHandshake_Sync*`); spill path forced with a tiny window; EVAL during a slow sync is not
  blocked longer than the snapshot encode.

**Functional** (`src/test/functional/replication_test.go`): the existing four scenarios, plus: 4 replicas
following a mixed workload; a replica detached and re-attached within the backlog (partial) and after it
(full); a master idle past a shortened `repl-backlog-ttl` (then `everActive` is false; checked through a
test hook) and a replica attaching again.

**E2E** (`src/test/e2e/replication_test.go`, real processes): existing `TestReplicationPropagates`,
`TestPartialResyncAfterReplicaRestart`, `TestChainedReplica`; new: 4 replicas under go-redis pipelined load
with `kill -9` of one replica and of the master's slowest reader; `kill -STOP` a replica until the limit
drops it, then `kill -CONT` and resync; AOF `everysec` master with 2 replicas plus the crash-ack test
(`crash_ack_test.go`) to check that AckGate is untouched.

**Load** (`src/test/load`, `//go:build load`): a new `replicas` scenario: N in-process or external replicas,
pipelined writers for `LOAD_DURATION`; invariants: every replica's offset reaches the master's, digests match,
no errors, master memory below the bound. Run under `-race` once per phase locally.

**Benchmarks**: `BenchmarkPropagateReplicas/{0,1,2,4,8}` (parallel `propagate` with null cursors) is added
to `bench_test.go` and the microbench baseline, so the O(1)-in-N property is guarded in CI.

## 12. Phases

| Phase | Content | Gate |
|---|---|---|
| 0 | Host baseline, 1-replica row, c_m and c_r (section 10), `--null-replica` and `--replica-apply` modes | Numbers recorded in `docs/benchmarks.md` |
| 1 | Shared stream (6.1-6.4), writers with `writev` and coalescing, encode out of `p.mu`, PSYNC without copy, output limits, `repl-backlog-ttl` | T2, T3, T4, T6, T7; stream golden test |
| 2 | Replica apply loop (5.6) | T5; T1 at 4 replicas |
| 3 | F2 streaming full sync with EOF framing and spill | Full-sync memory bound; EVAL-during-sync test |
| 4 | Only if 6.9's gate trips: B (combining append), combiner-level batch publish | T2 |

Each phase ships on its own, and only measured results go into README or posts.

## 13. Risks

- **Ordering bugs** are silent data divergence. Mitigation: the byte-identical stream golden test, digest
  comparisons under concurrent writes, and no change to where `propagate` is called.
- **Block lifetime by GC**: a forgotten cursor (a closed replica that is still referenced) pins memory.
  Mitigation: cursors are cleared on close; `mem_total_replication_buffers` is computed from live cursors,
  and a test checks it returns to the window size after replicas leave.
- **Coalescing latency** could hurt WAIT-heavy workloads. Bounded at 50 µs and only taken when the previous
  write was recent. Measured in T3 and in a WAIT latency check (WAIT 1 0 after each SET, P1).
- **Encoding outside `p.mu`** uses a pooled buffer whose bytes are copied under `p.mu` before the buffer is
  returned to the pool. Getting that wrong is a use-after-reuse. The race detector covers it, and so does a
  test that poisons returned buffers.
- **Soft limit newly enforced**: deployments that relied on the limit being ignored (large full syncs under
  heavy writes) may now see replicas dropped. Release note; Redis-default values.
- **EOF framing** must never be sent to a replica that did not send `capa eof`; a bug there breaks every
  older replica. Covered by the SYNC tests.
- **Spill files** put dataset bytes on disk. Encryption-at-rest interaction (6.8); spill files are removed
  on every exit path, and leftovers are deleted at startup.
- **T1 at 2 replicas may stay short** after phases 1 and 2 on shared CPUs (section 9). The outcome is
  reported as measured.
- **Interleaving with durability phase 3 and encryption** in `propagate.go`: whichever lands second must
  rebase. The lock order (`ioMu` → `p.mu`) and `aofQueued` semantics are fixed points both designs keep.

## 14. Open questions

1. **Approach**: A now, B only behind the 6.9 gate? *Recommendation: yes.* A has the best ratio of gain to
   risk; B changes the meaning of offsets on the write path and should only be done if the measurements
   call for it.
2. **`repl-backlog-ttl` default**: keep Redis's 3600 s (the path stays serialized for up to an hour after the
   last replica leaves), or default lower? *Recommendation: keep 3600 s for compatibility.* After phase 1 the
   serialized path is cheap (4.3), so an hour of it costs little; document the knob.
3. **Coalescing window**: fixed 50 µs with no config, or a config? *Recommendation: fixed, no new config.*
   Redis has no such knob; `repl-disable-tcp-nodelay` stays the user-facing control, with Redis meaning.
4. **Full-sync spill file before encryption at rest lands**: allow plaintext spill (like today's dump and AOF
   files), or block the encoder instead of spilling? *Recommendation: allow spill, sealed once encryption
   lands; when encryption is on and the key is unavailable, block instead of spilling.*
5. **Sinks and the soft limit**: apply `client-output-buffer-limit replica` to sinks as well?
   *Recommendation: yes, same class.* A sink stalled for 60 s with 64 MiB of lag resyncs, which the sink
   design already handles; update its docs.
6. **Replica side of full sync**: keep buffering the payload in memory before loading (today), or stream it to
   a temp file? *Recommendation: keep it for now.* It preserves "the replica serves old data until the load",
   and the master side is the bottleneck this design targets.
7. **Unify the AOF with the shared stream** later (the AOF committer as a cursor, one copy instead of two)?
   It needs PING/GETACK kept out of the AOF. *Recommendation: not in this design.* Revisit after durability
   phase 3, using the same offset space.
8. **Parallel apply on replicas** (per-shard apply workers that keep per-key order): the largest further lever
   for shared-CPU setups, but a big change. *Recommendation: out of scope; reconsider if T1 at 2 replicas still
   fails after phase 2.*
9. **Acceptance environment**: is T1 on shared CPUs the binding gate, with T2 (master alone) as a diagnostic,
   or should T2 be binding as closer to real deployments (replicas on other hosts)? *Recommendation: both
   binding as written. If T1 at 2 replicas misses after phase 2 while T2 passes, decide then with numbers.*
10. **Concurrent full syncs**: share one snapshot among replicas that ask within a short window (Redis's
    `repl-diskless-sync-delay`, default 5 s)? *Recommendation: not now.* A 5 s delay hurts tests and
    restarts; revisit if fleets of replicas resync together.
