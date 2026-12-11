# Todo: beat Redis `--io-threads 4` on every operation

Written 2026-12-11. Target: at least 1.00x Redis 8.4.8 `--io-threads 4` on every measured load, with no load getting slower.

## Where we are

Benchmark host: 4 cores, server and load tool on separate cores. Branch `perf/hot-key-batch` (7d4efd1). Thousands of operations per second.

| Load | Redis, 4 I/O threads | DistCache | Ratio |
|---|---|---|---|
| `HSET`, many keys, pipeline 16 | 1200 | 995 | **0.83x** |
| `SET`, no pipeline | 261 | 222 | **0.85x** |
| `SADD`, one key, pipeline 16 | 1218 | 1035 | **0.85x** |
| `GET`, no pipeline | 263 | 239 | **0.91x** |
| `GET`, pipeline 16, 50 clients | 1648 | 1563 | 0.95x |
| `ZADD`, one key, no pipeline | 217 | 206 | 0.95x |
| `GET`, pipeline 16, 500 clients | 1524 | 1501 | 0.98x |
| `SADD`, many keys, pipeline 16 | 932 | 909 | 0.98x |
| `ZADD`, many keys, pipeline 16 | 660 | 751 | 1.14x |
| `SET`, pipeline 16, 500 clients | 1164 | 1353 | 1.16x |
| `SET`, pipeline 16, 50 clients | 1230 | 1438 | 1.17x |
| `ZADD`, one key, pipeline 16 | 306 | 395 | 1.29x |

The newest code (a8ff74b, now on master) has not been through this benchmark yet.

## 0. Finish the paused work

- [x] Re-run the review of the batching fixes. All three issues fixed, no serious new ones (2026-12-11).
- [x] Minor from that review: add `s.failoverPaused.Load()` to `batchAdmits`, so a running batch stops when `FAILOVER` starts.
- [x] Run the final benchmark, with and without AOF, and with 10,000 clients (results: `bench/results/2026-12-11-linux-i7-4790.md`).
- [x] Update README, chart and `docs/benchmarks.md` with the measured numbers.
- [x] Merge `perf/hot-key-batch-tune` into master and push (a8ff74b, 2026-12-11).

## 1. Measure every operation (do this before more tuning)

Only `GET`, `SET`, `SADD`, `HSET` and `ZADD` have been compared with I/O threads. Nothing is known about the rest.

- [x] Add `ping`, `incr`, `lpush`, `rpush`, `lpop`, `rpop` to `scripts/bench-compare.sh` (`OPS=1`). Ratio to I/O threads, 2026-12-11:

  | Command | No pipeline | Pipeline 16 |
  |---|---:|---:|
  | `PING` | 1.10x | 0.93x |
  | `INCR` | 0.80x | 0.88x |
  | `LPUSH` | 0.89x | 0.87x |
  | `RPUSH` | 0.85x | 0.79x |
  | `LPOP` | 0.90x | 0.86x |
  | `RPOP` | 0.97x | 0.76x |

- [x] Pipelined `RPOP` and `RPUSH` on one key: pops are now batched, and a repeated request is parsed once. Against I/O threads, `RPOP` went from 0.78x to 1.07x, `LPOP` from 0.86x to 1.10x, `RPUSH` from 0.81x to 0.89x.
- [ ] Pipelined `RPUSH` (0.89x) and `INCR` (0.84x–0.88x) are still behind. In the `RPUSH` profile, system calls are about a third of the CPU; the rest includes parsing and garbage-collector scanning of the long list. Check whether `default.pgo` needs regenerating for the changed parser functions.
- [x] Add generators for `hget`, `hgetall`, `lrange`, `spop`, `sismember`, `zrange`, `zrank`, `mget`, `mset`, `del`, `exists`, `expire`, `xadd`, `eval`.
- [x] Add value sizes of 1 KB and 16 KB for `GET`/`SET`.
- [x] Add loads with AOF on and with 10,000 connections, both against I/O threads.
- [ ] Cross-check a few rows with `redis-benchmark`, so the result does not depend on our own load tool.
- [ ] `EVAL`: 0.14x pipelined, 0.24x without.
- [ ] `SPOP`: 0.25x pipelined, 0.66x without.
- [ ] `XADD`: 0.77x pipelined, 0.84x without.
- [ ] Without a pipeline, also under 0.95x: `EXPIRE` 0.77x, `MGET` 0.77x, `MSET` 0.81x, `DEL` 0.86x, `ZRANK` 0.87x, `HGET` 0.88x, `EXISTS` and `SISMEMBER` 0.89x, 1 KB `GET`/`SET` 0.87x/0.84x, 16 KB `SET` 0.91x (see section 2).
- [ ] Publish one ratio table. Every row under 0.95x becomes a task below.

