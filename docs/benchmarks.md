# Benchmarks: DistCache and Redis 8.4

Measured on 2026-11-23 against Redis 8.4.8. The raw result files are in
[bench/results](../bench/results/); every number here comes from them.

## The short answer

DistCache is **not faster than Redis overall** today.

- **Simple commands, no pipelining:** DistCache is 1.1 to 1.5 times faster
  than Redis in its default configuration.
- **Pipelined commands:** Redis is faster: by 10 to 25% on `SET`, `GET` and
  `INCR`, and by up to 3 times on the list, set, hash and sorted-set tests.
  Those four tests write to **one key**, which is the worst case for
  DistCache; spread over many keys they are within about 25% of Redis.
- **Redis with `--io-threads 4`:** Redis is faster in three of the four
  load shapes tested, by 1.3 to 4.8 times depending on the command.
- **Sorted-set writes (`ZADD`):** Redis is about 2 to 3.5 times faster when
  every client writes the same sorted set, and 10 to 25% faster over many.
- **When one client runs a slow command:** Redis stops serving everyone
  else until it finishes; DistCache keeps going. In that test DistCache
  served about 190 times more `GET`s per second than Redis.

So the multi-core design pays off for isolation between clients, not yet
for raw throughput. The numbers in this summary are from 2026-11-23. A first
round of throughput work has since brought pipelined commands level with
Redis and halved the hot-key gap; see
[After the first round of throughput work](#after-the-first-round-of-throughput-work-2026-11-24).
On a Linux server with the load tool on separate cores, DistCache is ahead of
Redis on `SET` and `GET` with and without pipelining; see
[On a Linux server](#on-a-linux-server-and-a-change-that-did-not-help-2026-12-02).
With several nodes on one machine, Redis is ahead: Redis Cluster on the same
CPUs beats one DistCache node, and a DistCache master slows much more than a
Redis master when it feeds replicas; see
[Several nodes in Docker](#several-nodes-in-docker-2026-12-02).
A shared replication stream has since made a master with 4 replicas that do
no work faster than Redis, but with real replicas Redis is still ahead; see
[Replica fan-out phase 1](#replica-fan-out-phase-1-2026-12-07).
Later work on hash, set and sorted-set writes put DistCache ahead of Redis
on that server for `HSET`, `SADD` and `ZADD` over many keys and `ZADD` to one
key, and level on `SADD` to one key; see
[Hash, set and sorted-set writes](#hash-set-and-sorted-set-writes-2026-12-03).
Letting the holder of a busy shard lock run the writes queued behind it
then took `ZADD` to one key from 1.19 to 1.48 times Redis, which leaves
`SADD` to one key (0.97 times) as the only cell of that table where Redis is
not behind; see
[Combining writes on a busy shard](#combining-writes-on-a-busy-shard-2026-12-03).

## How it was measured

- One machine: a Docker Desktop Linux VM with 8 vCPUs and 7.7 GiB on an
  Apple M1 MacBook Pro. DistCache, Redis and the load tool share those 8
  CPUs, so they compete with each other.
- The same load tool, `distcache-bench`, drives both servers: 1,000,000
  requests per test, 100,000 keys, 3-byte values, persistence off on both.
- Each cell is one run. Treat differences under about 15% as noise.
- `ratio` is DistCache divided by Redis: above 1 means DistCache is faster.

Reproduce with `make bench` (needs `redis-server` on the PATH) and
`scripts/bench-slow-command.sh`. The exact commands for a Docker run are in
[bench/results/README.md](../bench/results/README.md).

## Throughput against Redis, default configuration

Thousands of operations per second, and the ratio.

| Command | 50 clients | 500 clients | 50 clients, pipeline 16 | 500 clients, pipeline 16 |
|---|---|---|---|---|
| `SET` | 203 vs 158 (**1.28**) | 245 vs 186 (**1.32**) | 798 vs 965 (0.83) | 800 vs 922 (0.87) |
| `GET` | 182 vs 168 (1.08) | 285 vs 193 (**1.48**) | 868 vs 1,148 (0.76) | 1,149 vs 1,081 (1.06) |
| `INCR` | 162 vs 164 (0.99) | 269 vs 193 (**1.39**) | 900 vs 971 (0.93) | 830 vs 963 (0.86) |
| `LPUSH` | 206 vs 141 (**1.46**) | 228 vs 169 (**1.35**) | 448 vs 445 (1.01) | 401 vs 451 (0.89) |
| `SADD` | 202 vs 165 (**1.22**) | 185 vs 192 (0.96) | 370 vs 783 (0.47) | 333 vs 741 (0.45) |
| `HSET` | 192 vs 158 (**1.21**) | 201 vs 190 (1.06) | 304 vs 829 (0.37) | 321 vs 821 (0.39) |
| `ZADD` | 50 vs 108 (0.46) | 65 vs 115 (0.56) | 101 vs 239 (0.42) | 93 vs 281 (0.33) |
| Geometric mean | 1.04 | 1.11 | 0.64 | 0.63 |

Across all 28 cells DistCache is faster in 12 and the geometric mean of the
ratio is 0.83.

Source: [2026-11-23-docker-linux-arm64-m1.md](../bench/results/2026-11-23-docker-linux-arm64-m1.md),
which also has the latency percentiles.

## Throughput against Redis with threaded I/O

Redis can read and write sockets on extra threads (`--io-threads`); command
execution stays on one thread. With `--io-threads 4`:

| Load shape | Geometric mean of the ratio | Range | Cells where DistCache is faster |
|---|---:|---|---:|
| 50 clients | 1.16 | 0.41 to 1.53 | 6 of 7 |
| 500 clients | 0.62 | 0.32 to 0.77 | 0 of 7 |
| 50 clients, pipeline 16 | 0.48 | 0.27 to 0.75 | 0 of 7 |
| 500 clients, pipeline 16 | 0.38 | 0.21 to 0.58 | 0 of 7 |

The highest throughput seen in this run was Redis at 2.2 million `GET`s per
second (500 clients, pipeline 16); DistCache reached 1.2 million in the same
cell.

Source: [2026-11-23-docker-linux-arm64-m1-redis-io-threads-4.md](../bench/results/2026-11-23-docker-linux-arm64-m1-redis-io-threads-4.md).

## One slow command

50 clients run `SET` and `GET` while one more client runs a long read-only
command back to back: `SINTERCARD` over two sets of 500,000 members, tens
of milliseconds per run. First run of two:

| Server | Background | `GET` ops/s | `GET` p50 | `SET` ops/s | `SET` p50 |
|---|---|---:|---:|---:|---:|
| DistCache | none | 186,213 | 0.22 ms | 170,403 | 0.22 ms |
| DistCache | slow command loop | 185,772 | 0.23 ms | 17,959 | 0.21 ms |
| Redis | none | 89,551 | 0.45 ms | 98,091 | 0.43 ms |
| Redis | slow command loop | 978 | 51 ms | 792 | 54 ms |

Redis runs one command at a time, so every other client waits for each
`SINTERCARD` to finish. DistCache takes read locks on the shards that hold
the two sets and nothing else: reads everywhere continue, and writes
continue on every other shard (254 or 255 of the 256). Writes to keys on
the locked shards wait, which is why `SET` throughput drops while its
median latency does not.

The second run gave the same picture (DistCache 161,162 `GET`s per second
under the loop, Redis 936). The same reasoning applies to any long command
that touches few keys: a big `SORT`, `LRANGE 0 -1`, `SUNIONSTORE`, `KEYS`.
It does not apply to Lua scripts and `MULTI`/`EXEC` blocks that touch many
keys, which lock the shards they use for their whole run.

Source: [2026-11-23-slow-command-docker-linux-arm64-m1.md](../bench/results/2026-11-23-slow-command-docker-linux-arm64-m1.md).

## The collection tests write to one key

Like `redis-benchmark`, the load tool sends every `LPUSH`, `SADD`, `HSET`
and `ZADD` to a single key (`mylist`, `myset`, `myhash`, `myzset`). All the
clients then queue on one shard lock, so DistCache runs those tests on one
core and pays for handing the lock from goroutine to goroutine. A profile of
the pipelined `SADD`/`HSET` run shows the 50 clients waiting for that lock
for about 85% of the run.

The same four commands with the key chosen at random from 100,000 (a
one-off run with a patched load tool, Redis in its default configuration):

| Command | 50 clients | 500 clients | 50 clients, pipeline 16 | 500 clients, pipeline 16 |
|---|---|---|---|---|
| `LPUSH` | 166 vs 161 (1.04) | 185 vs 108 (**1.72**) | 822 vs 869 (0.95) | 976 vs 838 (**1.16**) |
| `SADD` | 151 vs 176 (0.85) | 220 vs 168 (**1.31**) | 698 vs 784 (0.89) | 753 vs 771 (0.98) |
| `HSET` | 184 vs 179 (1.02) | 161 vs 182 (0.89) | 687 vs 823 (0.83) | 752 vs 778 (0.97) |
| `ZADD` | 142 vs 165 (0.86) | 152 vs 168 (0.91) | 484 vs 642 (0.75) | 559 vs 627 (0.89) |

So one hot key is where DistCache is 2 to 3 times behind; on many keys it is
roughly level with Redis, not ahead.

## Where the time goes

CPU, mutex and blocking profiles of the server under these loads (Linux, in
the same VM) show four costs, largest first.

1. **Reading the clock.** A `SET` reads the system clock seven or eight
   times: for the idle timer, the command statistics, the expiry check and
   three times for the LFU counter. That is about 19% of CPU on pipelined
   `SET` and `GET`. Redis reads the clock once per event-loop cycle.
2. **Allocation and garbage collection.** Each command allocates its
   arguments, a context, a key string, a database handle and a propagation
   record. Allocation is about 16% of CPU on pipelined `SET` and the
   collector's background work another 14%.
3. **Lock handoff on a hot key**, described above.
4. **The append-only file.** With `appendonly yes` and `everysec`, pipelined
   `SET` throughput fell by about half in a local run. Every write queues on
   one mutex that orders the log (`propagator.mu`), and it does so while
   holding its shard lock, so the queue spreads to the shards. With
   persistence off that mutex is a minor cost.

Without pipelining the server is bound by system calls instead: one read
and one write per command are 53% of CPU with 500 clients. That is also
why Redis with I/O threads, which serves many sockets per wake-up, is ahead
at 500 clients.

A check with the server pinned to four CPUs and the load tool to the other
four gave the same picture as the shared runs above, so the gap is in the
server, not an artefact of sharing CPUs with the load tool.

The next sub-project targets these in that order: a cached clock, fewer
allocations per command, running a pipeline's commands for one shard under
one lock, a log that does not serialize every write behind one mutex, and
per-shard counters. The results on this page are the baseline it has to
beat.

## After the first round of throughput work (2026-11-24)

The first five changes from the list above are in: one clock read per
command, about six allocations per `SET` instead of sixteen, a short
yield-and-retry before a goroutine parks on a shard lock, a sorted-set node
that keeps its levels in the same allocation, and no propagation mutex while
nothing consumes the stream.

Measured with `scripts/bench-compare.sh`: the builds take turns inside one
container, the server pinned to four CPUs and the load tool to the other
four, three rounds each. Thousands of operations per second, median of the
three; `before` is the code the tables above were measured on.

| Load | Command | Before | After | Change | Redis 8.4.8 | After ÷ Redis |
|---|---|---:|---:|---:|---:|---:|
| 50 clients | `SET` | 257 | 282 | +10% | 202 | **1.40** |
| 50 clients | `GET` | 282 | 291 | +3% | 215 | **1.35** |
| 50 clients, pipeline 16 | `SET` | 715 | 952 | +33% | 1,007 | 0.95 |
| 50 clients, pipeline 16 | `GET` | 940 | 1,100 | +17% | 1,159 | 0.95 |
| 500 clients, pipeline 16 | `SET` | 688 | 900 | +31% | 936 | 0.96 |
| 500 clients, pipeline 16 | `GET` | 888 | 1,120 | +26% | 1,105 | 1.01 |
| 50 clients, pipeline 16, many keys | `SADD` | 683 | 841 | +23% | 738 | **1.14** |
| 50 clients, pipeline 16, many keys | `HSET` | 649 | 687 | +6% | 836 | 0.82 |
| 50 clients, pipeline 16, many keys | `ZADD` | 400 | 478 | +19% | 506 | 0.94 |
| 50 clients, pipeline 16, one key | `SADD` | 382 | 632 | +66% | 723 | 0.87 |
| 50 clients, pipeline 16, one key | `ZADD` | 74 | 120 | +63% | 194 | 0.62 |
| 50 clients, one key | `ZADD` | 65 | 110 | +70% | 148 | 0.74 |

What changed in the picture:

- Without pipelining DistCache was already ahead of Redis in its default
  configuration and still is, by about 1.4 times.
- With pipelining it has gone from 0.6 to 0.8 times Redis to within about 5%
  of it. It is level, not ahead.
- One hot key is still the weak spot, but the gap has roughly halved: from
  0.4 to 0.5 times Redis to 0.6 to 0.9 times.

Runs of the same cell differ by up to 20%, so read single-digit changes as
noise. Redis with `--io-threads` was not re-measured in this round; it was
ahead by 1.3 to 4.8 times before and nothing here changes how connections
are served. Still open from the list: the append-only log's global mutex
and the remaining allocations in the protocol reader. Running a pipeline's
commands for one shard under one lock was tried and dropped; see
[On a Linux server](#on-a-linux-server-and-a-change-that-did-not-help-2026-12-02).

## On a Linux server, and a change that did not help (2026-12-02)

The same `scripts/bench-compare.sh` run, three rounds per variant, on a
4-core, 8-thread Intel Core i7-4790 desktop with Ubuntu (kernel 6.8), Redis
8.4.8 in Docker. The server ran on cores 0 and 1 and the load tool on cores
2 and 3, each with its hyperthread pair, so they shared no core. Other
services on that machine (a MongoDB replica set and ClickHouse) used about
1.7 cores throughout. The variants took turns, so that load hit each of them
alike, but treat differences under about 5% as noise.

Thousands of operations per second, median of three runs:

| Load | Command | DistCache | With pipeline batching | Redis 8.4.8 |
|---|---|---:|---:|---:|
| 50 clients, no pipelining | GET | 254 | 246 | 194 |
| | SET | 240 | 240 | 185 |
| 50 clients, 16 per batch | GET | 1228 | 1168 | 1114 |
| | SET | 988 | 961 | 900 |
| 500 clients, 16 per batch | GET | 1181 | 1117 | 953 |
| | SET | 964 | 906 | 846 |
| Many keys, 16 per batch | HSET | 819 | 798 | 829 |
| | SADD | 824 | 792 | 736 |
| | ZADD | 510 | 474 | 558 |
| One key, 16 per batch | SADD | 753 | 545 | 819 |
| | ZADD | 157 | 166 | 260 |
| One key, no pipelining | ZADD | 151 | 155 | 130 |

On this machine the build from the previous round is ahead of Redis on
`SET` and `GET` with and without pipelining, by 1.1 to 1.3 times, and on
`SADD` over many keys. Redis is still ahead on writes to one hot key (by up
to 1.65 times for `ZADD`) and on `ZADD` over many keys.

"With pipeline batching" kept a client's shard locks from one pipelined
command to the next when both needed the same shards, to save the hand-off
on a hot key. It made things worse: 28% slower on `SADD` to one key, 3 to 7%
slower elsewhere, and only 6% faster on `ZADD` to one key. The likely reason
is that holding a hot shard for several commands makes the other clients
wait long enough to park, and waking them costs more than the hand-offs it
saved; the per-command check for a buffered next command costs the rest.
The change was not kept.

## Several nodes in Docker (2026-12-02)

`scripts/bench-cluster.sh` on the same i7-4790, one container per node,
three rounds, medians. All server containers shared four hardware threads
(cores 0 and 1 with their hyperthreads) and `redis-benchmark` 8.4.8 ran on
the other four, so every setup had the same CPU budget. The numbers show
how each setup uses one machine's CPUs, not what separate machines would do.
`redis-benchmark` drove every variant because it can talk to Redis Cluster.
Setting `REPLICA_CPUS` puts the replicas on their own CPUs instead, with the
master alone on `SERVER_CPUS`; the tables here used the default, shared CPUs.
Raw output:
[2026-12-02-linux-i7-4790-multi-node.md](../bench/results/2026-12-02-linux-i7-4790-multi-node.md).

**One DistCache node against Redis Cluster.** DistCache has no cluster mode
yet. Thousands of operations per second:

| Load | Command | DistCache, 1 node | Redis, 1 node | Redis Cluster, 3 masters | Redis Cluster, 5 masters |
|---|---|---:|---:|---:|---:|
| 50 clients | `SET` | 177 | 145 | 178 | 200 |
| 50 clients | `GET` | 200 | 160 | 200 | 200 |
| 50 clients, pipeline 16 | `SET` | 923 | 856 | 1,333 | 1,499 |
| 50 clients, pipeline 16 | `GET` | 1,091 | 999 | 1,713 | 1,999 |
| 500 clients, pipeline 16 | `SET` | 922 | 798 | 1,495 | 1,496 |
| 500 clients, pipeline 16 | `GET` | 1,089 | 921 | 1,708 | 1,993 |

- One DistCache node is 1.08 to 1.18 times one Redis node with pipelining.
- Redis Cluster spread over the same four threads is ahead of one
  DistCache node: 1.4 to 1.6 times with 3 masters, 1.6 to 1.8 times with 5.
  Several single-threaded Redis processes use those threads better than one
  DistCache process does.
- Without pipelining every setup stops near 200,000 operations per second,
  which looks like the limit of the load tool at 50 clients rather than of
  the servers, so those rows do not separate them.

**One master with replicas.** The master takes the writes; for reads,
every node serves its own 50 clients at once and the rates are added up.
Thousands of operations per second:

| Nodes | `SET` on the master, pipeline 16: DistCache / Redis | `SET`, no pipelining: DistCache / Redis | `GET` on all nodes, pipeline 16: DistCache / Redis | Replicas caught up after a burst: DistCache / Redis |
|---|---:|---:|---:|---:|
| 1 (no replicas) | 889 / 888 | 145 / 133 | 1,032 / 1,070 | — |
| 3 (2 replicas) | 228 / 666 | 100 / 114 | 1,155 / 2,108 | 7 ms / 6 ms |
| 5 (4 replicas) | 135 / 421 | 80 / 107 | 1,085 / 2,464 | 13 ms / 12 ms |

- **Feeding replicas costs DistCache far more than Redis.** With pipelined
  writes the DistCache master keeps 26% of its single-node rate with 2
  replicas and 15% with 4; Redis keeps 75% and 47%. The replicas themselves
  keep up: both servers have them caught up within about 13 ms of a burst.
  The likely cause is how the master hands its write stream to the replica
  connections; it is the first thing to look at next.
- **Reads do not scale with more DistCache nodes on the same CPUs.** Each
  Redis node adds one busy thread, so 3 and 5 Redis nodes serve 2.0 and 2.3
  times the reads of one. Each DistCache node already spreads over all four
  threads, so more nodes only share them: 1.0 to 1.1 times. On the same four
  threads, 3 or 5 Redis processes served about twice the reads of 3 or 5
  DistCache processes, so DistCache spends more CPU per `GET` than Redis.

These runs say DistCache's advantage today is one node against one Redis
node, and isolation from slow commands. Against several Redis processes on
the same machine, or with replicas attached, Redis is ahead.

**Replica fan-out baseline (2026-12-04).** Before changing how the master
feeds its replicas, the same setup measured where the cost sits, on
4633442. Two new modes help: null replicas (`REPLICA_MODE=null`) are
connections from `distcache-bench` that take the stream and throw it away,
so only the master's sending cost shows; the apply probe streams 2,000,000
`SET`s into one node acting as a replica, on one hyperthread. Raw output is in
[2026-12-04-linux-i7-4790-replica-baseline.md](../bench/results/2026-12-04-linux-i7-4790-replica-baseline.md).
Thousands of operations per second, median of three runs:

| Nodes | `SET` on the master, pipeline 16, real replicas: DistCache / Redis | Same, null replicas: DistCache / Redis | Replicas caught up after a burst: DistCache / Redis |
|---|---:|---:|---:|
| 1 (no replicas) | 1,000 / 888 | 1,000 / 888 | — |
| 2 (1 replica) | 470 / 615 | 500 / 727 | 1,229 ms / 3 ms |
| 3 (2 replicas) | 258 / 615 | 400 / 666 | 6 ms / 6 ms |
| 5 (4 replicas) | 154 / 421 | 296 / 666 | 12 ms / 12 ms |

| One node, no replicas, `SET` pipeline 16 | DistCache | Redis |
|---|---:|---:|
| 1 hyperthread | 444 | 888 |
| 2 hyperthreads | 800 | 888 |
| 4 hyperthreads | 1,000 | 800 |

| Replica applying a streamed `SET` load, one hyperthread | DistCache | Redis |
|---|---:|---:|
| Commands per second | 522,000 | 1,449,000 |

- **The master's own sending is most of the cost.** With null replicas,
  which do no work, DistCache still falls to 50%, 40% and 30% of its
  single-node rate with 1, 2 and 4 replicas; Redis keeps 82%, 75% and 75%.
- **One replica took 1.2 s to catch up after a burst**, against 3 ms for
  Redis, in all three runs; with 2 and 4 replicas both servers took the same
  6 and 12 ms. This is not explained yet.
- **A DistCache replica applies the stream at 0.36 times Redis's rate** on
  one hyperthread. Applying is single-threaded on a replica, so this caps
  how fast any master can be followed.
- The 1,000 thousand at four hyperthreads appears in every run and may be
  the limit of the load tool rather than the server.

## Hash, set and sorted-set writes (2026-12-03)

The same Linux box, setup and `scripts/bench-compare.sh` command as
[On a Linux server](#on-a-linux-server-and-a-change-that-did-not-help-2026-12-02),
three rounds per variant; treat differences under about 5% as noise. Raw
output, including every intermediate run, is in
[2026-12-03-linux-i7-4790-collection-writes.md](../bench/results/2026-12-03-linux-i7-4790-collection-writes.md).

Thousands of operations per second, median of three runs:

| Load | Command | Before (master) | After | Redis 8.4.8 |
|---|---|---:|---:|---:|
| 50 clients, no pipelining | GET | 251 | 252 | 193 |
| | SET | 228 | 244 | 179 |
| 50 clients, 16 per batch | GET | 1225 | 1519 | 1125 |
| | SET | 966 | 1201 | 939 |
| 500 clients, 16 per batch | GET | 1173 | 1546 | 1058 |
| | SET | 979 | 1208 | 852 |
| Many keys, 16 per batch | HSET | 818 | 971 | 839 |
| | SADD | 803 | 944 | 766 |
| | ZADD | 506 | 758 | 570 |
| One key, 16 per batch | SADD | 674 | 852 | 855 |
| | ZADD | 156 | 334 | 264 |
| One key, no pipelining | ZADD | 155 | 201 | 134 |

After these changes DistCache is ahead of Redis on every cell of this
table except `SADD` to one key, where the two are level. `ZADD` to one key
went from 0.59 to 1.27 times Redis, `ZADD` over many keys from 0.89 to 1.33
times, and `HSET` over many keys from 0.97 to 1.16 times. In this run
master's `SADD` to one key measured 674, lower than the 740 to 753 of the
earlier runs.

What changed, each measured against the step before it:

- **Sorted sets are an order-statistic B+tree** instead of a skiplist:
  leaves of up to 64 score-member pairs, per-child counts for ranks, and a
  single leaf without a map for sets of up to 64 members. Alone, it took
  `ZADD` to one key from 163 to 263 and over many keys from 493 to 590.
- **SADD and ZADD stop allocating per argument**: an existing member is
  looked up without copying it, ZADD's options are parsed without
  allocating, and integer scores take a fast path. `ZADD` to one key 260
  to 301; the rest unchanged.
- **Each connection reuses its command context** instead of allocating one
  per command: 16 to 29% on every pipelined cell (for example `GET` 1239 to
  1578, `ZADD` over many keys 645 to 737).
- **Hashes of up to 128 fields are two slices** (fields and values in
  insertion order, found by scanning a small array of field hashes, like a
  Redis listpack), with a map index only past 128 fields. Throughput was
  neutral (`HSET` over many keys 981 to 1005); it was kept for memory: after
  the many-keys `HSET` load the server's RSS fell from 164.5 MB to 75.7 MB
  (Redis: 22.3 MB).

Tried and dropped:

- **Cache-line padding** between shards and around the per-command
  statistics: no cell moved by more than 3%, and `SADD` to one key went
  from 756 to 732. Removed.
- **Spinning less or more on a busy shard lock** (4 or 48 yields before
  parking instead of 16): 4 made `ZADD` to one key 9% slower; 48 changed
  nothing. Not kept.

On one hot key both `SADD` and `ZADD` are now bound by the shard lock: the
lock is held for about 60 to 80% of the time, and the clients waiting for
it spend a fifth of the CPU spinning. Going clearly past Redis there needs
a different lock or having the lock holder run the commands others have
queued, not faster data structures. Go's memory use stays 3 to 4 times
Redis's on these loads (run 4 in the raw file).

## Combining writes on a busy shard (2026-12-03)

The same Linux box, setup and `scripts/bench-compare.sh` command as
[Hash, set and sorted-set writes](#hash-set-and-sorted-set-writes-2026-12-03),
three rounds per variant; the machine's load average was 0.23 just before
the run. Raw output:
[2026-12-03-linux-i7-4790-combining.md](../bench/results/2026-12-03-linux-i7-4790-combining.md).

**Where the time went.** A CPU profile on the development Mac (8 cores, the
server and load tool unpinned) of `ZADD` to one key (50 clients, 16 per
batch) showed the command itself, tree insert and member lookup, at
about 2% of the CPU. Most of the rest was goroutines parking on the shard
lock and being woken again, and the scheduler's own lock taken by the
yield-and-retry loop in front of it. With the yields removed, the work done
under the lock came to about 1.2 µs per command, enough for about 800,000
commands a second, yet the server ran about 260,000 and used 2.3 of 8
cores: the lock was idle two thirds of the time, because every release had
to wake the next owner and get it scheduled before the next command could
start.

**The change.** A write to a single shard that cannot block no longer waits
for that shard's lock when the shard is busy. It pushes itself onto the
shard's queue; the goroutine that finds the queue empty takes the lock and
runs the queued commands back to back, in arrival order, waking each client
as its command finishes. The wake-ups now overlap with the next command
instead of standing between two of them. After 64 commands the combiner
releases the lock and passes its role to the oldest waiting client, so
commands over several shards, readers and whole-keyspace operations
(`FLUSHALL`, snapshots, AOF rewrite) get the shard between batches, and no
client waits for more than one batch of others. `MULTI`/`EXEC`, scripts,
blocking commands, reads and commands over several shards keep the ordinary
lock.

Thousands of operations per second, median of three runs:

| Load | Command | Before (master) | Combining | Redis 8.4.8 |
|---|---|---:|---:|---:|
| 50 clients, no pipelining | GET | 277 | 270 | 199 |
| | SET | 250 | 247 | 189 |
| 50 clients, 16 per batch | GET | 1622 | 1584 | 1140 |
| | SET | 1218 | 1210 | 964 |
| 500 clients, 16 per batch | GET | 1516 | 1532 | 1060 |
| | SET | 1244 | 1211 | 882 |
| Many keys, 16 per batch | HSET | 1025 | 1002 | 869 |
| | SADD | 967 | 950 | 765 |
| | ZADD | 750 | 769 | 584 |
| One key, 16 per batch | SADD | 840 | 838 | 866 |
| | ZADD | 338 | 419 | 284 |
| One key, no pipelining | ZADD | 207 | 236 | 135 |

- `ZADD` to one key: 24% faster with pipelining (338 to 419, from 1.19 to
  1.48 times Redis) and 14% without (207 to 236, 1.75 times Redis).
- Every other cell moved by 3% or less, within this setup's noise.
- `SADD` to one key did not move (840 to 838) and stays level with Redis
  (0.97 times). On the development Mac the same change made it about 20%
faster, so
  what holds it back on this server is not yet known.

Also tried in this round, before combining, on the development Mac only: no yields at
all before parking (`ZADD` to one key 17% faster, `SADD` to one key 5%
slower) and spinning without ever parking (both slower: the spinning
clients took the CPUs the lock holder needed). Neither was kept.

## Replica fan-out phase 1 (2026-12-07)

Phase 1 changed how the master feeds its replicas. Each write is encoded once
into one shared stream. Each replica has its own goroutine that reads the
stream from its own position and writes to its socket. Encoding now happens
outside the propagation lock. Before this, the master copied every write into
every replica's buffer. The setup is the same Linux box, image and Redis as the
[baseline](#several-nodes-in-docker-2026-12-02). Every binary was built from a
clean checkout of 4633442 (before) and bbf6b8e (phase 1). Raw output:
[2026-12-07-linux-i7-4790-replica-phase1.md](../bench/results/2026-12-07-linux-i7-4790-replica-phase1.md).

| Check | Target | Measured | Result |
|---|---|---|---|
| No replicas, AOF off, 12 commands × loads | at least 0.97 times before | 0.99 to 1.02 times | pass |
| No replicas, `appendfsync everysec` | at least 0.97 times before | 0.98 to 1.34 times; writes 6 to 34% faster | pass |
| `SET` pipeline 16 with 4 null replicas | at least 90% of no replicas | 79 to 80% | **fail** |
| `SET` pipeline 16 p99 with 2 and 4 replicas | at most 1.5 times no replicas | 3.3 and 7.9 times | **fail** |
| Replicas caught up after a burst | at most Redis + 2 ms | 2,293 ms (2 replicas) and 566 ms (4) against 6 and 12 ms | **fail** |
| One replica paused (`SIGSTOP`), 4 attached | it is dropped and the others keep up | dropped at the hard limit; the other 3 at the master's offset; it resynced after `SIGCONT` | pass |
| Same, master memory added by the paused replica | at most 282 MB (hard limit + 10%) | 260 and 258 MB | pass |
| Crash tests, 3 times | every acknowledged write kept | all passed, including with replicas | pass |

`SET` on the master, pipeline 16, thousands per second, median of three runs:

| Nodes | Real replicas: before / phase 1 / Redis | Null replicas: before / phase 1 / Redis |
|---|---:|---:|
| 1 (no replicas) | 1,000 / 1,000 / 888 | 1,000 / 1,000 / 888 |
| 3 (2 replicas) | 258 / 470 / 615 | 400 / — / 666 |
| 5 (4 replicas) | 154 / 205 / 421 | 296 / 800 / 666 |

- **With null replicas DistCache now runs 2.7 times faster than before and
  ahead of Redis** (800 against 666 thousand). Before, it was at 296 thousand.
- **With real replicas it gained 1.8 times (2 replicas) and 1.3 times (4) but
  is still behind Redis**, at 0.77 and 0.49 times. This setup flatters
  Redis. Every replica container is pinned to the same four hyperthreads as
  the master. A DistCache replica uses all four and competes with its master
  for them, while a Redis replica uses one. Replicas on other machines would
  not compete like this; that was not measured.
- These runs took about 2 s each. `redis-benchmark` with `--threads` ends a
  run on a 250 ms tick (2,000,000 / 999,500 = 2.001 s, 2,000,000 / 799,680 =
  2.501 s), so these figures move in steps of up to 12%. The null-replica
  check was therefore rerun with 10,000,000 `SET`s per run:

| Null replicas | `SET` pipeline 16 (three runs) | Ratio | Master CPU per `SET` |
|---|---:|---:|---:|
| 0 | 1,080,964 / 1,080,964 / 1,080,847 | 1.00 | 3.60 µs |
| 1 | 930,146 / 930,146 / 930,060 | 0.86 | 4.19 µs |
| 4 | 850,919 / 869,414 / 850,919 | 0.79 to 0.80 | 4.54 µs |

**Why the three checks fail.**

- *Null replicas, 80%.* The cost is mostly fixed, not per replica. Once
  anything reads the stream, each write takes the one propagation lock
  while still holding its shard lock. The first reader costs 14% (0.59 µs of
  master CPU per `SET`). Each further replica costs about 3% (0.12 µs) for
  its socket writes. A mutex profile of the 4-replica run put 30.5% of lock
  waiting on the propagation lock. The other 69% was on shard locks, which
  writers hold while they queue for the propagation lock. Phase 1 kept this
  lock by design. Removing it from the write path is the phase 2 decision.
- *p99, 3.3 and 7.9 times.* Partly the same queue: a write that waits for
  the propagation lock keeps its shard locked, so the next write to that
  shard waits too. Partly the shared CPUs described above.
- *Catch-up, seconds against milliseconds.* A replica applies the stream on
  one connection, at about 300,000 `SET`s a second, the same rate as one
  DistCache client pipelining 16. The master accepts writes from 50 clients
  faster than that, so a replica falls behind during a burst and finishes
  late. A Redis master is single-threaded and never outruns its replica.
  This also explains the 1.2 s catch-up the baseline left open. Sending
  faster cannot fix it; the replica must apply in parallel (phase 2).

**`WAIT`.** `SET` then `WAIT 1 0` on one connection, 20,000 times,
microseconds, median and p99 of each run's latencies, three runs:

| Replicas | DistCache before the fix | DistCache with the fix | Redis, first session / second session |
|---|---:|---:|---:|
| 2 | 6,414 / 6,759 | 1,263 / 1,734 | 115 / 178 ; 131 / 541 |
| 4 | 5,765 / 7,213 | 311 / 1,636 | 141 / 203 ; 149 / 481 |

Before the fix, `WAIT` checked the replicas' acknowledgements every 5 ms,
so it always took 5 to 7 ms. This was older than the fan-out work. Now an
acknowledgement wakes `WAIT` directly (f384a11). With 4 replicas the median
is 0.3 ms, about 2 times Redis. With 2 replicas two of three runs had a
median of 1.27 ms and the third 0.39 ms; the 1.27 ms runs are not explained
yet. The runs with the fix were taken while other projects' containers kept
the machine's load average at 10 to 15. Redis's p99 rose in the same
session (178 to 541 µs with 2 replicas), so the p99 figures in the second
session are less reliable than the medians.

**Paused replica, memory.** The master's container memory was sampled every
0.5 s during a burst of 1,500,000 1 KiB `SET`s with 4 replicas. In each
round, one run paused a replica and one control run paused none. The
paused replica's runs grew by 428 and 453 MB. The control runs grew by 168
and 195 MB: Go's heap headroom and socket buffers. The difference, 260 and
258 MB, is what the paused replica held before it was dropped at its
256 MB hard limit.

The microbenchmark of the propagation call alone (no sockets) on this
machine: 171 ns with no readers, 210 ns with 1, 268 ns with 2, 289 ns with
4 and 327 ns with 8 (medians of 5). Cost grows with readers but far slower
than one copy per replica.

## Limits of these numbers

- One machine, one run per cell, load tool and servers sharing CPUs. A
  dedicated load generator on a second machine would be fairer to both.
- Three-byte values and uniform random keys. Large values, hot keys and
  mixed workloads were not measured.
- Persistence was off. With `appendonly yes` both servers slow down.
- Latency is measured per pipeline batch from the moment it is sent, so
  stalls are under-reported for both servers (a closed-loop load tool does
  not issue the requests it would have sent during a stall).
- Redis ran inside the same VM from the official image; DistCache was built
  with Go 1.27.3 for linux/arm64.
