# Why choose DistCache over Redis, and when not to

DistCache is a multi-threaded in-memory server built in Go: it runs commands
on every CPU core at once, where Redis runs them one at a time. It also does
vector search for AI apps, and it has a cluster mode that Redis Cluster
clients understand. It speaks the Redis protocol and follows Redis 8.4's
commands and replies, so the choice between them is about how the server
behaves, not how you write code against it. This page sets out where
DistCache is the better fit, where Redis still is, and how to try one in
place of the other.

All numbers come from [benchmarks.md](benchmarks.md), which gives the
machine, method and raw output for each.

## The big difference: DistCache is not single-threaded

> **Redis executes commands on one thread. DistCache executes them on every
> core at the same time.**

In Redis, one main thread runs every command, one after another. Since
Redis 6 the `io-threads` option spreads reading requests, parsing them and
writing replies over several threads, but the commands themselves still run
one at a time on the main thread. A Redis server uses about one core for
its work, however many it has, and a slow command makes every other client
wait.

DistCache gives each connection its own goroutine, and Go runs those
goroutines on all cores. The keyspace is split into 256 shards, each with
its own read/write lock, and a command locks only the shards its keys are
on. So:

- commands on keys in different shards run at the same time, on different
  cores;
- reads run at the same time even on the same shard;
- a slow command holds up only the clients that need its shards.

Two limits apply. Writes to the same shard (above all, to one hot key) still
take turns. And a Lua script locks every shard while it runs, so scripts
behave as they do in Redis. The rest of this page shows what the design
gains and where it does not help.

## In short

Choose DistCache when:

- your load spreads over many keys and you want one node to use several
  cores without running a cluster;
- some of your commands are slow (large set operations, `SORT`, `LRANGE` over
  long lists, `KEYS`) and you cannot let them hold up every other client;
