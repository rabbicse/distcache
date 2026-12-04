# Durability: design

**DRAFT.** Date: 2026-12-04. Status: research and proposal, not approved. Nothing here is implemented
except a throwaway group-commit prototype (commit 5b53ce0, `PROTOTYPE - not for merge`, on the research branch),
measured in section 4. Scope: the root module (stdlib only). Raw numbers and commands:
[2026-12-04-durability-measurements.md](2026-12-04-durability-measurements.md).

Builds on section 11 of the
[roadmap](2026-11-04-distcache-roadmap-and-test-harness-design.md) and assumes the approved
[encryption-at-rest design](2026-12-04-encryption-at-rest-design.md) (on the `encryption-at-rest` branch)
lands first: that design already owns automatic AOF rewrite, a real `aof-load-truncated`, truncation after
short writes, and the `aofIOMu` writer split. This spec does not repeat them; it says where they meet.

## 1. Intent

A write that DistCache acknowledges under `appendonly yes` + `appendfsync always` must survive a process
crash and a power loss, at a cost close to Redis's. Under `everysec` it must survive a process crash and
lose at most about one second on power loss. `WAITAOF` must mean what it means in Redis 8.4. All of this
must be shown by tests that kill the server, not argued.

## 2. Goals and non-goals

Goals:
- Group commit: one fsync covers every write that arrived while the previous fsync ran; no fsync under
  `p.mu` or shard locks.
- `appendfsync always`: an acknowledged write is on disk. Throughput scales with clients, like Redis.
- `appendfsync everysec` and `no`: an acknowledged write is at least in the kernel (survives `kill -9`).
- `WAITAOF numlocal numreplicas timeout`: Redis 8.4 semantics, reply shape and errors (section 6.3).
- Fsync failure handling that never acknowledges a write whose fsync failed, and never silently clears.
- Startup and file-handling fixes found in this research (section 5).
- A zero-loss kill test that checks every acknowledged write, for each fsync mode, plain and pipelined
  and in MULTI, and a power-loss simulation.
- Durability stays optional per deployment (user decision, 2026-12-04). A deployment that turns it off
  (`appendonly no`, and `save ""` for no snapshots either) must run exactly as fast as before: every
  phase is gated on `scripts/bench-compare.sh` new/old >= 0.97 at every point with `appendonly no`,
  and the code it adds sits behind the AOF-on checks so the off path runs none of it. The shipped
  deployment files (Compose, Kubernetes, `distcache.conf`) show the choice as one commented setting
  with the measured cost of each level.

Non-goals:
- Redis AOF/RDB file compatibility (the DCSNAP preamble already rules it out).
- Multi-part AOF in this project (section 6.4 explains; revisit later).
- Synchronous replication or quorum writes beyond what `WAIT`/`WAITAOF` give.
- Windows (deferred project-wide).

## 3. How it works today (code read at 936b4f8)

Write path, for a plain write command:

1. `serveClient` reads a command and calls `processCommand`
   ([client.go:226](../../../src/internal/server/client.go)).
2. `call` takes the shard write locks, then `runHandler` runs the handler, which records what to
   propagate in `ctx.unit` ([dispatch.go:253](../../../src/internal/server/dispatch.go), `runHandler` at
   :453).
3. Still holding the shard locks, `call` runs `flushUnit` ([dispatch.go:360, :392, :561](../../../src/internal/server/dispatch.go)),
   which calls `propagator.propagate` ([propagate.go:75](../../../src/internal/server/propagate.go)).
   MULTI/EXEC propagates at [cmd_tx.go:122](../../../src/internal/server/cmd_tx.go); FUNCTION and PUBLISH
   paths call `propagate` directly (scripting.go:1107-1232, pubsub.go:301-306); expiry DELs at
   dispatch.go:574 and expire.go:145.
4. `propagate` takes `p.mu` (one global mutex), encodes RESP with SELECT/MULTI/EXEC, and `feedLocked`
   (:124) advances `p.offset` (master_repl_offset) and feeds the AOF, the rewrite buffer and the backlog
   plus replicas.
5. `writeAOF` (:167):
   - `always`: flush any buffered bytes, then `Write` and `Sync` **inline, under `p.mu`, while the caller
     still holds its shard locks** (:168-178). Every write command pays one fsync, and every other writer
     waits behind it on `p.mu`. An fsync error is recorded (MISCONF for later writes) but the current write
     is still acknowledged.
   - `everysec` / `no`: append to `p.aofBuf` and signal the `aofWriter` goroutine (:180-184).
6. `aofWriter` (:208) writes the buffer under `p.mu` as soon as it is signalled, and once a second, for
   `everysec`, calls `Sync` outside `p.mu` (:219-233). The `appendfsync` value is read as a plain string
   (`cfg.AppendFsync`) while `CONFIG SET` writes it under `cfg.mu` (config.go:490): a data race by inspection (not yet shown
   under `-race`).
7. Back in `call`, locks are released; `serveClient` flushes the reply when the input buffer is empty
   (client.go:239). Under `everysec`/`no` the reply can reach the client **before** `aofWriter` has written
   the bytes, so `kill -9` can lose acknowledged writes (Redis writes before replying; section 4.3).

