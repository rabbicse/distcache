# Benchmarks: DistCache and Redis

Measured against Redis 8.4.8, and from 2026-12-16 also against Redis
8.12.2 (the race and the GloVe vector run). The raw result files are in
[bench/results](../bench/results/); every number here comes from them.

## The short answer

As of 2026-12-11, on a Linux server with the load tool on separate cores
([one node and vector search](#full-run-with-vector-search-2026-12-11-557dfe8);
replicas, clusters and slow commands are from
[2026-12-10](#everything-re-measured-2026-12-10)):

- **Vector search:** on 100,000 vectors DistCache loads 1.5 times as fast as
  Redis and answers 1.6 to 1.9 times as many searches per second, at the same
  recall.
- **One node, against Redis in its default configuration:** DistCache is
  1.3 to 1.9 times faster on the twelve `GET`, `SET` and collection-write
  loads. `EVAL` and pipelined `XADD` are slower than Redis.
- **Against Redis with `--io-threads 4`:** of 60 measurements without
  persistence, DistCache is ahead on 15, level (within 2%) on 4 and behind
  on 41.
- **With 10,000 clients:** DistCache has the lowest p99 latency, is level with
  Redis with I/O threads on throughput without pipelining and ahead with it,
  and uses 2.1 times its memory.
- **With replicas:** Redis is ahead once there are two or more, because a
  DistCache replica applies writes more slowly. Redis also serves more reads
  across replicas.
- **Against Redis Cluster:** with 3 or 5 masters on the same cores it beats
  one DistCache node. A DistCache cluster (3 primaries, 3 replicas) measured
  against Redis Cluster on 2026-12-11 is behind on most loads
  ([details](#distcache-cluster-against-redis-cluster-2026-12-11)).
- **When one client runs a slow command:** Redis stops serving everyone else
  until it finishes; DistCache keeps going.

The sections below are in the order the work happened, starting with the
first measurement on 2026-11-23 (an Apple M1, where Redis was well ahead on
pipelined writes).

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
[Guide 10](guides/10-benchmarking.md) walks through every script on a Linux
machine and turns the output into a report with charts. In short:

```sh
make bench                                          # DistCache vs redis-server on PATH
scripts/bench-compare.sh new=HEAD redis redis-io    # side by side, in Docker
scripts/bench-cluster.sh                            # replicas and Redis Cluster
scripts/bench-slow-command.sh                       # one slow command vs everyone else
go run ./src/cmd/vectorbench -addr 127.0.0.1:7390 -n 100000 -dim 384
```

`scripts/bench-compare.sh` builds each `label=ref` from that git ref. Run on
the Linux machine itself, it compiles with the local Go. With
`BENCH_SSH="ssh user@host"` it compiles on that host instead: the source of
each ref (`git archive`, or the working tree's files for `WORKTREE`) goes to
a new `/tmp/bench-compare.<time>.<pid>` directory there and is built in a
`golang:1.27` container, so the host's own Go version does not matter and
the machine you start it from does no build work. The Go build cache lives
in the Docker volume `distcache-gocache`, so repeat builds are quick. The
directory is left in place after the run. `BENCH_BUILD=local` keeps the old
behaviour (build here, copy the binaries over); `BENCH_BUILD=remote` is the
default whenever `BENCH_SSH` is set.

```sh
BENCH_SSH="ssh user@host" scripts/bench-compare.sh old=master new=HEAD redis
```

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

**One DistCache node against Redis Cluster.** DistCache had no cluster mode
when this was measured. Thousands of operations per second:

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

## Replica fan-out phases 2 and 4 (2026-12-08)

Phase 2 changed how a replica applies its master's stream. It counts the
bytes it reads instead of re-encoding each command (b267050). It reads and
parses on one goroutine and applies on another (1b97e32). A new setting,
`replica-apply-workers` (1 to 64, default 1), applies single-key writes on
per-shard workers (ec1dd15). Phase 4 changed the master. A write no longer
takes the propagation lock while it holds its shard locks. It pushes its
encoded unit onto a lock-free stack, and whoever holds the lock drains the
stack (319a850). An `ackGate` holds the reply to a write until its AOF bytes
reach the kernel with `appendfsync everysec` or `no`. A fix wave then stopped
the old applier before a master switch or promotion (ff9e3f5) and took the
inline `appendfsync always` path only with an open AOF (8b3a309).

The setup is the same Linux box, image and Redis as phase 1. Three builds were
measured: 1bcde0a is phase 1 ("old"), ae28e21 is phases 2 and 4 before the fix
wave ("new"), and 2ba3dcf is the branch head after it ("fixed"). Most checks
ran on ae28e21. T2, T5, T7 and the `everysec` check were run again on 2ba3dcf.
Other projects' containers were running on the host. Its 1-minute load
average was 0.39 to 8.88 across the runs. Raw output:
[2026-12-08-linux-i7-4790-replica-phase2.md](../bench/results/2026-12-08-linux-i7-4790-replica-phase2.md).

| Check | Target | Measured | Result |
|---|---|---|---|
| No replicas, AOF off, 12 cells (ae28e21) | at least 0.97 times old | 1.00 to 1.04 times | pass |
| No replicas, `appendfsync everysec` (ae28e21) | at least 0.97 times old | 0.956 to 1.04 times; P16 c50 `SET` 0.956 | **fail** |
| Same, rerun (2ba3dcf) | at least 0.97 times old | 0.975 to 1.06 times | pass |
| Microbenchmarks (ae28e21) | allocs/op unchanged, ns/op within 5% | allocs/op equal or lower everywhere; ns/op within +4.2% except storage `BenchmarkSet`, +46.7% in one run and −0.5% in a ×10 rerun | pass |
| T2: `SET` P16 with 1 and 4 null replicas (2ba3dcf) | at least 90% of no replicas | 82.9% and 77.2% | **fail** |
| T3: `SET` P16 p99, 2 and 4 replicas, shared CPUs (ae28e21) | at most 1.5 times no replicas | 3.81 and 6.76 times (1 worker); 4.07 and 6.72 (4 workers) | **fail** |
| T3, replicas on their own CPUs (ae28e21) | at most 1.5 times no replicas | 1.23 and 1.07 times (1 worker); 1.20 and 1.11 (4 workers) | pass |
| T5: replica apply rate, 4 CPUs, 4 workers (ae28e21) | at least 2 times phase 1 on the same CPUs | 2.79 times | pass |
| T5: same, 1 worker, the default (ae28e21) | at least 2 times phase 1 on the same CPUs | 1.80 times | **fail** |
| T6: catch-up after a burst, shared CPUs (ae28e21) | at most Redis + 2 ms | 1 worker: 6 against 6 ms (2 replicas), 12 against 12 ms (4); 4 workers: 6 against 6 ms, 15 against 12 ms | pass with 1 worker; **fail** with 4 workers at 4 replicas |
| T6, replicas on their own CPUs (ae28e21) | at most Redis + 2 ms | 1 worker: 252 against 8 ms, 5,273 against 2,521 ms; 4 workers: 521 against 6 ms, 6,022 against 2,312 ms | **fail** |
| T7: one of 4 replicas paused, behaviour (ae28e21, 2ba3dcf) | it is dropped and the others keep up | dropped; the other 3 at the master's offset; it resynced after `SIGCONT` | pass |
| T7: master memory added by the paused replica (ae28e21) | at most 281.6 MiB (256 MiB hard limit + 10%) | 296.3 MiB, one round | **fail** |
| Same (2ba3dcf) | at most 281.6 MiB | 220.7 and 228.6 MiB, two rounds | pass |
| Crash and replication e2e, 3 times (ae28e21) | every acknowledged write kept | all passed; `TestPartialResyncAfterReplicaRestart` skipped itself each time (known bug B27) | pass |
| T1: DistCache at least Redis, shared CPUs (ae28e21) | reported only | P16: 0.66 and 0.68 times Redis; P1: 0.99 and 0.88 times (2 and 4 replicas, 1 worker) | reported |

T1, T3 and T6 ran only on ae28e21. The fix wave changed the replica's apply
code. The T5 rerun shows that 2ba3dcf applies at the same rate. The crash
tests and the AOF-off comparison were not rerun on 2ba3dcf.

`SET` on the master, pipeline 16, median of three runs. Each cell is
DistCache / Redis from the same session. "Shared": the replicas use the
master's CPUs 0,1,4,5. "Split": master on CPUs 0,4, replicas on 1,5.

| CPUs, nodes | old | new, 1 worker | new, 4 workers |
|---|---:|---:|---:|
| shared, 1 (no replicas) | 999,500 / 888,494 | 1,142,204 / 888,494 | 1,142,204 / 888,494 |
| shared, 3 (2 replicas) | 470,478 / 615,006 | 444,247 / 665,779 | 420,787 / 614,817 |
| shared, 5 (4 replicas) | 210,349 / 420,433 | 275,596 / 399,521 | 266,383 / 420,345 |
| split, 1 | 533,191 / 888,494 | 571,265 / 799,680 | 600,420 / 799,680 |
| split, 3 | 499,875 / 666,222 | 470,478 / 666,001 | 470,478 / 666,001 |
| split, 5 | 499,750 / 614,817 | 499,875 / 666,001 | 499,875 / 614,817 |

`SET` pipeline 1, same layout:

| CPUs, nodes | old | new, 1 worker | new, 4 workers |
|---|---:|---:|---:|
| shared, 1 | 145,402 / 133,289 | 145,402 / 133,289 | 133,289 / 123,039 |
| shared, 3 | 114,253 / 114,253 | 114,220 / 114,253 | 106,638 / 106,638 |
| shared, 5 | 94,096 / 106,638 | 94,096 / 106,638 | 94,096 / 106,610 |
| split, 1 | 106,638 / 133,289 | 106,638 / 133,289 | 106,638 / 133,289 |
| split, 3 | 84,193 / 114,253 | 84,193 / 114,220 | 79,984 / 123,039 |
| split, 5 | 79,984 / 106,638 | 79,984 / 114,253 | 80,000 / 114,253 |

With 4 replicas on shared CPUs the new build is 1.31 times old at P16. With
2 replicas it is lower than old: 444,247 against 470,478 (0.944 times). The
P16 runs are 2,000,000 `SET`s and end on the 250 ms tick described in phase
1: 4.502 s against 4.251 s, one step apart.

`SET` pipeline 16 p99 on the master, ms, median of the three runs' p99, and
the ratio to the same build's 1-node p99:

| CPUs, nodes | old | new, 1 worker | new, 4 workers |
|---|---:|---:|---:|
| shared, 1 | 3.343 | 3.135 | 3.143 |
| shared, 3 | 10.975 (3.28×) | 11.967 (3.81×) | 12.815 (4.07×) |
| shared, 5 | 24.895 (7.44×) | 21.215 (6.76×) | 21.151 (6.72×) |
| split, 1 | 6.255 | 5.791 | 5.679 |
| split, 3 | 6.463 (1.03×) | 7.135 (1.23×) | 6.855 (1.20×) |
| split, 5 | 6.135 (0.98×) | 6.199 (1.07×) | 6.311 (1.11×) |

Catch-up after the burst, ms, median of three, DistCache / Redis:

| CPUs, nodes | old | new, 1 worker | new, 4 workers |
|---|---:|---:|---:|
| shared, 3 | 2,241 / 6 | 6 / 6 | 6 / 6 |
| shared, 5 | 449 / 12 | 12 / 12 | 15 / 12 |
| split, 3 | 3,391 / 7 | 252 / 8 | 521 / 6 |
| split, 5 | 11,533 / 2,326 | 5,273 / 2,521 | 6,022 / 2,312 |

Null replicas (T2), 10,000,000 `SET`s per run, pipeline 16, 50 clients,
median of three runs, ratio to the same build's 0-replica rate, and master
CPU per `SET`:

| Null replicas | old (1bcde0a) | new (ae28e21) | fixed (2ba3dcf) |
|---|---:|---:|---:|
| 0 | 1,080,964, 1.000, 3.619 µs | 1,142,726, 1.000, 3.368 µs | 1,176,332, 1.000, 3.340 µs |
| 1 | 930,146, 0.860, 4.211 µs | 974,849, 0.853, 4.053 µs | 975,419, 0.829, 4.047 µs |
| 4 | 850,919, 0.787, 4.540 µs | 888,810, 0.777, 4.360 µs | 908,926, 0.772, 4.357 µs |

Replica apply probe (T5), `SET`s applied per second by one replica, median
of three runs, old and new alternating in one session:

| Replica CPUs, workers | old (1bcde0a) | new (ae28e21) | new / old |
|---|---:|---:|---:|
| 1 CPU, 1 worker | 530,631 | 873,025 | 1.64 |
| 4 CPUs, 1 worker | 579,763 | 1,048,364 | 1.80 |
| 4 CPUs, 4 workers | 579,763 (phase 1 has no workers) | 1,619,803 | 2.79 |

The 2.79 is the median of the three 4-CPU, 4-worker runs on ae28e21
(1,619,803) divided by the median of the three 4-CPU runs on 1bcde0a
(579,763). Redis's replica applied 1,444,470 to 1,521,921 `SET`s a second in
the same runs. In the rerun, 2ba3dcf applied 873,673 (1 CPU) and 1,628,841
(4 CPUs, 4 workers) against ae28e21's 875,803 and 1,629,787 in that session.

**Why the checks fail.**

- *Null replicas, 77%.* The master is out of CPU. With 0, 1 and 4 null
  replicas it used 3.92, 3.94 and 3.96 of its 4 CPUs (CPU time over run
  time). A `SET` costs 3.340, 4.047 and 4.357 µs of master CPU. The CPU
  ratios, 0.825 and 0.766, are within 1% of the throughput ratios, 0.829
  and 0.772. In the CPU profile of the 4-replica run, `propagate` (encoding
  and pushing each unit) is 10.15% cumulative and the replica writers
  (`writev` to the replica sockets) 8.99%. The mutex profile recorded
  1.06 s of lock waiting in total, from the server's start to the end of
  the CPU profile. Unlocks of the propagation lock account for 26.98% of
  it and shard-lock unlocks for 70.26%. That is still above the 10%
  share the design's gate (§6.9) used. But waiting does not use CPU, and the
  CPUs were full. The remaining gap is the CPU the master spends encoding
  the stream and writing it to replica sockets. These runs end on
  `redis-benchmark`'s 250 ms tick, a step of 2 to 3% at this length. The
  0-replica rate of ae28e21 (1,142,726) and 2ba3dcf (1,176,332) differ by
  exactly one step, which is why ae28e21's ratios look better.
- *p99 with shared CPUs, 3.8 and 6.8 times.* It barely moved from phase 1:
  10.975 to 11.967 ms with 2 replicas, 24.895 to 21.215 ms with 4. With the
  replicas on their own CPUs the same build stays within 1.23 times. This
  points to the replicas competing with the master for its CPUs. The split
  ratio starts from a higher 0-replica p99, though: 5.791 ms, against
  3.135 ms, because the master has only 2 CPUs there.
- *Apply rate with 1 worker, 1.80 times.* A replica with the default
  setting applies 1,048,364 `SET`s a second on 4 CPUs. The 2 times needs
  `replica-apply-workers` above 1.
- *Catch-up with split CPUs.* With shared CPUs, the replicas now finish
  with Redis's: 6 against 6 ms and 12 against 12 ms with 1 worker. Phase 1
  took 2,241 and 449 ms in this session. With split CPUs they do not: 252 ms
  (runs 7, 252 and 291) and 5,273 ms. With 4 replicas on CPUs 1 and 5, Redis
  falls behind too, by 2,521 ms. The apply probe gives one replica 873,025
  `SET`s a second on one CPU. That is above the master's 470,478 with 2
  replicas, so the probe rate alone does not explain the split result. These
  files do not show the cause; it was not investigated. With only CPUs 1 and
  5 for the replicas, 4 workers made catch-up slower, not faster (521 and
  6,022 ms).
- *Catch-up with shared CPUs, 4 workers, 4 replicas: 15 against 12 ms.*
  The runs were 12, 15 and 15 ms; Redis's were 12, 12 and 18 ms. It misses
  the target by 1 ms.
- *`everysec`, 0.956 on ae28e21.* The P16 c50 `SET` cell's five runs were
  918, 927, 1,040, 1,060 and 1,071 thousand. On 2ba3dcf the same cell came
  out at 0.987 and every cell at 0.975 or more. The files cannot tell
  whether the fix wave or run-to-run noise moved it.
- *Paused replica memory, 296.3 MiB on ae28e21.* That build had one round.
  Its paused run grew by 442.6 MB and its control by 131.9 MB. On 2ba3dcf
  the paused runs grew by 342.7 and 360.3 MB and the controls by 111.4 and
  120.6 MB. The files do not show whether a code change or variation between
  runs made the difference. Note on units: phase 1's 260 and 258 "MB" were
  decimal megabytes (247.6 and 246.3 MiB). They pass in either unit.

**`replica-apply-workers` above 1 changes the ordering guarantee.** With the
default, 1, a replica applies commands in exactly the master's order, as
Redis does. With more workers, each key (each shard) still changes in the
master's order. Across shards, within one batch of at most 256 KiB of
stream, a client reading the replica may see a later write before an
earlier one. At every batch boundary the replica's data equals the master's
at that offset. Offsets, `WAIT`, the replica's own replicas and its AOF see
only whole batches. The [deployment guide](guides/03-deployment.md) lists
what this means for readers of the replica.

**`WAIT`.** `SET` then `WAIT 1 0` on one connection, 20,000 times, ae28e21,
microseconds, median of three runs:

| Replicas | DistCache p50 / p99 | Redis p50 / p99 |
|---|---:|---:|
| 2 | 389 / 1,484 | 111 / 146 |
| 4 | 273 / 1,391 | 136 / 175 |

Phase 1 had two of three 2-replica runs at a median of about 1.27 ms. Now all
three are between 387 and 393 µs. DistCache's median is still 3.5 times
Redis's with 2 replicas and 2.0 times with 4. Its p99 is 10.1 times
Redis's with 2 replicas and 7.9 times with 4.

**Microbenchmarks.** The propagation call alone now costs about the same
with any number of readers: 126.1 ns with none and 119.2 ns with 8, against
174.1 and 314.9 ns on 1bcde0a (medians of 5). `ReadCommand` dropped from 4
to 2 allocations and `Pipeline16` from 5 to 4. `ParallelHotKeySAdd` was
4.2% slower and `ParallelHotKeyZAdd` 2.8%. Storage `BenchmarkSet` came out
at 598.5 against 407.9 ns in the first run. Storage only gained
`ShardOfBytes` in this branch. A rerun of 10 alternating runs gave medians
of 537.05 (new) and 540.0 ns (old). Single runs ranged from 300.9 to
696.0 ns, so this machine cannot resolve 5% on that benchmark.

**Memory per key.** One server without replicas, 2,000,000 `SET`s over
1,000,000 keys, one run each. `used_memory` matched within 0.1% between
1bcde0a and 2ba3dcf. RSS on 2ba3dcf was 8.83% higher with 16 B values,
4.44% lower with 64 B values and 18.03% lower with 1 KiB values.

## Everything re-measured (2026-12-10)

DistCache af38e99 against Redis 8.4.8, on the Linux server (Intel Core
i7-4790, 4 cores, 8 threads, Ubuntu, Docker). Medians of three alternating
runs. Single-node runs pin the server to CPUs 0,1,4,5 and the load tool to
2,3,6,7. Raw output, with every run:
[2026-12-10-linux-i7-4790-full.md](../bench/results/2026-12-10-linux-i7-4790-full.md).

### One node

Thousands of operations per second; the ratio is against default Redis.

| Load | Command | Redis, default | Redis, `--io-threads 4` | DistCache |
|---|---|---:|---:|---:|
| P1, 50 clients | `GET` | 155 | 261 (1.69) | 235 (1.52) |
| P1, 50 clients | `SET` | 146 | 247 (1.68) | 203 (1.38) |
| P16, 50 clients | `GET` | 1,019 | 1,668 (1.64) | 1,476 (1.45) |
| P16, 50 clients | `SET` | 886 | 1,256 (1.42) | 1,156 (1.30) |
| P16, 500 clients | `GET` | 956 | 1,523 (1.59) | 1,474 (1.54) |
| P16, 500 clients | `SET` | 827 | 1,164 (1.41) | 1,155 (1.40) |
| P16, many keys | `HSET` | 794 | 1,193 (1.50) | 1,013 (1.28) |
| P16, many keys | `SADD` | 713 | 933 (1.31) | 936 (1.31) |
| P16, many keys | `ZADD` | 558 | 654 (1.17) | 727 (1.30) |
| P16, one key | `SADD` | 815 | 1,218 (1.49) | 842 (1.03) |
| P16, one key | `ZADD` | 276 | 309 (1.12) | 409 (1.48) |
| P1, one key | `ZADD` | 115 | 226 (1.97) | 200 (1.74) |

### One node, append-only file on (`appendfsync everysec`)

| Load | Command | Redis, default | DistCache | Ratio |
|---|---|---:|---:|---:|
| P1, 50 clients | `GET` | 157 | 234 | 1.49 |
| P1, 50 clients | `SET` | 134 | 165 | 1.24 |
| P16, 50 clients | `GET` | 1,024 | 1,452 | 1.42 |
| P16, 50 clients | `SET` | 643 | 927 | 1.44 |
| P16, 500 clients | `GET` | 958 | 1,471 | 1.53 |
| P16, 500 clients | `SET` | 624 | 933 | 1.50 |
| P16, many keys | `HSET` | 566 | 804 | 1.42 |
| P16, many keys | `SADD` | 542 | 759 | 1.40 |
| P16, many keys | `ZADD` | 421 | 630 | 1.50 |
| P16, one key | `SADD` | 710 | 731 | 1.03 |
| P16, one key | `ZADD` | 230 | 351 | 1.53 |
| P1, one key | `ZADD` | 103 | 169 | 1.63 |

### Replicas

`scripts/bench-cluster.sh`: one container per node, driven by
`redis-benchmark`. Cells are DistCache / Redis. `SET` goes to the master;
"`GET`, all nodes" is the total with every node serving its own clients.
Throughput is in thousands per second; catch-up is how long replicas take to
apply a burst of writes.

All nodes sharing CPUs 0,1,4,5:

| Replicas | `SET` P16 | `SET` P1 | `GET`, all nodes, P16 | Catch-up, ms |
|---:|---|---|---|---|
| 0 | 1,000 / 799 | 160 / 123 | 1,239 / 1,008 | |
| 1 | 666 / 615 | 114 / 107 | 1,339 / 1,745 | 386 / 3 |
| 2 | 421 / 500 | 107 / 100 | 1,372 / 2,022 | 6 / 6 |
| 4 | 267 / 420 | 84 / 94 | 1,301 / 2,192 | 12 / 11 |

The 386 ms catch-up with one replica showed in all three runs (385, 386,
471) and is not explained yet. With one or more replicas, Redis serves 1.3
to 1.7 times more `GET`s across all the nodes.

Master on one physical core (CPUs 0,4), replicas on another (1,5):

| Replicas | `SET` P16 | `SET` P1 | `GET`, all nodes, P16 | Catch-up, ms |
|---:|---|---|---|---|
| 0 | 571 / 800 | 94 / 123 | 727 / 1,021 | |
| 1 | 444 / 666 | 80 / 114 | 1,390 / 1,825 | 3 / 3 |
| 2 | 421 / 615 | 76 / 107 | 1,420 / 1,973 | 7 / 6 |
| 4 | 500 / 615 | 73 / 107 | 1,385 / 2,005 | 5,423 / 2,358 |

DistCache's lead needs more than one core: on one, Redis is ahead everywhere.

Replicas that only discard the stream and acknowledge it, which isolates
what feeding them costs the master:

| Replicas | `SET` P16 | `SET` P1 |
|---:|---|---|
| 0 | 1,000 / 800 | 160 / 123 |
| 1 | 888 / 666 | 123 / 107 |
| 2 | 888 / 666 | 123 / 107 |
| 4 | 800 / 615 | 123 / 107 |

Applying a stream of 2,000,000 `SET`s as a replica, on one hyperthread:
DistCache 883,000 per second, Redis 1,492,000. So feeding replicas is no
longer the bottleneck; applying the writes is.

With 4 replicas on shared CPUs, DistCache's master did 135,000 pipelined
`SET`s per second on 2026-12-02 and does 267,000 now.

### Against Redis Cluster

DistCache had no cluster mode when this was measured, so this compares one DistCache node with 1
Redis node and with Redis Cluster on the same CPUs. Thousands per second.

| Test | DistCache, 1 node | Redis, 1 node | Cluster, 3 masters | Cluster, 5 masters |
|---|---:|---:|---:|---:|
| `SET` P1 | 178 | 123 | 178 | 200 |
| `GET` P1 | 178 | 123 | 178 | 200 |
| `SET` P16 | 1,091 | 799 | 1,332 | 1,499 |
| `GET` P16 | 1,333 | 923 | 1,712 | 1,999 |
| `SET` P16, 500 clients | 1,088 | 748 | 1,329 | 1,495 |
| `GET` P16, 500 clients | 1,330 | 855 | 1,707 | 1,708 |

The unpipelined rows are probably limited by the load tool, since DistCache
and 3-master Cluster land on the same figure.

### One slow command

`scripts/bench-slow-command.sh` inside one container, without CPU pinning,
three runs.

| Server | Background | `GET` ops/s | `GET` median | `SET` ops/s | `SET` median |
|---|---|---:|---:|---:|---:|
| DistCache | none | 217,388 | 0.18 ms | 205,345 | 0.20 ms |
| DistCache | slow command loop | 186,684 | 0.22 ms | 31,031 | 0.12 ms |
| Redis | none | 102,340 | 0.46 ms | 99,312 | 0.47 ms |
| Redis | slow command loop | 712 | 69.6 ms | 714 | 69.4 ms |

DistCache's `SET` throughput falls to about a seventh while the loop runs,
with a low median: most writes are unaffected and the ones aimed at the
shards being read wait.

## One node re-measured (2026-12-11)

DistCache c285d5b, with the changes since 2026-12-10 aimed at the I/O-threads
gap: `SET` overwrites in place, less frequent garbage collection on a small
heap, a profile-guided build, and a pipeline of writes to one key running as
one batch. Same machine and method as the section above. Raw output:
[2026-12-11-linux-i7-4790.md](../bench/results/2026-12-11-linux-i7-4790.md).

### Persistence off

Thousands of operations per second.

| Load | Command | Redis, default | Redis, `--io-threads 4` | DistCache | DistCache ÷ I/O threads |
|---|---|---:|---:|---:|---:|
| P1, 50 clients | `GET` | 155 | 259 | 237 | 0.92 |
| P1, 50 clients | `SET` | 146 | 259 | 223 | 0.86 |
| P16, 50 clients | `GET` | 1,036 | 1,642 | 1,572 | 0.96 |
| P16, 50 clients | `SET` | 881 | 1,235 | 1,466 | 1.19 |
| P16, 500 clients | `GET` | 964 | 1,516 | 1,493 | 0.98 |
| P16, 500 clients | `SET` | 800 | 1,149 | 1,291 | 1.12 |
| P16, many keys | `HSET` | 798 | 1,185 | 1,013 | 0.85 |
| P16, many keys | `SADD` | 711 | 925 | 948 | 1.02 |
| P16, many keys | `ZADD` | 554 | 672 | 741 | 1.10 |
| P16, one key | `SADD` | 807 | 1,150 | 993 | 0.86 |
| P16, one key | `ZADD` | 270 | 307 | 397 | 1.29 |
| P1, one key | `ZADD` | 110 | 224 | 208 | 0.93 |

### Append-only file on (`appendfsync everysec`)

| Load | Command | Redis, default | Redis, `--io-threads 4` | DistCache | DistCache ÷ I/O threads |
|---|---|---:|---:|---:|---:|
| P1, 50 clients | `GET` | 152 | 249 | 226 | 0.91 |
| P1, 50 clients | `SET` | 133 | 234 | 166 | 0.71 |
| P16, 50 clients | `GET` | 1,041 | 1,622 | 1,527 | 0.94 |
| P16, 50 clients | `SET` | 628 | 753 | 1,112 | 1.48 |
| P16, 500 clients | `GET` | 941 | 1,489 | 1,490 | 1.00 |
| P16, 500 clients | `SET` | 596 | 723 | 1,093 | 1.51 |
| P16, many keys | `HSET` | 569 | 662 | 833 | 1.26 |
| P16, many keys | `SADD` | 529 | 625 | 794 | 1.27 |
| P16, many keys | `ZADD` | 425 | 464 | 642 | 1.38 |
| P16, one key | `SADD` | 690 | 920 | 818 | 0.89 |
| P16, one key | `ZADD` | 228 | 252 | 358 | 1.42 |
| P1, one key | `ZADD` | 102 | 197 | 173 | 0.88 |

### 10,000 clients

`CONNS=10000 scripts/bench-compare.sh`. Throughput is in thousands per
second; latency is the p99 of a request, or of a whole batch when pipelined.

| | Redis, default | Redis, `--io-threads 4` | DistCache |
|---|---:|---:|---:|
| `GET` | 87 | 173 | 178 |
| `SET` | 86 | 165 | 170 |
| `GET`, pipeline 16 | 820 | 1,220 | 1,395 |
| `SET`, pipeline 16 | 717 | 871 | 1,274 |
| `GET` p99, ms | 164 | 124 | 82 |
| `SET` p99, ms | 161 | 123 | 82 |
| `GET` p99, pipeline 16, ms | 330 | 162 | 149 |
| `SET` p99, pipeline 16, ms | 372 | 204 | 165 |
| Peak server memory, MB | 110 | 184 | 498 |

DistCache runs a goroutine with its own buffers for each connection, which is
the likely reason for the memory; it has not been profiled yet.

## Full run (2026-12-11)

DistCache fa9b361, every one-node benchmark in one run. Same machine as
below: server and load tool on separate cores, median of three. Raw output:
[2026-12-11-linux-i7-4790.md](../bench/results/2026-12-11-linux-i7-4790.md#full-run-at-fa9b361).
Throughput is in thousands of operations per second.

### Persistence off

| Load | Command | Redis, default | Redis, `--io-threads 4` | DistCache | DistCache ÷ I/O threads |
|---|---|---:|---:|---:|---:|
| P1, 50 clients | `GET` | 155 | 263 | 241 | 0.92 |
| P1, 50 clients | `SET` | 148 | 249 | 215 | 0.86 |
| P16, 50 clients | `GET` | 1,038 | 1,652 | 1,588 | 0.96 |
| P16, 50 clients | `SET` | 881 | 1,197 | 1,467 | 1.23 |
| P16, 500 clients | `GET` | 948 | 1,508 | 1,511 | 1.00 |
| P16, 500 clients | `SET` | 824 | 1,128 | 1,368 | 1.21 |
| P16, many keys | `HSET` | 792 | 1,184 | 1,016 | 0.86 |
| P16, many keys | `SADD` | 713 | 941 | 973 | 1.03 |
| P16, many keys | `ZADD` | 558 | 667 | 773 | 1.16 |
| P16, one key | `SADD` | 803 | 1,200 | 960 | 0.80 |
| P16, one key | `ZADD` | 274 | 310 | 400 | 1.29 |
| P1, one key | `ZADD` | 112 | 222 | 207 | 0.93 |

### Append-only file on (`appendfsync everysec`)

| Load | Command | Redis, default | Redis, `--io-threads 4` | DistCache | DistCache ÷ I/O threads |
|---|---|---:|---:|---:|---:|
| P1, 50 clients | `GET` | 152 | 264 | 223 | 0.84 |
| P1, 50 clients | `SET` | 132 | 238 | 169 | 0.71 |
| P16, 50 clients | `GET` | 1,020 | 1,647 | 1,567 | 0.95 |
| P16, 50 clients | `SET` | 647 | 729 | 1,128 | 1.55 |
| P16, 500 clients | `GET` | 951 | 1,520 | 1,517 | 1.00 |
| P16, 500 clients | `SET` | 613 | 719 | 1,119 | 1.56 |
| P16, many keys | `HSET` | 566 | 661 | 818 | 1.24 |
| P16, many keys | `SADD` | 533 | 615 | 797 | 1.30 |
| P16, many keys | `ZADD` | 422 | 464 | 664 | 1.43 |
| P16, one key | `SADD` | 696 | 914 | 868 | 0.95 |
| P16, one key | `ZADD` | 228 | 252 | 362 | 1.44 |
| P1, one key | `ZADD` | 103 | 191 | 171 | 0.90 |

With the append-only file on, DistCache is 1.25 to 1.83 times as fast as
default Redis. Against 4 I/O threads it is 1.2 to 1.6 times faster on
pipelined writes, except `SADD` to one key (0.95), and slower on writes
without pipelining (down to 0.71 times on `SET`).

### Other commands, divided by Redis with `--io-threads 4`

| Command | No pipelining | Pipeline 16 |
|---|---:|---:|
| `PING` | 1.02 | 0.96 |
| `INCR` | 0.81 | 0.89 |
| `LPUSH` | 0.91 | 0.94 |
| `RPUSH` | 0.84 | 0.84 |
| `LPOP` | 1.00 | 1.14 |
| `RPOP` | 0.91 | 1.09 |
| `EXISTS` | 0.94 | 1.04 |
| `DEL` | 0.87 | 1.39 |
| `EXPIRE` | 0.84 | 1.15 |
| `MGET` | 0.77 | 1.08 |
| `MSET` | 0.77 | 0.91 |
| `HGET` | 0.87 | 0.98 |
| `HGETALL` | 0.98 | 0.95 |
| `LRANGE` | 0.95 | 1.01 |
| `SISMEMBER` | 0.92 | 1.02 |
| `SPOP` | 0.64 | 0.22 |
| `ZRANK` | 0.88 | 1.10 |
| `ZRANGE` | 0.93 | 0.98 |
| `XADD` | 0.83 | 0.76 |
| `EVAL` | 0.23 | 0.14 |

### Larger values, divided by Redis with `--io-threads 4`

| Value size | Command | No pipelining | Pipeline 16 |
|---|---|---:|---:|
| 1 KB | `GET` | 0.91 | 1.15 |
| 1 KB | `SET` | 0.77 | 0.91 |
| 16 KB | `GET` | 1.02 | 1.21 |
| 16 KB | `SET` | 0.87 | 1.17 |

### 10,000 clients

Latency is the p99 of a request, or of a whole batch when pipelined.

| | Redis, default | Redis, `--io-threads 4` | DistCache |
|---|---:|---:|---:|
| `GET` | 87 | 172 | 174 |
| `SET` | 86 | 168 | 166 |
| `GET`, pipeline 16 | 809 | 1,185 | 1,432 |
| `SET`, pipeline 16 | 721 | 873 | 1,281 |
| `GET` p99, ms | 198 | 126 | 85 |
| `SET` p99, ms | 195 | 117 | 81 |
| `GET` p99, pipeline 16, ms | 337 | 195 | 153 |
| `SET` p99, pipeline 16, ms | 371 | 206 | 158 |
| Peak server memory, MB | 107 | 189 | 510 |

## Full run with vector search (2026-12-11, 557dfe8)

DistCache 557dfe8 against Redis 8.4.8 on an Intel Core i7-4790 (4 cores,
8 threads, 22 GB, Ubuntu 26.04.1), server and load tool on separate cores,
median of three. Raw output:
[2026-12-11-linux-i7-4790.md](../bench/results/2026-12-11-linux-i7-4790.md#full-run-at-557dfe8).
Throughput is in thousands of operations per second. Persistence was off;
the append-only file was not measured again on this build.

<p align="center"><img src="assets/benchmark-throughput.svg" alt="Throughput chart: DistCache is above Redis in its default configuration on all six loads. Against Redis with 4 I/O threads it is above on pipelined SET and one-key ZADD, below on the other four" width="900"></p>

### Persistence off

| Load | Command | Redis, default | Redis, `--io-threads 4` | DistCache | DistCache ÷ I/O threads |
|---|---|---:|---:|---:|---:|
| P1, 50 clients | `GET` | 154 | 262 | 229 | 0.87 |
| P1, 50 clients | `SET` | 151 | 261 | 218 | 0.84 |
| P16, 50 clients | `GET` | 1,049 | 1,666 | 1,659 | 1.00 |
| P16, 50 clients | `SET` | 891 | 1,221 | 1,459 | 1.19 |
| P16, 500 clients | `GET` | 956 | 1,505 | 1,617 | 1.07 |
| P16, 500 clients | `SET` | 838 | 1,154 | 1,350 | 1.17 |
| P16, many keys | `HSET` | 810 | 1,182 | 1,036 | 0.88 |
| P16, many keys | `SADD` | 725 | 923 | 932 | 1.01 |
| P16, many keys | `ZADD` | 563 | 663 | 753 | 1.14 |
| P16, one key | `SADD` | 810 | 1,192 | 1,082 | 0.91 |
| P16, one key | `ZADD` | 278 | 309 | 413 | 1.34 |
| P1, one key | `ZADD` | 112 | 221 | 210 | 0.95 |

### Other commands, divided by Redis with `--io-threads 4`

| Command | No pipelining | Pipeline 16 |
|---|---:|---:|
| `PING` | 0.96 | 0.88 |
| `INCR` | 0.79 | 0.86 |
| `LPUSH` | 0.84 | 0.98 |
| `RPUSH` | 0.88 | 0.93 |
| `LPOP` | 0.98 | 1.29 |
| `RPOP` | 0.86 | 1.09 |
| `EXISTS` | 0.90 | 1.04 |
| `DEL` | 0.80 | 1.47 |
| `EXPIRE` | 0.87 | 1.11 |
| `MGET` | 0.75 | 1.04 |
| `MSET` | 0.75 | 0.90 |
| `HGET` | 0.92 | 0.98 |
| `HGETALL` | 0.94 | 0.97 |
| `LRANGE` | 0.95 | 1.00 |
| `SISMEMBER` | 0.95 | 0.97 |
| `SPOP` | 0.83 | 0.96 |
| `ZRANK` | 0.83 | 1.08 |
| `ZRANGE` | 0.94 | 0.97 |
| `XADD` | 0.88 | 0.72 |
| `EVAL` | 0.50 | 0.35 |

### Larger values, divided by Redis with `--io-threads 4`

| Value size | Command | No pipelining | Pipeline 16 |
|---|---|---:|---:|
| 1 KB | `GET` | 0.92 | 1.20 |
| 1 KB | `SET` | 0.81 | 0.92 |
| 16 KB | `GET` | 0.99 | 1.22 |
| 16 KB | `SET` | 0.92 | 1.12 |

### 10,000 clients

Latency is the p99 of a request, or of a whole batch when pipelined.

| | Redis, default | Redis, `--io-threads 4` | DistCache |
|---|---:|---:|---:|
| `GET` | 88 | 173 | 179 |
| `SET` | 87 | 173 | 171 |
| `GET`, pipeline 16 | 824 | 1,203 | 1,457 |
| `SET`, pipeline 16 | 732 | 852 | 1,261 |
| `GET` p99, ms | 162 | 126 | 74 |
| `SET` p99, ms | 206 | 117 | 75 |
| `GET` p99, pipeline 16, ms | 328 | 169 | 150 |
| `SET` p99, pipeline 16, ms | 358 | 304 | 165 |
| Peak server memory, MB | 106 | 177 | 378 |

### Vector search

100,000 vectors of 384 dimensions, 10 nearest neighbours, loaded with
`VADD ... CAS` and searched with `VSIM`, using `src/cmd/vectorbench`.

| | Redis, default | Redis, `--io-threads 4` | DistCache |
|---|---:|---:|---:|
| Vectors loaded per second | 2,295 | 1,866 | 3,492 |
| Searches per second, 1 client | 2,278 | 1,976 | 3,605 |
| Searches per second, 8 clients | 6,855 | 4,253 | 12,377 |
| Searches per second, 50 clients | 6,621 | 4,886 | 12,441 |
| Search p99 at 50 clients, ms | 16.7 | 18.8 | 15.2 |
| Recall at 10 | 1.000 | 1.000 | 1.000 |

The data is synthetic (random vectors around 200 centres), so measure with
your own sizes:

```sh
go run ./src/cmd/vectorbench -addr 127.0.0.1:7390 -n 100000 -dim 384
```

These numbers come from an earlier version of the tool, which loaded one
`VADD` at a time and took recall from `VSIM ... TRUTH` on the server under
test. The current version, below, computes recall itself.

#### Real data: GloVe-100 (2026-12-16)

GloVe-100 from ann-benchmarks (`glove-100-angular`): 1,183,514 word
vectors of 100 dimensions, 1,000 queries with the shipped ground truth.
Each server ran alone in Docker on the same host (Intel i7-4790, 8
threads), loaded with `VADD ... Q8 M 16 EF 200 CAS` by 8 loaders at
pipeline 16, then searched with `VSIM ... COUNT 10 EF 200` by 50 clients,
100,000 searches each run. One run per server.

| | Redis 8.4.8, default | Redis 8.4.8, `--io-threads 4` | DistCache 2.1.0 |
|---|---:|---:|---:|
| Load time, s | 900.61 | 937.68 | 657.77 |
| Vectors loaded per second | 1,314 | 1,262 | 1,799 |
| Searches per second, 50 clients | 1,944 | 1,417 | 2,665 |
| Search p50, ms | 24.432 | 33.912 | 16.815 |
| Search p99, ms | 53.797 | 67.423 | 37.642 |
| Recall at 10 | 0.8531 | 0.8493 | 0.8523 |
| `used_memory` after load, MB | 982.7 | 983.2 | 640.7 |
| `used_memory` per vector, bytes | 870 | 869 | 568 |
| Container memory after the run | 1.002 GiB | 1016 MiB | 1.442 GiB |

Recall is the same within 0.004, so the speeds compare like with like.
`used_memory` is what each server counts; the container figure is what the
process holds from the system. DistCache counts less but holds more, so
size machines by the container figure.

The same run against Redis 8.12.2, the latest release, with the same
settings and a fresh DistCache 2.1.0 run after it. The host's load average
was 5.5 when it started. Raw output:
[2026-12-16-linux-i7-4790-glove-redis-8.12.2.md](../bench/results/2026-12-16-linux-i7-4790-glove-redis-8.12.2.md).

| | Redis 8.12.2, default | Redis 8.12.2, `--io-threads 4` | DistCache 2.1.0 |
|---|---:|---:|---:|
| Load time, s | 659.03 | 698.63 | 656.21 |
| Vectors loaded per second | 1,796 | 1,694 | 1,804 |
| Searches per second, 50 clients | 2,345 | 1,699 | 2,663 |
| Search p50, ms | 20.323 | 28.368 | 16.861 |
| Search p99, ms | 44.179 | 56.112 | 37.627 |
| Recall at 10 | 0.8570 | 0.8543 | 0.8569 |
| `used_memory` after load, MB | 982.8 | 983.4 | 640.5 |
| `used_memory` per vector, bytes | 869 | 870 | 568 |
| Container memory after the run | 1.006 GiB | 1022 MiB | 1.455 GiB |

Redis 8.12.2 loads as fast as DistCache, where 8.4.8 took 37% longer, and
searches 21% faster than 8.4.8. DistCache still does 1.14 times the
searches of the default Redis with a 17% lower p50 and 35% less
`used_memory` per vector, at the same recall.

#### vectorbench

`vectorbench` drives any server with vector sets, DistCache or Redis 8.4,
with the same commands. It prints which server ran (`redis_version` from
`INFO server`, plus `distcache_version` on DistCache), the `VADD` and `VSIM`
options, the ingest rate, memory per vector, recall@k, then one row per
client count.

| Flag | Default | Meaning |
|---|---|---|
| `-addr`, `-a`, `-user` | `127.0.0.1:7390` | Server, and `AUTH` when `-a` is set |
| `-train`, `-test` | random data | `.fvecs` files of vectors to load and of queries |
| `-gt` | none | `.ivecs` exact neighbour ids of `-test` in the whole `-train` file |
| `-gt-metric` | guessed | `cosine` (or `angular`) or `euclidean`; guessed `euclidean` when a file or dataset name contains it |
| `-dataset` | file name | Name in the output and CSV |
| `-n` | 100000 | Vectors to load; with `-train`, `0` loads the whole file |
| `-dim`, `-seed` | 384, 1 | Random data only: dimensions and seed |
| `-queries` | 1000 | Query vectors, used for recall and for the timed searches |
| `-quant` | `q8` | `VADD` `NOQUANT`, `Q8` or `BIN`, always sent |
| `-m`, `-ef-construction` | server default | `VADD ... M n`, `VADD ... EF n`; 0 sends nothing |
| `-ef` | server default | `VSIM ... EF n`; 0 sends nothing |
| `-count` | 10 | `VSIM ... COUNT k`, the k of recall@k |
| `-cas` | true | Load with `VADD ... CAS` |
| `-loaders`, `-pipeline` | 8, 16 | Loading connections, and `VADD`s in flight on each |
| `-clients` | `1,8,50` | Client counts of the timed runs |
| `-duration` | 10s | Length of each timed run |
| `-searches` | 0 | Run exactly this many operations per client count instead of `-duration` (for recordings) |
| `-keys` | 1 | Vector sets (tenants): id `i` goes to key `i % keys`; each search picks a random one |
| `-filter-attrs` | false | Set `{"cat":i%10,"year":2000+i%25}` on element `i` with `VADD ... SETATTR` |
| `-filter`, `-filter-ef` | none | `VSIM ... FILTER expr [FILTER-EF n]`, e.g. `'.cat == 3'` |
| `-mixed-writes` | 0 | Percentage of timed operations that `VADD` a new vector |
| `-csv`, `-json` | none | Append one record per run (CSV gets a header when the file is new) |
| `-cleanup`, `-prefix` | true, `vb:` | `DEL` the keys at the end; keys are `vb:0`, `vb:1`, ... |

How it measures:

- **Element names are the vector ids** in decimal, so every `VSIM` reply is
  checked against exact neighbours.
- **Recall@k** is the mean, over the `-queries` queries, of the share of
  the exact top k that `VSIM ... COUNT k` returns, with the same `EF`,
  `FILTER` and `FILTER-EF` as the timed runs. It is measured once, after
  loading and before the timed runs. Query `q` searches tenant `q % keys`.
- **Exact neighbours** come from `-gt` only when it is valid for the run:
  cosine (angular) data, the whole train file loaded, one key and no
  filter. Otherwise the tool computes the exact cosine top k itself by
  brute force over the query's tenant, after the filter, on all CPUs,
  before it loads anything (so it does not compete with the server). The
  header's `truth` line says which was used.
- **Cosine only.** `VSIM` ranks by cosine similarity. sift-128-euclidean is
  a euclidean dataset, so its `-gt` is never used: its recall is against
  exact cosine neighbours computed by the tool, which the output says.
- **Filters** are evaluated by the tool as well, so filtered recall is
  against the exact filtered neighbours. It understands the numeric part of
  the filter language (`.field`, numbers, arithmetic, comparisons, `and`,
  `or`, `not`, parentheses) over `.cat` and `.year`, and refuses anything
  else rather than report a wrong recall.
- **Ingest** is the wall time to load `-n` vectors; memory is the growth of
  `used_memory` during the load divided by `-n`.
- **Timed runs** report searches, wall time, searches per second, and p50
  and p99 search latency; with `-mixed-writes` also the writes and their
  p99. With `-searches N` the N operations include the writes. New
  vectors come from the unused rest of `-train`, then from jittered copies
  (or new random vectors for random data).

Fairness rules for a comparison:

- Give both servers the same `-quant`, `-m`, `-ef-construction`, `-ef`,
  `-filter-ef` and `-count`; the tool sends them identically, and leaving
  one at 0 means each server's own default, which may differ.
- Report recall next to speed: a faster search with lower recall is not a
  like-for-like result. Raise `-ef` on the slower-recall side, or show both.
- Same data, queries and machine; pin the server with `taskset` and run the
  tool from other cores (it computes ground truth before loading, so that
  part never overlaps the measurement).

glove-100 (1,183,514 x 100, angular), recall and speed with the ann-benchmarks
ground truth (the tool is stdlib-only and does not read hdf5: convert the
`train`, `test` and `neighbors` datasets of `glove-100-angular.hdf5` to
`.fvecs`/`.ivecs` first):

```sh
go run ./src/cmd/vectorbench -addr 127.0.0.1:7390 -dataset glove-100-angular \
  -train glove-100-train.fvecs -test glove-100-test.fvecs -gt glove-100-neighbors.ivecs \
  -n 0 -quant q8 -m 16 -ef-construction 200 -ef 200 -count 10 \
  -clients 1,8,32 -searches 100000 -csv vectors.csv
```

Tenants: the 1,000,000 SIFT vectors (TEXMEX `sift_base.fvecs`, already in
fvecs) over 64 keys, so searches on different keys run on different cores;
recall is against exact cosine neighbours per tenant:

```sh
go run ./src/cmd/vectorbench -addr 127.0.0.1:7390 -dataset sift-128-euclidean \
  -train sift_base.fvecs -test sift_query.fvecs -n 1000000 -keys 64 \
  -quant q8 -m 16 -ef-construction 200 -ef 100 -clients 1,8,32,64 -duration 20s -csv vectors.csv
```

Run each command against DistCache and against Redis 8.4 (`-addr`) with
the same flags; the CSV gets one line per client count of each.

Searches run in parallel on all cores, and the comparison of two vectors is
written in AVX2 assembly on x86-64 (other processors use Go code); see
[internals/vector-sets.md](internals/vector-sets.md).

## DistCache cluster against Redis Cluster (2026-12-11)

Measured 2026-12-11, medians of three runs: 3 primaries and 3 replicas each, all on the same four threads, driven by
`redis-benchmark --cluster` from the other four. The raw output of this run
is not in [bench/results](../bench/results/).

- Redis Cluster is ahead on most loads.
- Without pipelining (50 clients), `GET` is level (200,000 per second each)
  and DistCache does 82 to 88% of Redis's `SET`, `INCR`, `LPUSH` and `HSET`.
- With 16-command pipelines DistCache does 56 to 90% of Redis's rate, except
  `HSET`, where it is level with 50 clients and 1.8 times faster with 200.
- After a primary was killed (`cluster-node-timeout 2000`), writes to its
  slots succeeded again after a median of 3.5 seconds on DistCache (6 runs,
  3.2 to 5.0) and 4.1 seconds on Redis (3 runs, 3.0 to 4.4).

## Race against Redis 8.12.2 (2026-12-16)

[scripts/race](../scripts/race/README.md) times one fixed job on each server:
`redis-benchmark -t set,get -n 10000000 -c 50 -P 16 -r 100000 --threads 4`
(with `--cluster` in the cluster scenario), servers on CPUs 0,1,4,5 and the
load on 2,3,6,7 of the Intel Core i7-4790, persistence off on both. Redis
8.12.2 from the `redis` image against DistCache 2.1.0 (f8b807a). Medians of
three rounds from `scripts/race/all.sh`; every run is in
[bench/results/2026-12-16-linux-i7-4790-race-redis-8.12.2.md](../bench/results/2026-12-16-linux-i7-4790-race-redis-8.12.2.md).

| Scenario | Redis 8.12.2, s | DistCache, s | Redis ÷ DistCache |
|---|---:|---:|---:|
| One node, defaults on both | 23.06 | 14.80 | 1.56 |
| Redis `--io-threads 4`, DistCache defaults | 14.55 | 14.55 | 1.00 |
| Primary and replica, until the replica has every write | 27.08 | 26.07 | 1.04 |
| 3-primary cluster, all nodes on the same 4 CPUs | 13.31 | 17.80 | 0.75 |

- **One node:** DistCache finishes the job 1.56 times as fast as Redis in its
  default configuration.
- **Redis with I/O threads:** level; the three runs on each side are within
  0.26 s of each other.
- **Replication:** DistCache 1.04 times as fast. The replica catches up in
  under 0.01 s on both.
- **Cluster:** Redis is 1.34 times as fast. `redis-benchmark --cluster` puts
  a random hash tag in every key, so the keyspace keeps growing (about 5
  million keys after 4 million `SET`s on both servers) and the job measures
  inserts more than updates. DistCache spends that time growing its tables
  and in garbage collection; raising `gc-heap-floor` from 64mb to 2gb took
  its time from about 58 s to 53 s on a 30-million-request run where Redis
  took about 42 s.

## Value compression

Not measured yet. [Value compression](guides/08-compression.md) is off by
default, so none of the numbers above include it. To measure it:

```sh
# Codec speed, allocations and ratio on 1, 4 and 16 KB JSON-like and random data
go test ./src/internal/compress -run '^$' -bench . -benchmem
# SET and GET through the command path: off, lz4 and deflate
go test ./src/internal/server -run '^$' -bench Compression -benchmem
# End to end: plain SET against SET ... COMPRESS, then GET of what was written
distcache-bench -t set,get -d 4096 -payload json -r 100000
distcache-bench -t set-compress,get -d 4096 -payload json -r 100000
```

`-payload` is `x` (the default, repeated like redis-benchmark, which
compresses to almost nothing), `json` or `random` (incompressible).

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

## distcache-gateway over HTTP/3, HTTP/2 and HTTP/1.1

Not measured yet. [scripts/gateway-netem.sh](../scripts/gateway-netem.sh)
measures the gateway's request latency and throughput for each HTTP version
with `tc netem` adding 0, 50 and 100 ms of round trip and 0, 1 and 3% loss
([the gateway guide](guides/09-gateway.md#9-benchmark) describes the
setup). Results will be added here, with their raw files in
[bench/results](../bench/results/), once it has run on the Linux benchmark
host. The gateway serves HTTP/3 with quic-go; raise the host's
`net.core.rmem_max` and `wmem_max` before measuring it (the guide explains
why).
