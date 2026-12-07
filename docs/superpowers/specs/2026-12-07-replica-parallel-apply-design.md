# Replica apply pipeline and parallel apply: design

Status: approved 2026-12-07 (the user chose the recommended approach and default). Amends
[2026-12-04-replica-fanout-design.md](2026-12-04-replica-fanout-design.md): it answers open question 8 and
adds two tasks before the phase 2+4 gate.

## Why

After phases 2 and 4 a replica applies about 731k `SET`/s on the Linux host, 1.6 times the phase 1 rate. The
target is 2 times, and Redis manages 1.2 to 1.5 M. The probe pins the replica to one CPU. One goroutine
reads, parses and applies every command, so a replica uses one core however many it has. Parsing plus the
garbage collection it causes is about a third of that core. Key lookup and store are most of the rest, and
Redis pays for those too. A replica that falls behind its master shows up as slow catch-up (T1, T3) and
stale reads.

## Goals

- Faster apply on replicas with two or more CPUs, without changing the replication stream, offsets, `WAIT`,
  `GETACK`, partial resync, sub-replica and AOF forwarding, or crash safety.
- Default behaviour stays Redis-compatible: commands are applied in exactly the master's order.
- Opt-in parallel apply for deployments that accept a narrower ordering guarantee.

Non-goals: making a one-CPU replica faster (Task 4b took what was cheap there); parallel apply by default.

## Approaches

- **A. Per-shard workers.** Single-key writes go to the worker that owns the key's shard; everything else
  runs alone between drained workers. It scales with CPUs, but only keeps per-key order.
- **B. Two-stage pipeline.** One goroutine reads and parses, one applies in strict order. Expected about
  1.3 to 1.4 times on 2 or more CPUs; fully compatible; stops scaling at 2 CPUs.
- **C. B, then A on top behind a setting (chosen).** B helps every replica. A adds scaling where it is
  enabled. Rejected alternatives: A alone (gives up strict order to get any gain), and running whole
  commands concurrently without shard ownership (breaks per-key order).

## Design

### Stage 1: pipeline (B)

`streamFromMaster` splits into a reader and an applier, connected by a bounded channel of batches.

- **Reader.** Runs `ReadCommand` and fills a batch. A batch is a reusable struct with:
  - the commands' args;
  - the consumed-byte mark after each command;
  - a GETACK flag;
  - the re-encoded bytes when forwarding.

  Batch boundaries are the same as now: the read buffer is empty, `replReadBufSize` bytes have been consumed,
  or a GETACK arrived (GETACK ends its batch). On a read error the reader sends a final batch carrying the
  error, after every command it has already parsed. Batches come from a small free list, so steady state
  does not allocate. At most 4 batches (about 1 MiB of input) are in flight; then the reader blocks.
- **Applier.** Does what the loop does today: `applyMu` per batch, `processCommand` per command, PING and
  REPLCONF counted but not run, and SELECT tracked. It then calls `publish` (`feedApplied`, `masterOffset`)
  and answers GETACK after its batch is published. An error batch publishes what was applied, then returns
  the error.
- **Read deadline.** The `linkReader` counter keeps its meaning. A reader blocked on a full channel is not
  inside a `Read`, so the count is even and the ACK goroutine re-arms the deadline. A reader waiting in
  `Read` on a silent master still times out.
- **Shutdown.** When `stop` closes, or the applier returns, the reader is told to stop (the conn is closed
  by the caller as now). No goroutine outlives `streamFromMaster`.
- The `forward` and `rawBuf` handling moves to the reader, which already has the bytes. It is decided per
  batch as now (`p.everActive`).

### Stage 2: workers (A), opt-in

A new config `replica-apply-workers`:
- integer 1 to 64, default 1;
- live through CONFIG SET, read at each batch start;
- 1 means stage 1 only, with strict order.

With N > 1, the applier dispatches each command of a batch:

- **Dispatched to a worker:** a command with the `write` flag and exactly one key, whose spec is fixed
  (first == last, no `KeysFunc`) or whose keys all fall in one shard. It must not be `lockall`, `global`,
  `txctl`, `noscript`-sensitive or blocking. It goes to worker `shard % N` through that worker's FIFO, so
  commands on one shard keep their order.
- **Everything else is a barrier:** the applier waits until every worker is idle, then runs the command
  itself. That covers SELECT, MULTI/EXEC and the commands queued between them, EVAL and FUNCTION,
  FLUSHALL and FLUSHDB, SWAPDB, multi-shard commands, keyless commands, PING and REPLCONF, and unknown
  commands.
- **Per-worker client.** Each worker has its own master `Client`, with `isMaster` set and the same fields as
  `mc`. The applier sets every worker client's db when a SELECT runs as a barrier.
- **Batch end.** The applier waits for all workers to go idle before `publish`. So offsets, GETACK, `WAIT`,
  forwarding and snapshot cuts (`applyMu`) see only fully applied batches, exactly as in stage 1.
- **Ordering guarantee with N > 1.** Per key (per shard), order is the master's. Across shards, within one
  batch (at most 256 KiB of stream), a client reading the replica may see a later write before an earlier
  one. At every batch boundary the replica's data equals the master's at that offset. The docs say this in
  the replication guide and in the config's help text.
- **Errors on a worker.** A command that fails on the replica (the reply is discarded) is handled as today.
  A panic in a worker is recovered and returned to the applier, which ends the link the way `syncOnce`
  recovers panics now.

## Tests

- **Stage 1:**
  - every existing replication, PSYNC, WAIT, GETACK and crash test passes unchanged;
  - `replstream_golden_test.go` is unchanged;
  - new: a reader error after K parsed commands publishes exactly those K;
  - new: a stalled applier (CLIENT PAUSE WRITE on the replica for longer than the link timeout) keeps the
    link up;
  - new: a silent master still times out;
  - no goroutine leaks after the link drops (goroutine count back to baseline).
- **Stage 2:**
  - with N=4, a stream of interleaved writes to many keys in db 0 and db 3, with MULTI blocks, SELECT,
    FLUSHDB and MSET mixed in, leaves the replica's dataset byte-equal to the master's (DEBUG DIGEST or a
    full scan) at the end;
  - per-key order holds: INCR and APPEND sequences on the same keys give the master's exact values;
  - GETACK and `WAIT` report offsets only of fully applied batches;
  - CONFIG SET of `replica-apply-workers` under load switches safely;
  - `-race` passes on all of these.
- **Benchmarks:**
  - `BenchmarkApplySet` single-CPU must not regress by more than 5% (stage 1 adds a channel hop per batch,
    not per command);
  - a new `BenchmarkApplySetWorkers/{1,2,4}`.

## Measurement (in the Task 6 gate)

- **Apply probe, phase 1 against new:**
  - with `APPLY_CPU=0` (one CPU, as now);
  - with `APPLY_CPU=0,1,4,5` and workers 1;
  - with `APPLY_CPU=0,1,4,5` and workers 4.
  - T5 (at least 2 times phase 1) is judged on the 4-CPU runs, against phase 1 on the same 4 CPUs.
- **T1 and T3 catch-up:** with workers 1 (the published default) and with workers 4, reported as measured.
