# Guide 10 — Running the benchmarks yourself

This guide is for running DistCache's benchmarks by hand on a Linux machine
you reach over SSH, reading what they print, turning that into a report with
charts, and adding the result to [benchmarks.md](../benchmarks.md). Every
number on that page came from the scripts described here.

The examples use `user@testhost` for the benchmark machine. Replace it with
your own; keep real host names, addresses and passwords out of anything you
commit.

## 1. What you need

- A Linux machine with Docker, at least 8 CPUs (hardware threads) and
  nothing else running on it while you measure. Every script runs the
  servers in the `redis:8.4` image (pin it with `BENCH_IMAGE=redis:8.4.8`,
  as the published runs did), so Redis and its tools come from the image.
  The vector, memory and two-machine runs (sections 4.10 to 4.13) use
  `redis:8.12.2`.
- Go 1.27 where the scripts build DistCache. That is either the Linux
  machine itself, or your laptop when you drive the Linux machine over SSH
  (`BENCH_SSH`, section 3).
- SSH access with a key: the scripts call `ssh` several times and capture
  its output, so it must not stop at a password prompt.
- On the Linux machine, a user that may run `docker` without `sudo`.

## 2. Prepare the machine

A benchmark measures the machine as much as the server. Before every
session:

1. **Stop other load.** List containers with `docker ps` and stop the ones
   that are not yours to measure. Do not build, run tests or copy large
   files on the machine during a run: the README in
   [bench/results](../../bench/results/README.md) records that a build on
   the host changes a cell by tens of percent. Note the load average
   (`uptime`) before you start; the published sections quote it when
   other work was running.
2. **Give the servers and the load tool their own cores.** The servers run
   on `SERVER_CPUS`, the load tool on `CLIENT_CPUS`. On a machine with
   hyperthreads, two CPU numbers can be the two halves of one core, and a
   server and a load tool sharing a core slow each other down. Look at
   `lscpu -e`:

   ```
   $ lscpu -e
   CPU NODE SOCKET CORE L1d:L1i:L2:L3 ONLINE
     0    0      0    0 0:0:0:0          yes
     1    0      0    1 1:1:1:0          yes
     2    0      0    2 2:2:2:0          yes
     3    0      0    3 3:3:3:0          yes
     4    0      0    0 0:0:0:0          yes
     5    0      0    1 1:1:1:0          yes
     6    0      0    2 2:2:2:0          yes
     7    0      0    3 3:3:3:0          yes
   ```

   Here, on a 4-core, 8-thread machine (later columns left out), CPUs 0
   and 4 are one core (`CORE` 0), 1 and 5 another, and so on.
   Give each side whole cores: `SERVER_CPUS=0,1,4,5 CLIENT_CPUS=2,3,6,7`.
   That is what every Linux run in benchmarks.md used. The default of
   `bench-compare.sh`, `0-3` and `4-7`, would put the server and the load
   tool on the two halves of the same four cores on this machine.
3. **Keep the setup fixed.** Compare numbers only from the same machine,
   CPU split, image and script. Write all of them down (section 8 shows
   where).

## 3. Get the code and build it

Two ways to work. Pick one and stay with it for a whole comparison.

**A. Everything on the Linux machine.** Clone and build there:

```sh
ssh user@testhost
git clone https://github.com/rabbicse/distcache.git
cd distcache
CGO_ENABLED=0 make build   # bin/distcache-server, bin/distcache-bench, bin/distcache-cli
docker pull redis:8.4.8
```

`CGO_ENABLED=0` makes static binaries. The scripts that use `bin/` run
them inside the Redis image, whose C library can be older than the
host's; a binary linked against the host's library may not start there.
`bench-compare.sh` and `bench-cluster.sh` build their own static binaries.

To test local changes that are not pushed, copy your checkout instead of
cloning: `rsync -a --exclude bin ./ user@testhost:distcache/`. The copy
includes `.git`, so `bench-compare.sh` can still build other refs there,
and `WORKTREE` means the files you copied.