Other parts:
- `WAITAOF` ([cmd_server.go:1372](../../../src/internal/server/cmd_server.go)): if the AOF is on, flushes
  and fsyncs right away (ignoring the fsync error), then returns `[1, WAIT result]`. It never blocks for the
  local part, uses the global offset instead of the client's last write, counts replicas by their applied
  offset (`REPLCONF ACK`, replication.go:408-440, :714-725), not their fsynced offset, and runs on replicas.
- Rewrite (`rewriteAOF`, propagate.go:291): snapshot preamble to a temp file, drain `p.rewrite` in steps,
  then **under `p.mu`** write the last chunk and `f.Sync()` the whole temp file (:323-331) before the swap.
  That fsync flushes the entire preamble while every writer waits. Rename then `syncDir` (:393-396).
- Snapshot (`saveSync`, persistence.go:105): temp file, `Sync`, rename, `syncDir`. Correct.
- New AOF (`openAOF`, propagate.go:146): `O_CREATE` with no directory fsync.
- Load (`loadAOF`, propagate.go:422): DCSNAP preamble, RESP replay, torn tail cut, open MULTI dropped,
  file truncated to the last good command. `aof-load-truncated` is ignored (always "yes"). A zero-filled
  tail is "bad AOF format" and stops startup.
- Startup (`loadData`, persistence.go:21): with `appendonly yes` and no AOF file it loads the snapshot,
  then `openAOF` starts an empty AOF. The snapshot's keys are visible but are not in the AOF, so the **next
  restart silently drops them** (reproduced, section 4.4). Redis 8.4.8 does not load the RDB in this case
  at all.
- `propagator.cron()` is an empty stub (propagate.go:238); there is no automatic rewrite.
- Crash test: `TestCrashRecoveryEverysec` (src/test/e2e/resilience_test.go:150) kills a subprocess after
  3 s of 8-worker SET+INCR load and checks, for `always`, the last acked key, the counter and every 97th
  key. It is a process kill only; it does not check every key, pipelines, MULTI or power loss.

## 4. Measurements (192.168.0.50)

Host: 8 cores, 23 GiB RAM, Linux 6.8.0-151, ext4 on a SATA SSD (`Bestoss S218 512`, non-rotational,
consumer drive; no power-loss protection is known for it). Data dirs were bind-mounted from that ext4 file system. Go
1.27.4, Redis 8.4.8 (official image), both with `--network host`. Client: `redis-benchmark` from the
`redis:8.4.8` image, `-t set -r 100000 -d 16`, same parameters for both servers. Three passes per point,
median and range below. Other containers (MongoDB, PostgreSQL, ClickHouse, Redis instances) were running
on the host but idle; the client shares the 8 cores with the server.

### 4.1 SET throughput, appendonly yes

Median SET/s of three passes; full table with p50/p99 and ranges in the measurements log.

| appendfsync | clients | pipeline | DistCache today | prototype | Redis 8.4.8 | today / Redis | prototype / Redis |
|---|---|---|---|---|---|---|---|
| always | 1 | 1 | 1,289 | 1,266 | 1,295 | 99.5% | 97.8% |
| always | 1 | 16 | 1,364 | 18,533 | 19,587 | 7.0% | 94.6% |
| always | 10 | 1 | 1,374 | 6,627 | 6,416 | 21.4% | 103.3% |
| always | 10 | 16 | 1,379 | 97,011 | 83,261 | 1.7% | 116.5% |
| always | 50 | 1 | 1,371 | 30,798 | 27,794 | 4.9% | 110.8% |
| always | 50 | 16 | 1,379 | 426,567 | 171,579 | 0.8% | 248.6% |
| everysec | 1 | 1 | 27,372 | 27,099 | 21,463 | 127.5% | 126.3% |
| everysec | 1 | 16 | 165,666 | 171,597 | 292,347 | 56.7% | 58.7% |
| everysec | 10 | 1 | 68,435 | 70,715 | 100,857 | 67.9% | 70.1% |
| everysec | 10 | 16 | 569,800 | 542,698 | 625,731 | 91.1% | 86.7% |
| everysec | 50 | 1 | 70,290 | 67,370 | 98,330 | 71.5% | 68.5% |
| everysec | 50 | 16 | 677,649 | 623,950 | 662,823 | 102.2% | 94.1% |
| no | 1 | 1 | 27,590 | 24,678 | 20,517 | 134.5% | 120.3% |
| no | 1 | 16 | 155,500 | 215,982 | 297,289 | 52.3% | 72.7% |
| no | 10 | 1 | 71,090 | 67,221 | 102,821 | 69.1% | 65.4% |
| no | 10 | 16 | 577,283 | 531,870 | 613,390 | 94.1% | 86.7% |
| no | 50 | 1 | 69,610 | 65,053 | 102,475 | 67.9% | 63.5% |
| no | 50 | 16 | 677,291 | 626,760 | 660,319 | 102.6% | 94.9% |

What this shows:
- `always`, today: 1,289-1,379 SET/s at every point. That is one fsync per command (about 0.73 ms on this
  disk); clients and pipelining add nothing, they only queue. At 50 clients p50 is 32.5 ms and p99 93.7 ms;
  at 50 clients x 16 pipeline p50 is 560 ms. Redis scales with batching: 27,794 SET/s at 50 clients
  (p99 2.5 ms) and 171,579 at 50 x 16.