## 2. No pipelining (`GET` 0.91x, `SET` 0.85x)

Profile: 68–75% of CPU is in system calls (about 48% writing replies, 28% reading). Command execution is about 7–12%, so faster command code cannot close this gap.

- [ ] Count system calls per request for both servers (`strace -c` or `perf trace`): reads that return "try again", `epoll` wakeups, `futex` calls.
- [ ] Remove any read or wakeup that Redis does not need.
- [ ] Experiment with the scheduler: `GOMAXPROCS` values, and how many threads sit in `epoll`.
- [ ] Only if the above is not enough: write a design for a Linux `io_uring` or raw `epoll` network loop (standard library `syscall` only). This is a large change with real risk, so decide on it with the numbers in hand.

## 3. `HSET` on many keys (0.83x, the largest gap)

Profile: system calls 25%, map lookups about 10%, search inside the hash about 6%, garbage collection about 8%, request parsing about 13%.

- [ ] Compare with Redis using `perf stat` (instructions and cache misses per operation) to see whether the cost is CPU work or memory access.
- [ ] Do the key lookup once per command; check `getHash` and `Hash.find` for repeated work.
- [ ] Reduce allocations per `HSET`, which lowers garbage collection cost.
- [ ] Measure what the batching lookahead still costs when keys differ (`Repeats` is about 3% here).

## 4. `SADD` on one key (0.85x)

Profile: system calls 32%, set lookups 14%, request parsing about 20%.

- [ ] Parse a batched request once: `Repeats` (9%) reads the header and `readBuffered` then reads it again.
- [ ] Make integer parsing of lengths cheaper (`lineInt` + `parseInt`, about 8%).
- [ ] Check that `SADD` does one map operation per member, not a check followed by an insert.

## 5. Pipelined `GET` (0.95x–0.98x)

Profile: system calls 38%, allocation about 8%, clock reads about 5%, shard read lock about 2%.

- [ ] Reuse the argument slices instead of allocating them for each command.
- [ ] Read the clock once per network read instead of several times per command.
- [ ] Take a shard read lock once for consecutive reads of the same shard.

These also help every other pipelined command.

## 6. Other places Redis is ahead

- [ ] Two or more replicas: profile the master's fan-out.
- [ ] Redis Cluster with 3 or 5 masters beats one DistCache node. This needs clustering, which is a feature and not a tuning task.

## 7. Memory with many connections

At 10,000 clients DistCache peaks at 498 MB, Redis with I/O threads at 184 MB.

- [ ] Heap-profile an idle and a busy 10,000-connection server.
- [ ] Shrink per-connection buffers or release them while idle; check goroutine stack sizes and the heap floor.

## Rules for every change

- Measure before and after with `scripts/bench-compare.sh` on the benchmark host.
- Reject a change that slows any other load by more than 2%.
- Publish numbers as measured, including the ones where Redis wins.

## Suggested order

1. Section 0 (finish and merge).
2. Section 1 (full measurement).
3. Section 5 (helps everything pipelined, low risk).
4. Section 3, then 4.
5. Section 2 (biggest effort, least certain).