**B. Drive it from your laptop.** `bench-compare.sh` and
`bench-cluster.sh` read `BENCH_SSH`: they build the Linux binaries on your
laptop, copy them to the machine, run Docker there and print the results
on your laptop. Set `BENCH_GOARCH` to the machine's architecture
(`uname -m` there: `x86_64` is `amd64`, `aarch64` is `arm64`):

```sh
export BENCH_SSH="ssh user@testhost" BENCH_GOARCH=amd64 BENCH_IMAGE=redis:8.4.8
```

`bench-slow-command.sh` and `bench.sh` have no `BENCH_SSH`; run those on
the machine (way A). Keep a laptop awake during a run (`caffeinate -s` on
macOS): a laptop that sleeps looks like a hung server.

## 4. The scripts and what each measures

| Script | Question it answers |
|---|---|
| `scripts/bench-compare.sh` | One node: DistCache builds against each other and against Redis, with and without `--io-threads 4`. Modes for persistence, value sizes, 10,000 clients and more commands. The main tool. |
| `scripts/bench-slow-command.sh` | What a long-running command does to everyone else's throughput and latency. |
| `scripts/bench-cluster.sh` | Several nodes: a master with replicas, a replica's apply rate, and one DistCache node against Redis Cluster. |
| `scripts/bench.sh` (`make bench`) | The older single-pass matrix (pipeline 1 and 16, 50 and 500 clients) against whatever `redis-server` is on the PATH. One run per cell; use `bench-compare.sh` to judge a change. |
| `scripts/race/all.sh` | Time to finish one fixed job (`redis-benchmark` SET and GET) on Redis and on DistCache: one node, I/O threads, replication and a cluster on one machine (4.9). |
| `vectorbench` (`src/cmd/vectorbench`) | Vector search: load rate, `VSIM` throughput, latency and recall, on random data (4.8), on GloVe-100 (4.10) and on the GPU (4.11). |
| `distcache-bench` with `INFO memory` | Memory per key and SET/GET speed for one value size, with and without compression (4.12). |
| `redis-benchmark --cluster` from two machines | A cluster spread over two machines, with and without replicas (4.13). |

`make microbench` runs the Go micro-benchmarks and `make test-load` the load
tests; the load tests check correctness under load, not speed
([testing.md](../testing.md)).

### 4.1 One node against Redis and Redis with I/O threads

```sh
SERVER_CPUS=0,1,4,5 CLIENT_CPUS=2,3,6,7 BENCH_CSV=default.csv \
  scripts/bench-compare.sh redis redis-io distcache=HEAD
```

Each argument is a variant. `redis` is `redis-server` from the image,
`redis-io` the same with `--io-threads 4`, and `label=ref` a DistCache
build from any git ref (`WORKTREE` means your files as they are now,
uncommitted changes included). The variants take turns, `REPS` rounds
(default 3), inside one container, so slow drift of the machine hits each
of them alike. To measure a change, put the old build in too:
`old=master new=WORKTREE redis-io`.

The default loads, all with 100,000 random keys and 3-byte values:

| Cell | Load |
|---|---|
| `P1 c50` | `SET` and `GET`, 50 clients, no pipelining |
| `P16 c50` | the same, 16 commands per pipeline |
| `P16 c500` | the same with 500 clients |
| `P16 c50 spread` | `SADD`, `HSET`, `ZADD`, one collection per random key |
| `P16 c50 one key` | `SADD`, `ZADD`, all clients on one key |
| `P1 c50 one key` | `ZADD` on one key, no pipelining |

`BENCH_CSV` is optional: it writes every run, plus the setup and the
machine's CPU model, kernel, memory and Redis version, to a file that
`benchreport` reads (section 7). The table on the terminal is the same with
or without it.

### 4.2 Persistence on

```sh
AOF=everysec SERVER_CPUS=0,1,4,5 CLIENT_CPUS=2,3,6,7 BENCH_CSV=aof.csv \
  scripts/bench-compare.sh redis redis-io distcache=HEAD
```

`AOF` is the `appendfsync` policy (`always`, `everysec` or `no`); every
variant then runs with `--appendonly yes`. The loads are the defaults.

### 4.3 Larger values