- `everysec` and `no`: DistCache is ahead at 1 client (27k vs 21k), at 68-72% of Redis at 10-50 clients
  without pipelining, and level with Redis at 10-50 clients with pipeline 16. p99 at 50 x 16 is 3.9 ms vs
  1.9 ms for Redis. The 70k ceiling without pipelining is the same for `everysec` and `no`, so it is not
  fsync cost; whether it is `p.mu` or general per-command cost was not measured here (no `appendonly no`
  baseline in this run).
- Noise: within one server session the three passes agree to a few percent. Between sessions of the same
  code (`everysec`/`no` are unchanged in the prototype) medians moved by up to 39% (1 client, pipeline 16,
  `no`: 155,500 today vs 215,982 prototype) and typically 3-11%. Treat differences under about 10% between
  builds as noise. The 1-client pipeline-16 points are the noisiest.

### 4.2 Group-commit prototype

The prototype (one commit, `PROTOTYPE - not for merge`) changes only `always`: `propagate` appends to
the buffer and returns the end offset; the `aofWriter` goroutine writes under `p.mu` and fsyncs outside
it; the client goroutine waits for `synced >= syncTarget` before flushing replies. It covers commands,
MULTI/EXEC and scripts; not FUNCTION/PUBLISH paths, not read visibility (6.1), not fsync errors.

| server | appendfsync | clients | pipeline | n | SET/s median (min-max) | p50 ms median (min-max) | p99 ms median (min-max) |
|---|---|---|---|---|---|---|---|
| proto | always | 1 | 1 | 5060 | 1,266 (1,265-1,271) | 0.775 (0.775-0.775) | 0.967 (0.967-0.967) |
| proto | always | 1 | 16 | 75736 | 18,533 (18,533-18,716) | 0.815 (0.815-0.823) | 1.535 (1.511-1.575) |
| proto | always | 10 | 1 | 26228 | 6,627 (6,613-6,699) | 1.447 (1.431-1.447) | 1.831 (1.759-1.927) |
| proto | always | 10 | 16 | 396284 | 97,011 (96,303-97,392) | 1.575 (1.559-1.591) | 2.055 (2.023-2.151) |
| proto | always | 50 | 1 | 124608 | 30,798 (30,767-31,129) | 1.479 (1.455-1.479) | 2.023 (2.007-2.063) |
| proto | always | 50 | 16 | 1729728 | 426,567 (423,123-427,516) | 1.631 (1.631-1.639) | 4.583 (4.567-4.695) |
| proto | everysec | 1 | 1 | 112676 | 27,099 (26,834-27,623) | 0.031 (0.031-0.031) | 0.055 (0.055-0.055) |
| proto | everysec | 1 | 16 | 984612 | 171,597 (139,150-177,730) | 0.071 (0.071-0.079) | 0.247 (0.215-0.343) |
| proto | everysec | 10 | 1 | 275860 | 70,715 (68,215-70,733) | 0.087 (0.087-0.087) | 0.167 (0.167-0.207) |
| proto | everysec | 10 | 16 | 2133332 | 542,698 (532,537-558,467) | 0.215 (0.207-0.223) | 0.983 (0.975-1.023) |
| proto | everysec | 50 | 1 | 279720 | 67,370 (67,144-68,475) | 0.383 (0.375-0.383) | 0.887 (0.855-0.903) |
| proto | everysec | 50 | 16 | 2580644 | 623,950 (621,246-636,256) | 0.999 (0.991-0.999) | 4.327 (4.183-4.351) |
| proto | no | 1 | 1 | 91952 | 24,678 (24,096-25,048) | 0.039 (0.039-0.039) | 0.071 (0.071-0.079) |
| proto | no | 1 | 16 | 853332 | 215,982 (213,336-216,695) | 0.063 (0.063-0.063) | 0.127 (0.127-0.127) |
| proto | no | 10 | 1 | 266664 | 67,221 (66,235-67,476) | 0.087 (0.087-0.087) | 0.231 (0.231-0.239) |
| proto | no | 10 | 16 | 2031744 | 531,870 (520,027-532,707) | 0.231 (0.231-0.231) | 1.007 (0.991-1.047) |
| proto | no | 50 | 1 | 277776 | 65,053 (54,896-68,638) | 0.391 (0.375-0.439) | 1.287 (0.879-2.087) |
| proto | no | 50 | 16 | 2361620 | 626,760 (599,703-634,506) | 1.047 (1.031-1.079) | 4.319 (3.975-4.455) |

- `always`, 50 clients: 30,798 SET/s (today 1,371, Redis 27,794), p99 2.0 ms (today 93.7, Redis 2.5).
- `always`, 10 clients: 6,627 (today 1,374, Redis 6,416). 50 x 16: 426,567 (Redis 171,579): DistCache keeps
  executing commands on other cores while the fsync runs, Redis's single thread waits for it.