- you search embeddings for an AI app: on 100,000 vectors it answered 1.6
  to 1.9 times as many searches per second as Redis 8.4's vector sets, and
  loaded them 1.5 times as fast, at the same recall
  ([numbers](benchmarks.md#vector-search));
- you outgrow one node and want to spread the keys over several, with
  Redis Cluster clients and tools you already know, replicas per shard and
  automatic failover;
- you want `BGSAVE` without a `fork()` and the extra memory it can take;
- you need an Apache 2.0 licence, a single static binary with no
  dependencies, or a native Windows build.

Stay with Redis when:

- most writes go to a few hot keys: they take turns on one shard lock, so
  the extra cores do not help, and `SADD` to one key is behind Redis with
  `--io-threads 4`;
- you run replicas and need write throughput on the master: a DistCache
  master slows far more than a Redis master as replicas are added;
- you can run several Redis processes, for example Redis Cluster, on the
  same machine: on the same CPUs they served 1.4 to 1.8 times what one
  DistCache node did (measured before DistCache had a cluster mode);
- you need a cluster that mixes DistCache and Redis nodes, TLS, Sentinel
  failover, or the JSON, search or time series modules;
- you need RDB files that other Redis tools can read, or replication to and
  from Redis;
- you need a server with years of production use behind it. DistCache is
  new.

## Where DistCache is better

### A slow command does not stop everyone else

Redis runs one command at a time. While a command runs, every other client
waits, however unrelated its keys. DistCache splits the keyspace into 256
shards, each with its own read/write lock, and a command locks only the
shards its keys are on.

In one test, 50 clients ran `SET` and `GET` while one more client ran
`SINTERCARD` over two sets of 500,000 members, back to back
(2026-12-10, Docker on a 4-core Intel Core i7-4790):

| Server | `GET`s per second | `GET` median latency | `SET`s per second |
|---|---:|---:|---:|
| DistCache | 186,684 | 0.22 ms | 31,031 |
| Redis 8.4.8 | 712 | 70 ms | 714 |

Reads barely slowed. Writes slowed a lot, because the writes that hash to
the shards holding the sets wait for each `SINTERCARD`, but they still ran
about 43 times faster than on Redis.

The same applies to `KEYS`, `SCAN` and other commands that walk the
keyspace: they read one shard at a time under a read lock, so only writes
to that one shard wait, and only while it is being read.

### One node uses several cores

Commands on different shards run at the same time, and reads on the same
shard run at the same time too. On a 4-core Linux machine (2026-12-11,
Intel Core i7-4790, server and load tool on separate cores, Redis 8.4.8 in
its default configuration, median of three runs), DistCache served more
operations per second than Redis:

| Load | Command | DistCache ÷ Redis |
|---|---|---:|
| 50 clients | `GET` / `SET` | 1.49 / 1.44 |
| 50 clients, pipeline 16 | `GET` / `SET` | 1.58 / 1.64 |
| 500 clients, pipeline 16 | `GET` / `SET` | 1.69 / 1.61 |
| 50 clients, pipeline 16, many keys | `HSET` / `SADD` / `ZADD` | 1.28 / 1.29 / 1.34 |

Redis with I/O threads turned on is a closer match; see
[below](#redis-with-threaded-io). The full table, with operations per
second, is in the [README](../README.md#performance).

### Snapshots without fork

Redis writes a snapshot from a forked child process. If the dataset changes
heavily during the save, the operating system copies the changed memory
pages, and memory use can approach twice the dataset. The fork itself can
also pause a large instance.

DistCache saves from a goroutine in the same process. It takes a cut with
all shards locked for a moment, then writes the shards out while clients
keep writing. A writer that is about to change a key the save has not yet
written keeps a copy of its old value for the save. Only keys changed during
the save are copied, and `SAVE` does not block other clients either.

### Cluster mode with the tools you know

When one node is not enough, DistCache spreads the keys over several
primaries, each with replicas. To clients it is Redis Cluster: 16384 hash
slots, `{hash tags}`, `MOVED`/`ASK` redirects and the same `CLUSTER`
replies, so go-redis `ClusterClient`, redis-py `RedisCluster`, Jedis,
Lettuce, ioredis and `redis-cli --cluster create/check/reshard` work
unchanged. Each node still runs commands on all its cores.

When a primary dies, one of its replicas takes over. On the test machine
(3 primaries and 3 replicas, `cluster-node-timeout 2000`), writes to the dead
primary's slots succeeded again after about 3 seconds (six runs, 2.95 to
3.29 s). While slots moved between nodes under a steady stream of writes,
2,613 writes were acknowledged and none was lost. The node-to-node bus is
DistCache's own and is authenticated with the password. Against Redis
Cluster on the same cores, Redis Cluster is ahead on most loads; see
[benchmarks.md](benchmarks.md#distcache-cluster-against-redis-cluster-2026-12-11)
and [guides/07-cluster.md](guides/07-cluster.md).

### Simple to ship and to license

- **Apache 2.0.** Redis 8 is distributed under a choice of RSALv2, SSPLv1
  or AGPLv3. If your organisation avoids those licences, DistCache is
  permissive. (Valkey, a BSD-licensed fork of Redis, is another option.)
- **No dependencies.** One static Go binary, including its own Lua 5.1
  interpreter. Release archives for Linux, macOS and Windows, a container
  image that runs as an unprivileged user, Compose, Kubernetes and systemd
  files are in [deploy/](../deploy/).
- **Windows.** Redis does not ship native Windows builds. DistCache does,
  as a preview: it builds and is expected to work, but the test suite does
  not gate on Windows yet.

### The same client code

Your Redis client library connects unchanged: the
[examples](../examples/README.md) use go-redis, Jedis, redis-py and
ioredis. All 259 of Redis 8.4's core commands are implemented, including
Lua scripting, functions, `MULTI`/`EXEC`/`WATCH`, blocking commands,
pub/sub, streams, hash field TTL, eviction policies, keyspace notifications,
snapshots, the append-only file, replication with partial resync and cluster
mode.
Replies are compared with a real Redis 8.4 in differential tests. Security
defaults match Redis: protected mode, protected configs and `DEBUG` off.

## Where Redis is better

### Hot keys

When every client writes the same key, every command needs the same shard
lock, so DistCache gains nothing from its cores. A busy shard runs queued
single-key writes back to back on whichever client holds the lock
([combining](benchmarks.md#combining-writes-on-a-busy-shard-2026-12-03)),
which keeps the lock from sitting idle between owners, but one key's writes
still run one at a time. A pipeline of the same write to one key runs as
one batch. From the 2026-12-11 run at 557dfe8, against Redis in its default
configuration:

| Load | Command | DistCache ÷ Redis |
|---|---|---:|
| 50 clients, pipeline 16, one key | `SADD` | 1.34 |
| 50 clients, pipeline 16, one key | `ZADD` | 1.49 |
| 50 clients, no pipelining, one key | `ZADD` | 1.88 |

So a hot key does not put DistCache behind default Redis, though `SADD` to
one key has one of the smallest leads.

### Redis with threaded I/O

Started with `--io-threads 4`, Redis was faster than DistCache on 5 of 12
loads in the 2026-12-11 run, by up to 1.20 times (`SET` without pipelining).
DistCache was ahead on 5, among them pipelined `SET` (up to 1.19 times) and
`ZADD` to one key (1.34 times), and the other 2 were level. With 10,000
clients DistCache had the lowest latency and used more memory
([numbers](benchmarks.md#full-run-with-vector-search-2026-12-11-557dfe8)).

### Replicas and clusters

With two or more replicas sharing the machine, a Redis master takes more
writes than a DistCache master, and Redis serves more reads across the
replicas, mainly because a DistCache replica applies writes more slowly.
Redis Cluster with 3 or 5 masters beat one DistCache node on the same cores
(measured before DistCache had a cluster mode). DistCache's own cluster
against Redis Cluster: Redis Cluster is ahead on most loads; see
[benchmarks.md](benchmarks.md#distcache-cluster-against-redis-cluster-2026-12-11).
Earlier results: [benchmarks.md](benchmarks.md#everything-re-measured-2026-12-10).

### Scripts and transactions over many keys

`MULTI`/`EXEC` blocks and Lua scripts hold their locks until they finish,
so they stay atomic. A script holds every shard, so while it runs DistCache
behaves like Redis: other clients wait.

### Features DistCache does not have yet

- Sentinel (automatic failover outside cluster mode)
- TLS
- Module types: JSON, Query Engine and time series (vector sets and the
  probabilistic types are implemented)
- Automatic AOF rewrite and `min-replicas-to-write`

The full list is in [redis-compatibility.md](redis-compatibility.md).

### Interchange with Redis

DistCache stores snapshots in its own format, not RDB. RDB files and `DUMP`
payloads do not move between DistCache and Redis, and a DistCache replica
cannot follow a Redis master or the other way round. To move data between
them, copy it through a client: walk the keys with `SCAN`, read each value
with its type's read command and write it to the other server.

### Maturity

Redis has been in production for many years. DistCache is new. It has a
large test suite (unit, integration, functional, end-to-end and load tests,
plus differential tests against Redis), but known gaps remain, among them a
few places where its Lua interpreter differs from Lua 5.1. See
[testing.md](testing.md) and the
[latest code review](code-review-2026-11-23.md).

## Trying DistCache in place of Redis

1. Run DistCache with your existing redis.conf. Unsupported directives are
   accepted and ignored. Give it its own data directory: it cannot read
   Redis's `dump.rdb` and must not write over Redis's files.
   ```sh
   distcache-server /etc/redis/redis.conf --port 7390 \
     --dir /var/lib/distcache --dbfilename dump.dcs
   ```
2. Point a copy of your application, or your test suite, at port 7390.
3. Replay your real traffic against both servers and compare throughput and
   latency. `scripts/bench-compare.sh` does this for synthetic load, side by
   side in Docker; see [benchmarks.md](benchmarks.md).
4. Check [redis-compatibility.md](redis-compatibility.md) for each command
   your application uses.