```sh
SIZES=1 SERVER_CPUS=0,1,4,5 CLIENT_CPUS=2,3,6,7 BENCH_CSV=sizes.csv \
  scripts/bench-compare.sh redis redis-io distcache=HEAD
```

`SET` and `GET` with 1 KB values over 100,000 keys and 16 KB values over
10,000 keys, at pipeline 1 and 16. `GET` reads what the `SET` before it
wrote.

### 4.4 10,000 clients

```sh
CONNS=10000 SERVER_CPUS=0,1,4,5 CLIENT_CPUS=2,3,6,7 BENCH_CSV=conns.csv \
  scripts/bench-compare.sh redis redis-io distcache=HEAD
```

`SET` and `GET` with that many connections, at pipeline 1 and 16, plus the
p99 latency in milliseconds and each server's peak memory (`VmHWM`) in MB.
For the latency and memory rows lower is better. The script raises the
container's open-file limit and `somaxconn` itself.

### 4.5 More commands

```sh
OPS=1  SERVER_CPUS=0,1,4,5 CLIENT_CPUS=2,3,6,7 BENCH_CSV=ops.csv  scripts/bench-compare.sh redis redis-io distcache=HEAD
CMDS=1 SERVER_CPUS=0,1,4,5 CLIENT_CPUS=2,3,6,7 BENCH_CSV=cmds.csv scripts/bench-compare.sh redis redis-io distcache=HEAD
```

`OPS=1` runs `PING`, `INCR` and the list pushes and pops (the list tests
use one key). `CMDS=1` runs `HGET`, `HGETALL`, `LRANGE`, `SPOP`,
`SISMEMBER`, `ZRANGE`, `ZRANK`, `MGET`, `MSET`, `DEL`, `EXISTS`, `EXPIRE`,
`XADD` and `EVAL`; the script's header lists the data each one reads.
`CONNS`, `OPS`, `CMDS` and `SIZES` each replace the default loads, so set
one at a time.

### 4.6 One slow command

Runs on the machine (way A), inside the Redis image, with the Linux
binaries from `make build` mounted:

```sh
CGO_ENABLED=0 make build
docker run --rm -v "$PWD":/work -w /work \
  redis:8.4.8 bash scripts/bench-slow-command.sh | tee slow-1.txt
```

50 clients run `SET` and `GET` while one more client runs `SINTERCARD` over
two 500,000-member sets back to back. It prints one table: each server with
no background load and with the loop. Redis runs one command at a time, so
its other clients wait for each `SINTERCARD`; DistCache read-locks only the
two sets' shards. The script has no rounds and no CPU pinning (the
published run had none either): run it three times into three files and
give all three to `benchreport`, which pools them into medians.

### 4.7 Replicas and Redis Cluster

```sh
BENCH_SSH="ssh user@testhost" BENCH_GOARCH=amd64 BENCH_IMAGE=redis:8.4.8 \
  scripts/bench-cluster.sh 2>&1 | tee cluster.txt
```

One container per node, host networking, ports 7101-7105 and 7201-7205 on
the machine (they must be free). `redis-benchmark` drives every variant,
because it is the load tool that speaks Redis Cluster. Two setups by
default:

- `replicas`: one master and the rest replicas, for each count in `NODES`
  (default `1 2 3 5`): `SET` on the master at pipeline 1 and 16 while it
  feeds the replicas, how long the replicas take to catch up after the
  burst (`catch-up ms`), and `GET` with every node serving its own clients
  (`GET all nodes`, the rates added up).
- `sharded`: one DistCache node and one Redis node against Redis Cluster
  with 3 and 5 masters on the same CPUs.

Settings, all optional:

| Variable | Default | Meaning |
|---|---|---|
| `SETUPS` | `replicas sharded` | add `apply` for the replica apply probe |
| `NODES` | `1 2 3 5` | node counts of the replicas setup |
| `REPS` | `3` | rounds |
| `SERVER_CPUS` | `0,1,4,5` | CPUs of every server container |
| `CLIENT_CPUS` | `2,3,6,7` | CPUs of `redis-benchmark` |
| `REPLICA_CPUS` | `SERVER_CPUS` | put the replicas on CPUs of their own |
| `REPLICA_MODE` | `real` | `null`: replicas that discard the stream, to see what feeding them costs the master |
| `APPLY_CPU`, `APPLY_ARGS` | `0`, none | the CPU of the apply probe and extra DistCache arguments for it, for example `--replica-apply-workers 4` |