- `always`, 1 client: 1,266 vs 1,289 today (-1.8%, outside today's 1,285-1,300 range): the cost of the
  goroutine hand-off. p50 0.775 vs 0.759 ms.
- `everysec`/`no` run the same code as today; their differences are session noise (see 4.1).
- Crash probe with the prototype: zero acknowledged writes lost (4.3).

### 4.3 Crash probe (`docker kill -s KILL`)

Sequential acknowledged `SET`s per connection, `docker kill -s KILL` after 2-4 s, restart, count acked
keys missing. This is a process kill: the page cache survives, so it tests the write-before-reply
ordering, not fsync. Five runs per row.

| server | appendfsync | connections | runs with loss | missing acked writes per run |
|---|---|---|---|---|
| DistCache today | always | 1 | 0 of 5 | 0, 0, 0, 0, 0 |
| DistCache today | everysec | 1 | 2 of 5 | 1, 0, 1, 0, 0 |
| DistCache today | no | 1 | 0 of 5 | 0, 0, 0, 0, 0 |
| DistCache today | everysec | 50 | 3 of 5 | 0, 9, 0, 32, 94 |
| DistCache today | no | 50 | 2 of 5 | 11, 0, 5, 0, 0 |
| Redis 8.4.8 | always | 1 | 0 of 5 | 0, 0, 0, 0, 0 |
| Redis 8.4.8 | everysec | 1 | 0 of 5 | 0, 0, 0, 0, 0 |
| Redis 8.4.8 | everysec | 50 | 0 of 5 | 0, 0, 0, 0, 0 |
| prototype | always | 1 | 0 of 5 | 0, 0, 0, 0, 0 |
| prototype | always | 50 | 0 of 5 | 0, 0, 0, 0, 0 |

DistCache `everysec` and `no` lose acknowledged writes on `kill -9` (G3): the reply goes out before the
`aofWriter` goroutine has called `write()`. Redis never did in these runs. Power loss was not tested.

### 4.4 Other findings

- **Snapshot, then `appendonly yes` at startup (G6).** Reproduced with the base build (locally and on
  .50): `SET a 1`, `SAVE`, restart with `--appendonly yes`: `a` is `1`; `SET b 2`, kill, restart: `a` is
  gone, `b` is `2`. Redis 8.4.8 in the same sequence never shows `a` (it does not load the RDB when AOF is
  on) and creates `appendonlydir/` with `appendonly.aof.1.base.rdb`, `appendonly.aof.1.incr.aof` and a
  manifest (`file appendonly.aof.1.base.rdb seq 1 type b` / `file appendonly.aof.1.incr.aof seq 1 type i
  startoffset 0`).
- **WAITAOF, DistCache vs Redis 8.4.8** (SET then `WAITAOF 1 0 3000` in one redis-cli call, times measured
  inside the client container):

  | case | Redis 8.4.8 | DistCache today |
  |---|---|---|
  | `always` | `[1, 0]`, 4.7-6.1 ms | `[1, 0]`, 9.4-13.8 ms |
  | `everysec` | `[1, 0]`, 0.76-0.83 s (waits for the background fsync) | `[1, 0]`, 10.8-17.7 ms (fsyncs at once) |
  | `no` | `[0, 0]` after the 3 s timeout | `[1, 0]`, 5.8-13.4 ms (fsyncs at once) |
  | on a replica | `ERR WAITAOF cannot be used with replica instances. ...` | `[1, 0]` |
  | `WAITAOF 0 1 5000`, replica AOF `everysec` | `[1, 1]`, 1.0-1.1 s including about 0.18 s client start | `[1, 1]` at once |
  | `WAITAOF 0 1 5000`, replica AOF off | `[1, 0]` after the 5 s timeout | `[1, 1]` at once |
  | in MULTI, AOF off with numlocal, no prior write | same as DistCache | same as Redis |

  The DistCache replica counts are wrong: it counts a replica that has received the write, not one that
  fsynced it, even when the replica has no AOF.
- **Rewrite stall (G7).** One run each, `everysec`, about 1.26M keys of 100 bytes (AOF 150 MB), 10 clients
  of SET, `BGREWRITEAOF` sent 3 s into the run. DistCache max latency 385.3 ms with the rewrite vs 9.3 ms
  without (p99 0.215 ms in both). Redis 7.6 ms vs 3.7 ms. Single runs: indicative, not a distribution. The stall fits G7 (the
  final fsync of the 150 MB temp file under `p.mu`) but the cause was not isolated.
- **INFO persistence.** Redis 8.4.8 prints 37 fields with the AOF on; DistCache prints 15 (list in the
  measurements log). With the AOF off Redis keeps the `aof_*` fields up to `aof_last_cow_size`.
- **Config.** Redis 8.4.8 defaults: `auto-aof-rewrite-percentage 100`, `auto-aof-rewrite-min-size
  67108864`, `aof-load-truncated yes`, `aof-use-rdb-preamble yes`, `aof-timestamp-enabled no`,
  `appenddirname appendonlydir`, `no-appendfsync-on-rewrite no`, `aof-rewrite-incremental-fsync yes`.
  DistCache's CONFIG GET returns an empty value for all of these (they are in `ignoredParams`).

## 5. Gaps

| # | Gap | Evidence | Section |
|---|---|---|---|
| G1 | No group commit: `always` costs one fsync per write command, pipelined or not | 4.1 | 6.1 |
| G2 | `always` fsyncs under `p.mu` and shard locks: all writers, and readers of locked shards, wait on the disk | 3, 4.1 | 6.1 |
| G3 | `everysec`/`no` acknowledge before `write()`: `kill -9` can lose acknowledged writes | 3, 4.3 | 6.2 |
| G4 | `WAITAOF` does not follow Redis 8.4 (local and replica parts, errors) | 3, 4.4 | 6.3 |
| G5 | Fsync error under `always` still acknowledges the write; the error clears on the next good fsync | 3 | 6.5 |
| G6 | Startup with `appendonly yes`, a snapshot and no AOF: snapshot keys vanish on the next restart | 4.4 | 6.6 |
| G7 | Rewrite fsyncs the whole temp file under `p.mu` (385 ms max write latency in one run vs 9 ms quiet) | 3, 4.4 | 6.7 |
| G8 | New AOF file created without a directory fsync | 3 | 6.7 |
| G9 | Zero-filled or garbage tail stops startup; no `check-aof` tool | 3 | 6.7 |
| G10 | `cfg.AppendFsync` read without synchronisation (data race with CONFIG SET) | 3 | 6.1 |
| G11 | No automatic rewrite; no multi-part AOF | 3 | 6.4 (rewrite: encryption spec §9) |
| G12 | Crash test is sampled, process-only, `SET`/`INCR` only | 3 | 9 |
| G13 | INFO persistence lacks `aof_last_write_status`, `aof_delayed_fsync`, `aof_pending_bio_fsync`, `aof_buffer_length`, `aof_rewrites_consecutive_failures`, `aof_last_rewrite_time_sec`, `aof_current_rewrite_time_sec` and the RDB counters Redis 8.4 prints | 4.4 | 7 |

## 6. Approaches

### 6.1 Group commit (G1, G2, G10)

**A. Committer goroutine (pick).** `propagate` only appends to `p.aofBuf` under `p.mu` and returns the
stream offset of its last byte. The one `aofWriter` goroutine loops: under `p.mu` (with the encryption
spec, under `aofIOMu` after swapping the buffer out) write the whole buffer; record `written = p.offset`;
release; `fsync` with no lock held; publish `synced = written`; wake waiters. Writers that arrive during an
fsync form the next batch, so the batch size adapts to load with no timer. The client goroutine records
its offset (`c.syncTarget`) and, just before flushing replies, waits for `synced >= syncTarget`. Locks are
released before the wait, so other keys keep running. A pipeline waits once per flush.
- Pros: one fsync in flight, at most one queued; simple ordering (one writer); same place the encryption
  spec already seals; measured 4.8x today's throughput at 10 clients and 22x at 50 (4.2), at or
  above Redis.
- Cons: a goroutine hand-off per batch costs a little latency at one client (measured, 4.2); the waiting
  must cover every reply path (pushes, closeAfterReply, MULTI, scripts, FUNCTION, PUBLISH).

**B. Leader/follower (no goroutine).** The first waiter that finds no fsync running becomes the leader,
writes and fsyncs for everyone queued, then hands off. Saves the hand-off at low concurrency. More complex
(leader election, error fan-out, interaction with the everysec ticker and the encryption writer). Consider
only if A's single-client latency matters.

**C. Timed batching (roadmap §11 `appendfsync group` with a 1 ms window).** Waits up to a fixed interval to
build a batch. Adds latency at low load and gains nothing over A, whose batch window is the fsync itself.
Reject the timer; keep an optional `aof-group-commit-max-bytes` cap only if large batches hurt latency.

**Config.** Do not add `appendfsync group`. Redis's `always` already batches: it fsyncs once per event-loop
iteration, before any reply of that iteration goes out (measured 27,794 SET/s at 50 clients on this disk vs
1,371 for DistCache). Making DistCache's `always` behave the same keeps the Redis config surface and makes
the documented guarantee ("an acknowledged write is fsynced") hold at a usable cost. The `appendfsync`
value moves to an atomic so the hot path reads it without a race (G10).

**Reads (visibility).** Today a reader of a shard being written waits for the writer's fsync, because the
writer holds the shard lock through it. With A, a reader can see a value whose write is not yet durable;
if the server then loses power, the reader saw something that never existed. Redis avoids this because all
replies of an iteration wait for the AOF fsync. Options:
1. Per-shard watermark (pick): each shard keeps `lastWriteOffset` (atomic, set in `flushUnit`); under
   `always` a reader's `syncTarget` is the max over the shards it touched. Readers of quiet shards never
   wait; readers of hot shards wait at most one fsync, as in Redis.
2. Global watermark: every reply waits for `synced >= p.offset` at reply time. Simpler, slower reads.
3. Accept it and document it. Cheapest; weaker than both Redis and today.
Pub/sub messages and keyspace notifications caused by a write are sent after that write is durable under
`always` (queue them with the client's offset), so subscribers never see an event for a lost write.

### 6.2 Acknowledge after write for `everysec` and `no` (G3)

**A. Wait for `written` (pick).** Same mechanism as 6.1 with a second watermark: under `everysec`/`no` a
reply waits until `written >= syncTarget`, that is, until the batch has been handed to the kernel. Cost: one
write per batch, done by the committer, no fsync. This is Redis's guarantee (it writes in `beforeSleep`
before replies), and the crash probe below shows DistCache does not have it today.

**B. Write inline under `p.mu`.** Every command does its own `write()` under the global lock. Simple, but
one syscall per command under the lock is the bottleneck A removes.

**C. Leave it.** The window is small (the `aofWriter` usually writes within microseconds) but not zero, and
it grows under load and when the disk stalls `write()` during writeback.

### 6.3 WAITAOF (G4)

Redis 8.4.8 behaviour, measured (4.4):
- Reply: array of two integers, `[numlocal, numreplicas]`, local is 0 or 1.
- Local: 1 once the AOF is fsynced past the client's own last write (`c->woff`); a client with no writes
  gets 1 at once. `everysec`: waits for the next background fsync (measured 0.76-0.83 s over two runs). `no`: never
  fsyncs, so it returns 0 when the timeout ends (measured 3.03-3.08 s with timeout 3000).
- `numlocal > 0` with the AOF off: `ERR WAITAOF cannot be used when numlocal is set but appendonly is
  disabled.` On a replica: `ERR WAITAOF cannot be used with replica instances. Please also note that writes
  to replicas are just local and are not propagated.` Inside MULTI it does not block and returns the
  current counts.
- Replicas: counted by the fsynced offset they report with `REPLCONF ACK <offset> FACK <aofoffset>`.
- Timeout 0 blocks forever; the client is blocked (not busy-waiting) and `CLIENT UNBLOCK` works.

Plan:
- Track `c.woff` (offset of the client's last propagated write) and the committer's `synced` offset.
- Local part: block the client until `synced >= c.woff` or the timeout. Under `everysec` the committer is
  asked to fsync now instead of at the next tick (option 1, pick); this is faster than Redis with the same
  meaning. Option 2 is to wait for the tick, exactly like Redis. Under `no`: no fsync, return 0 at the
  timeout, as Redis does.
- Replica part: replicas send `REPLCONF ACK <applied> FACK <fsynced>`; the master keeps both per replica.
  `WAIT` uses ACK, `WAITAOF` uses FACK. A replica with the AOF off is never counted by `WAITAOF`
  (measured: Redis returns `[1, 0]` at the timeout; DistCache returns `[1, 1]` at once today).
- Errors and MULTI behaviour as above; fsync errors make the local part stay 0.
- Use the existing blocking machinery (waiter + timeout + CLIENT UNBLOCK) instead of a sleep loop
  (`waitReplicas` polls today).

### 6.4 Multi-part AOF (G11)

Automatic rewrite (`auto-aof-rewrite-percentage 100`, `auto-aof-rewrite-min-size 64mb`) is specified in
the encryption spec §9 and is not repeated here.

**A. Keep the single file (pick for now).** Same decision as the encryption spec. The real costs of a single
file are the in-memory rewrite buffer and the final drain under `p.mu`; G7's fix removes the worst stall.
**B. Redis 7 layout.** `appenddirname/` with `appendonly.aof.<n>.base.dcs` (DCSNAP, or `.aof` with no
preamble), `appendonly.aof.<n>.incr.aof` and `appendonly.aof.manifest` in Redis's line format
(`file <name> seq <n> type b|i|h`). A rewrite opens a new incr file at the snapshot point and writes the
base without any rewrite buffer; the manifest is replaced by temp file + fsync + rename + dir fsync. Pros:
no rewrite buffer, no long drain, operators recognise the layout, history files enable PITR later. Cons:
more files to fsync and clean up, a migration path from the single file, and with encryption the manifest
needs authentication (an HMAC under the data key) or someone can drop an incr file unnoticed.
**C. Single file plus spill.** Keep one file, but spill the rewrite buffer to a temp incr file instead of
memory. Gains the memory bound without the manifest. Half of B's work for less benefit.

Revisit B if rewrite-buffer memory or drain time shows up in load tests.

### 6.5 Fsync and write errors (G5)

**A. Like Redis (pick).** `always`: an fsync failure means writes that were applied in memory are not
durable and the kernel may already have dropped the dirty pages (a later fsync can succeed without them).
Redis exits in this case. DistCache does the same: log, fail the waiting replies with an error, and exit
non-zero so the restart replays only what is on disk. `everysec`: set MISCONF (`aof_last_write_status:err`)
and keep it until a rewrite has produced a new, fsynced file, not merely until the next fsync succeeds.
**B. Stay up, MISCONF only.** Keeps the process, but the in-memory state then holds writes the disk
lost; a restart would roll them back.
Short writes: truncate back to the last whole command, as the encryption spec does for records, also for
plaintext.

### 6.6 Snapshot and AOF at startup (G6)

**A. Load the snapshot and write the AOF base from it before serving (pick).** If `appendonly yes`, no AOF
exists and a snapshot does: load it, then run a synchronous rewrite so the AOF starts with a preamble that
holds those keys. Nothing is lost and the behaviour is visible in the log.
**B. Match Redis exactly.** Ignore the snapshot (Redis 8.4.8 starts empty in this case, measured).
Compatible but surprising; and a DistCache user who loaded a snapshot today would lose it on upgrade.
**C. Refuse to start** with a clear message. Safe but unfriendly.

### 6.7 Smaller fixes (G7, G8, G9)

- G7: fsync the temp file once outside `p.mu` after the preamble and the bulk of the drain, then under
  `p.mu` write the last chunk and fsync only that (small).
- G8: after `openAOF` creates a file, fsync the directory; same for any new temp file that is renamed.
- G9: with `aof-load-truncated yes`, treat a tail of zero bytes after the last good command as torn.
  Add `distcache-check-aof [--fix] <file>` that reports the last good offset (shares the loader).
- Startup removes leftover `temp-*.dcs` and `temp-rewriteaof-*.aof` older than the server start, logging
  each.

## 7. Redis compatibility constraints

- Config names and values unchanged: `appendonly`, `appendfsync always|everysec|no`, `appendfilename`,
  `auto-aof-rewrite-percentage`, `auto-aof-rewrite-min-size`, `aof-load-truncated`,
  `no-appendfsync-on-rewrite` (honour it: skip fsync while a rewrite or BGSAVE runs, default `no`),
  `aof-rewrite-incremental-fsync` (fsync the rewrite temp file every 4 MiB, default `yes`; this also helps
  G7). Redis 8.4.8 defaults measured: 100, 64mb, yes, no, yes; `appenddirname appendonlydir`.
  `appenddirname` stays accepted and ignored unless 6.4 B is adopted.
- `WAITAOF` reply shape, errors and MULTI behaviour as in 6.3. `WAIT` unchanged.
- `REPLCONF ACK <off> FACK <aofoff>` on the wire, so a DistCache replica of a Redis master and the reverse
  keep working (`cmdReplconf` already accepts `fack`).
- INFO persistence: add the fields Redis 8.4.8 prints that DistCache lacks (full list in the measurements
  log): `aof_last_write_status`, `aof_rewrites_consecutive_failures`, `aof_last_rewrite_time_sec`,
  `aof_current_rewrite_time_sec`, `aof_base_size`, `aof_pending_rewrite`, `aof_buffer_length`,
  `aof_pending_bio_fsync`, `aof_delayed_fsync`, `rdb_saves`, `rdb_saves_consecutive_failures`,
  `rdb_current_bgsave_time_sec`, `rdb_last_load_keys_loaded`, `rdb_last_load_keys_expired`, the
  `current_*` and `*_cow_*` fields (as 0). `aof_*` fields beyond `aof_last_cow_size` only when the AOF is
  on, as in Redis. DistCache extensions go after the Redis fields: `aof_fsync_count`,
  `aof_fsync_batch_avg`, `aof_fsync_last_ms`.
- File layout: single `appendonly.aof` (DCSNAP preamble + RESP). If 6.4 B is adopted: Redis's directory
  and manifest syntax with `.dcs` as the base extension.

## 8. Encryption at rest

The encryption design wraps every AOF and snapshot write in DCENCR records, loads keys through a shared
key-file package (`secretfile`, from the secure-defaults work), and splits AOF I/O under `aofIOMu`.
Effects on this design:
- The committer (6.1 A) is the encryption spec's writer: swap `aofBuf` out under `p.mu`, seal and write
  under `aofIOMu`, fsync with no lock. The encryption spec's "`always`: seal, write and fsync inline"
  becomes "`always`: committer batch, replies wait for `synced`". One change, not two.
- Batches seal as records of up to 64 KiB: group commit lowers the 21-byte-per-record overhead under
  `always` (one record per batch instead of per command).
- Offsets: `written`, `synced`, `c.woff` and FACK stay in stream (plaintext) bytes, which is what
  replication uses; file sizes for auto-rewrite stay in ciphertext bytes, as the encryption spec says.
- Tail repair and short-write truncation are the encryption spec's; 6.5 extends the truncation to
  plaintext.
- The power-loss test (9) runs with encryption off and on.
- Multi-part (6.4 B) would need an authenticated manifest.
- Order: encryption lands first; group commit then changes only the writer loop and the reply path.

## 9. Test plan

- **Unit** (`src/internal/server`, with a fake AOF file): committer ordering (batches written in offset
  order), `synced` never passes `written`, waiters released exactly at their offset, fsync error fans out
  to all waiters of the batch, CONFIG SET appendfsync while waiters exist (switching from `always` must
  release them). A `syncFile` interface (`Write`, `Sync`, `Truncate`) with a fault-injecting fake: drop
  everything after the last `Sync` and assert recovery equals the acked set.
- **Integration** (`testutil.StartServer`, side by side with Redis via `StartRedis`): WAITAOF replies and
  errors (AOF off, replica, MULTI, timeout 0 + CLIENT UNBLOCK, `no` mode returns 0 at timeout), INFO
  persistence field set and order against Redis 8.4.8, REPLCONF FACK.
- **Functional** (`src/test/functional`): durability scenarios for each fsync mode, the snapshot-then-AOF
  startup case (G6), rewrite during write load, and with encryption on.
- **E2E** (`src/test/e2e`, subprocess): replace `TestCrashRecoveryEverysec` with `TestCrashZeroLoss`:
  N workers doing SET, INCR, pipelined SET (16) and MULTI/EXEC; every acknowledged key and every counter is
  checked after `SIGKILL` and restart (no sampling). `always`: zero missing. `everysec` and `no`: zero
  missing after G3 is fixed (process kill keeps the page cache). Repeated 20 times with random kill points.
  Plus WAITAOF: acked-after-WAITAOF writes survive `SIGKILL` in every mode where it returned 1.
- **Power loss**: (a) stdlib fault-injection file in unit tests (above), run in CI; (b) on Linux,
  `dm-log-writes` or LazyFS in a privileged container on the test host, replaying the log to every fsync
  point and checking that recovery always contains every write acknowledged before that point (nightly,
  not CI). (b) needs a decision (open question 7).
- **Load** (`//go:build load`): `always` at 50 clients must reach at least 50% of Redis 8.4.8 on the same
  host (gate to be set from the first implementation numbers); p99 with a rewrite running; no error.
- **Smoke**: `appendonly yes` + `always` container start, a write, `docker kill`, restart, key present.
- **Bench**: rerun the matrix in section 4 through `scripts/bench-compare.sh`, report as measured in
  `docs/benchmarks.md`.

## 10. Implementation order

1. Atomic `appendfsync`, INFO fields, G8, startup temp cleanup (small, independent).
2. G6 (startup with snapshot and no AOF).
3. After encryption lands: committer + reply wait for `always` (6.1), then `written` wait (6.2).
4. Read watermark (6.1 reads) and post-durable pub/sub.
5. Fsync error policy (6.5), G7, G9 and `distcache-check-aof`.
6. WAITAOF + FACK (6.3).
7. Zero-loss e2e and fault-injection tests (written first, failing, then made green by 3-6).

## 11. Open questions for the user

1. Make `appendfsync always` group-committed (recommended) instead of adding `appendfsync group` as the
   roadmap proposed?
2. Read visibility under `always`: per-shard watermark (recommended), global wait, or accept reads of
   not-yet-durable data?
3. Under `everysec`/`no`, hold replies until the batch is written (recommended; Redis-equivalent) even
   though it adds a hand-off to every write?
4. `WAITAOF` under `everysec`: fsync early (recommended, faster than Redis) or wait for the tick like Redis?
5. Fsync failure under `always`: exit like Redis (recommended) or stay up with MISCONF?
6. Startup with `appendonly yes`, a snapshot and no AOF: load and write the base (recommended), behave
   exactly like Redis (start empty), or refuse to start?
7. Power-loss testing: is a privileged container with `dm-log-writes` (or LazyFS) on the test host
   acceptable for a nightly job?
8. Multi-part AOF: keep deferred (recommended), or plan it into this project?
9. Should the roadmap's sub-project placement change (group commit was in sub-project 2, rewrite and
   multi-part in 4)? This spec assumes one durability project after encryption at rest.

## 12. Tunable durability levels

The aim is a durability choice like PostgreSQL's `synchronous_commit`, Cassandra's consistency levels and
SQLite's `PRAGMA synchronous`: the user picks how much a write must survive and pays only for that. This
uses the knobs Redis already has (no new config names); a per-connection level is a later, optional step.

| Level | Set with | An acknowledged write survives | Lost on power loss | Closest equivalent |
|---|---|---|---|---|
| Memory only | `appendonly no` (snapshots only) | Nothing beyond the last snapshot | Everything since the last snapshot | SQLite `synchronous=OFF` without a journal |
| Kernel | `appendfsync no` | Process crash (`kill -9`) | What the OS has not flushed (often about 30 s) | PG `synchronous_commit=off`, SQLite `OFF` |
| Every second | `appendfsync everysec` (default) | Process crash | At most about 1 s; less with idle flush (phase 2) | SQLite `NORMAL` in WAL mode |
| Every write | `appendfsync always` | Process crash and power loss | Nothing acknowledged | PG `synchronous_commit=local`, SQLite `FULL` |
| Per write, on demand | `WAITAOF numlocal numreplicas timeout` after the write | As requested: local fsync and/or N replicas' fsync | Nothing the reply counts | PG `remote_write`/`on`, Cassandra `QUORUM`/`ALL` |
| Per write, replicas in memory | `WAIT numreplicas timeout` | Loss of this node, if a counted replica survives | Depends on the replicas | Cassandra `QUORUM` with periodic commitlog sync |

"Survives process crash" for `no` and `everysec` holds only from phase 1 on (G3); before that a reply
could go out before `write(2)`.

## 13. Phase plan

Each phase ships on its own, with kill tests, and only shipped phases go into the README, video or posts.

| Phase | Content | Gaps | Status |
|---|---|---|---|
| 1 | Reply after the AOF bytes reach the kernel for `everysec`/`no`; keep snapshot data when the AOF is turned on | G3, G6 | Done: branch `durability-dataloss-fixes`, merged into master locally at 80f0ca2 (not pushed). 0 of 20 kill runs lost writes vs 10 of 20 before |
| 2 | Idle flush: under `everysec`, fsync as soon as the write stream goes quiet instead of waiting for the next tick, so at low load the power-loss window is about one fsync, not one second. Plus atomic `appendfsync` (G10), directory fsync for new files (G8) and the missing INFO persistence fields (G13) | G8, G10, G13 | Not started |
| 3 | Group commit for `always` (6.1 A): one fsync per batch, no fsync under `p.mu` or shard locks; per-shard read watermark; pub/sub after durability | G1, G2 | Not started; after encryption at rest lands (it owns the `aofIOMu` split) |
| 4 | Fsync and write errors never acknowledge a write (6.5); rewrite stall (G7); torn zero tail and `distcache-check-aof` (G9) | G5, G7, G9 | Not started |
| 5 | `WAITAOF` with Redis 8.4 semantics, replies and errors (6.3) | G4 | Not started |
| 6 | Optional: per-connection durability level (for example a client setting that turns `everysec` into `always` for one connection). Not in Redis, so it would be a documented extension; needs the user's decision | — | Proposal only |

Phase 2 idle flush, in more detail: the `aofWriter` already wakes on every batch. After writing a batch
under `everysec`, if no new bytes arrived since that write, it fsyncs right away (no lock held), and the
1 s ticker stays as the upper bound under steady load. Under constant load nothing changes; when traffic
pauses, the tail is on disk within one fsync. The test: a power-loss style check that the AOF is fsynced
within a few milliseconds of the last write when the server is idle (fsync count from INFO or a test hook),
and bench numbers for `everysec` at 1, 10 and 50 clients before and after, reported as measured.