All servers share `SERVER_CPUS`, so the numbers show how each setup uses
one machine's CPUs, not what separate machines would do. A DistCache node
sizes itself to its container's CPUs, so it competes with its own replicas
for them. Two runs from benchmarks.md as examples:

```sh
# master on one core, replicas on another
SERVER_CPUS=0,4 REPLICA_CPUS=1,5 SETUPS=replicas scripts/bench-cluster.sh 2>&1 | tee split.txt
# the replica apply rate on one hyperthread, with 4 apply workers for DistCache
SETUPS=apply APPLY_ARGS="--replica-apply-workers 4" scripts/bench-cluster.sh 2>&1 | tee apply.txt
```

`redis-benchmark --threads` ends a run on a 250 ms tick, so short runs
move in steps: 2,000,000 requests at about a million a second can only
come out at 2.0 or 2.25 s, a step of about 12%. Identical runs
(`888889/888889/888889`) are this effect, not a perfectly quiet machine.
Compare those rows with care, or raise the request counts in the script
for a one-off check, as the 2026-12-07 null-replica check did.

### 4.8 Vector search

```sh
go run ./src/cmd/vectorbench -addr 127.0.0.1:7390
```

Loads 100,000 vectors of 384 dimensions (`-n`, `-dim`) and runs `VSIM` for
10 s at 1, 8 and 50 clients (`-duration`, `-clients`), reporting recall too.
Start each server pinned with `taskset` yourself; the same `-seed` gives
the same data on both. Real datasets (`-train`, `-test`, `-gt` fvecs/ivecs),
tenants, filters, mixed writes, fixed-size runs and CSV output are described,
with the fairness rules, in [benchmarks.md](../benchmarks.md#vectorbench).

### 4.9 The race scripts

```sh
scripts/race/all.sh 2>&1 | tee race.txt
SCENARIOS=cluster REPS=5 scripts/race/all.sh 2>&1 | tee race-cluster.txt
```

Each scenario runs the same `redis-benchmark -t set,get -n 10000000 -c 50
-P 16 -r 100000 --threads 4` job on Redis and then on DistCache and prints
the wall time of each and the ratio (above 1: DistCache finished first).
`all.sh` repeats every scenario `REPS` times in turn and prints the median.
[scripts/race/README.md](../../scripts/race/README.md) lists the scenarios
and settings. These are the runs the race videos show.

### 4.10 Vector search on real data (GloVe-100)

The published GloVe numbers use `glove-100-angular` from ann-benchmarks
(1,183,514 vectors of 100 dimensions, 10,000 queries). `vectorbench` reads
`.fvecs`/`.ivecs`, not HDF5, so convert the file once, for example with
Python and `h5py`:

```python
import h5py, numpy as np
f = h5py.File("glove-100-angular.hdf5")
def fvecs(name, a):
    a = np.asarray(a, dtype=np.float32)
    np.hstack([np.full((len(a), 1), a.shape[1], np.int32).view(np.float32), a]).tofile(name)
def ivecs(name, a):
    a = np.asarray(a, dtype=np.int32)
    np.hstack([np.full((len(a), 1), a.shape[1], np.int32), a]).tofile(name)
fvecs("glove-100-angular.train.fvecs", f["train"])
fvecs("glove-100-angular.test.fvecs", f["test"])
ivecs("glove-100-angular.gt.ivecs", f["neighbors"])
```

Then start one server at a time on CPUs 0,1,4,5 and run the load on
2,3,6,7, with the same settings for every server:

```sh
# Redis, default and with I/O threads
docker run -d --rm --network host --cpuset-cpus 0,1,4,5 --name bench-srv redis:8.12.2 \
  redis-server --bind 127.0.0.1 --port 7411 --save '' --appendonly no            # or add --io-threads 8
# DistCache (Linux binary in ./bin)
docker run -d --rm --network host --cpuset-cpus 0,1,4,5 -v "$PWD/bin":/b:ro --name bench-srv redis:8.12.2 \
  /b/distcache-server --bind 127.0.0.1 --port 7411 --save '' --appendonly no --web-port 0 --dir /tmp

# the load, against whichever server is running
docker run --rm --network host --cpuset-cpus 2,3,6,7 -v "$PWD/data":/data:ro -v "$PWD/bin":/b:ro redis:8.12.2 \
  /b/vectorbench -addr 127.0.0.1:7411 -dataset glove-100-angular \
    -train /data/glove-100-angular.train.fvecs -test /data/glove-100-angular.test.fvecs \
    -gt /data/glove-100-angular.gt.ivecs -n 0 -quant q8 -m 16 -ef-construction 200 -ef 200 \
    -count 10 -clients 1,8,50 -duration 20s -csv glove.csv
docker rm -f bench-srv
```

`-n 0` loads the whole train set, which takes several minutes. The output
has the load rate, then for each client count the searches per second, p50
and p99 latency and recall@10 against the ground truth. Note
`used_memory` and the container's memory (`docker stats --no-stream`)
before you stop the server. To put the server on one machine and the load
on another, start the server with `--bind 0.0.0.0 --requirepass <password>`
on the first and pass `-addr <host>:7411 -a <password>` on the second.

### 4.11 Vector search on the GPU

With an NVIDIA card, the CUDA helper and the server set up as in
[guide 12](12-gpu.md), the same `vectorbench` command measures the GPU:

- add `-truth` to send `VSIM ... TRUTH` (exact search, a linear scan); run
  it against Redis, against DistCache without the helper and against
  DistCache with the helper, for the exact-search comparison;
- start DistCache with `--vset-gpu auto` and leave `-truth` off to measure
  busy routing: normal searches go to the GPU while every CPU is busy.

Use `-clients 8,1,8,50,100`: the first 8-client round uploads the vectors
to the GPU and is a warm-up, so read the last four rows.
`nvidia-smi --query-gpu=memory.used,utilization.gpu --format=csv` after the
run shows how much of the card it used.

### 4.12 Memory per key

```sh
# start a fresh server named bench-srv on port 7411, as in 4.10, then:
cli() { docker exec bench-srv redis-cli -p 7411 "$@" | tr -d '\r'; }
used() { cli info memory | grep '^used_memory:' | cut -d: -f2; }
before=$(used)
docker run --rm --network host --cpuset-cpus 2,3,6,7 -v "$PWD/bin":/b:ro redis:8.12.2 \
  /b/distcache-bench -h 127.0.0.1 -p 7411 -c 50 -P 16 -payload json -d 1024 -t set -n 3000000 -r 1000000 -csv
after=$(used); keys=$(cli dbsize)
echo "bytes per key: $(( (after - before) / keys ))"
cli info memory | grep -E '^used_memory_rss:'
```

That writes 1,000,000 keys of 1 KB JSON-like values three times over and
reports `used_memory` per key and the resident size. Start a fresh server
for every run, and use the same command against Redis. The published runs
use 1,000,000 keys for 64 B and 1 KB values, 200,000 for 4 KB and 100,000
for 16 KB. To see what compression saves, start DistCache with
`--value-compression yes --value-compression-min-size 512
--value-compression-algorithm lz4` (or `deflate`); `OBJECT COMPRESSION
<key>` shows how one value is stored. For a cap on memory, add
`--maxmemory 1500mb --maxmemory-policy noeviction`: `INFO memory` then
shows the limit the garbage collector works to as
`gc_memory_limit_effective` ([deployment guide](03-deployment.md)).

### 4.13 A cluster on two machines

The two-machine cluster race runs one `redis-benchmark --cluster` job from
each machine at the same second, against nodes spread over both. On each
machine the nodes get CPUs 0,1,4,5 and the load 2,3,6,7. Replace `HOST_A`,
`HOST_B` and `PASSWORD` with your own.

1. Start the nodes on both machines, with the machine's own address in
   `--cluster-announce-ip` (one node per machine on 7431; for three per
   machine use 7431-7433):

   ```sh
   # DistCache
   docker run -d --network host --cpuset-cpus 0,1,4,5 -v "$PWD/bin":/b:ro --name node-7431 redis:8.12.2 \
     /b/distcache-server --port 7431 --bind 0.0.0.0 --protected-mode no --requirepass PASSWORD \
       --masterauth PASSWORD --save '' --appendonly no --web-port 0 --dir /tmp \
       --cluster-enabled yes --cluster-config-file /tmp/nodes-7431.conf --cluster-announce-ip HOST_A
   # Redis: the same with redis-server ... --cluster-bus-port-protected-mode no --io-threads 1 (or 8)
   ```

2. Give each primary its slots and join them (from either machine):

   ```sh
   export REDISCLI_AUTH=PASSWORD
   redis-cli -h HOST_A -p 7431 cluster addslotsrange 0 8191
   redis-cli -h HOST_B -p 7431 cluster addslotsrange 8192 16383
   redis-cli -h HOST_A -p 7431 cluster meet HOST_B 7431
   ```

   With replicas, start a second node on 7432 on each machine, meet it, and
   make it a replica of the other machine's primary
   (`redis-cli -h HOST_A -p 7432 cluster replicate <id of HOST_B:7431>`), so
   replication crosses the network. Wait until `cluster info` says
   `cluster_state:ok` on every node.

3. Start the load on both machines at the same moment (here 10 s from now)
   and compare the end times:

   ```sh
   AT=$(( $(date +%s) + 10 ))   # compute once, use the same value on both machines
   docker run --rm --network host --cpuset-cpus 2,3,6,7 redis:8.12.2 bash -c "
     while [ \$(date +%s) -lt $AT ]; do sleep 0.05; done; date +%s.%N
     redis-benchmark -h HOST_A -p 7431 -a PASSWORD --cluster -t set,get -n 5000000 -c 50 -P 16 -r 100000 --threads 4 --csv
     date +%s.%N"
   ```

   The job is finished when the later of the two machines finishes; that
   time against Redis's is the result. Run Redis and DistCache in turns,
   three times each, as the other scripts do.

Keep the machines' clocks in sync (NTP) so both loads really start
together.

## 5. Where the output goes and how to read it

`bench-compare.sh` prints progress (`built ...`) on stderr and this table on
stdout:

```
cell               test  | redis                      | redis-io                   | distcache
P16 c50            set   |   881 1.00x (862/881/889)  |  1235 1.40x (1214/1235/1250) |  1466 1.66x (1398/1466/1469)
```

- The first number is the **median** of the rounds, in thousands of
  operations per second (for `p99 ms` rows milliseconds, for the memory row
  MB).
- The ratio is that median divided by the **first variant's**: put the one
  you compare against first. Here DistCache did 1.66 times Redis's `SET`s.
- In brackets is **every round**, sorted. The distance between the lowest
  and highest is the noise: here DistCache's rounds lie within 5% of the
  median (1398 to 1469 around 1466).

Judge a difference against that spread. On the Linux machine behind
benchmarks.md, differences under about 5% were noise; in a laptop's Docker
VM, runs of one cell differed by up to 20%. A difference smaller than the
spread of either variant's rounds is a tie. When a cell's rounds spread
widely, run that mode again with more rounds (`REPS=9`) before believing
it. Nothing is kept on disk unless you keep it: use `| tee` or `BENCH_CSV`.

`bench-cluster.sh` prints one median line per setup, node count, variant
and test (`runs a/b/c` lists every round), then `raw:` and every run as
CSV (`setup,nodes,kind,test,rps,p50_ms,p99_ms`). Its CPU layout goes to
stderr, which is why the commands above use `2>&1 | tee`.

## 6. Re-running one scenario

The scripts run a whole mode at a time. To look at one load again:

- Run only the mode it belongs to, with only the variants you need and
  more rounds: `REPS=9 CMDS=1 scripts/bench-compare.sh redis-io distcache=HEAD`.
- For one cell, start the server and the load tool by hand, the way the
  script does, inside the image (way A, after `CGO_ENABLED=0 make build`):

  ```sh
  docker run --rm -it -v "$PWD/bin":/w:ro redis:8.4.8 bash
  # inside the container
  taskset -c 0,1,4,5 /w/distcache-server --port 6395 --web-port 0 --save "" --appendonly no --dir /tmp &
  taskset -c 2,3,6,7 /w/distcache-bench -p 6395 -c 50 -P 16 -n 3000000 -t set,get -r 100000
  ```

  Swap the server for `redis-server --port 6395 --save "" --appendonly no
  --io-threads 4` to measure the other side. The `cell` lines near the end
  of `bench-compare.sh` show the arguments of every load; `distcache-bench
  -h` lists all options (`--csv`, `-d` for value size, `-spread`,
  `--duration`).

## 7. Make a report with charts

`src/cmd/benchreport` turns the output of any of these scripts into a
Markdown report with SVG bar charts that GitHub shows as images: one
chart per table and unit, DistCache in blue, Redis in orange and Redis with
`--io-threads 4` in aqua, every bar labelled with its value, readable in
GitHub's light and dark themes.

```sh
go run ./src/cmd/benchreport -o bench/results/2026-12-14-linux-i7-4790-report \
  default.csv aof.csv conns.csv slow-1.txt slow-2.txt slow-3.txt cluster.txt
# or
make bench-report REPORT_IN="default.csv aof.csv" REPORT_OUT=bench/report
```

It reads the per-run CSV of `BENCH_CSV`, the table `bench-compare.sh`
prints, the output of `bench-cluster.sh` and `bench-slow-command.sh`, the
files `bench.sh` writes, and Markdown files that paste these under
headings (all of `bench/results/*.md`). The same table in several inputs is
pooled, which is how three runs of `bench-slow-command.sh` become medians
of three. It writes `report.md` and the charts into the `-o` directory.

What the report holds:

- A summary per table: how the DistCache build did against the baseline,
  counted as ahead, level or behind.
- Per table: the source, the command, the setup lines (CPU model, CPUs,
  rounds, image), a chart, the medians, the DistCache build's ratio to
  every other variant, the verdict and the spread of the runs. Rows whose
  runs spread more than 5% are marked `noisy`.
- Under each table, every run, so nothing is hidden behind a median.

The DistCache build under test is the last non-Redis variant (`new` in
`old=... new=...`). The baseline is Redis with I/O threads when it ran,
else Redis, else the first other variant; `-baseline old` picks another.
*Level* means the two differ by less than `-level` (default 2%) or by less
than the spread of either one's runs, so noise is never counted as a win
or a loss. `-noisy` (default 0.05) sets the mark for noisy rows, `-title`
the report's title.

## 8. Add a dated section to benchmarks.md

Report what was measured, as measured:

1. **Keep the raw output.** Put it in `bench/results/<date>-<machine>.md`
   (name the machine by its CPU, `linux-i7-4790`, not by its host name):
   for each run a heading, the exact command in a code block, and the
   output in another, as the existing files do. Add the CSV files next to
   it if you used `BENCH_CSV`, and a line to the file table in
   [bench/results/README.md](../../bench/results/README.md).
2. **Add a section** to [benchmarks.md](../benchmarks.md), headed with
   what changed and the date, for example
   `## AOF writer change (2026-12-20)`. Say, before any table: the DistCache
   commit of every build, the Redis version and image, the machine (CPU,
   cores and threads, kernel, Docker), the CPU split, the number of rounds,
   anything else that ran on the machine (load average), and a link to the
   raw file.
3. **Show the losses with the wins.** Keep every row of the tables you
   report, including the ones where DistCache is behind or level, and the
   checks that failed. Quote the medians the script printed; do not round
   in DistCache's favour, drop a bad round or rerun only the rows that came
   out badly. If a row is noisy, say so and give its rounds.
4. **Explain only what the data shows.** When the cause of a result is not
   known, write that it is not known, as earlier sections do. Hypotheses
   are fine when labelled as such.
5. **Update "The short answer"** at the top only from the new numbers, with
   their date, and keep the older sections as they are: they are the
   history later work is measured against.

The `benchreport` output can go into `bench/results` as well and be linked
from the section; the tables in benchmarks.md itself stay hand-written in
the page's style (thousands per second, a ratio column against the
baseline).
