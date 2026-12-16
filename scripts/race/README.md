# Race: time to finish one fixed job, Redis against DistCache

These scripts run the same fixed job on Redis and then on DistCache and
print how long each took. They are meant to be rerun by anyone with Docker on
a Linux machine with at least 8 CPUs, and to be filmed as they run.

```text
=== race: single (one node, defaults) ===
cpu         ...
...
redis         12.41s   SET 812,345 ops/s   GET 905,112 ops/s
distcache      8.10s   SET 1,234,567 ops/s   GET 1,402,000 ops/s

redis 12.4s  distcache 8.1s  (1.53x)
```

(The numbers above show the format only; run it to get real ones.) The ratio
is Redis's time divided by DistCache's: above 1 DistCache finished first,
below 1 Redis did. The scripts print whatever the machine measures.

## What it measures

The job is `redis-benchmark`, Redis's own load tool, from the `redis` image
(the latest release, pulled again on every run; set `RACE_IMAGE=redis:8.4`
or another tag to pin a version, which the header of each run prints):

```sh
redis-benchmark -t set,get -n 10000000 -c 50 -P 16 -r 100000 --threads 4 [--cluster]
```

The time is the wall-clock time of that job (`date +%s.%N` before and after,
taken inside the load container), so it is the time to push every request
through and get every reply back. The table also shows each test's ops/s as
`redis-benchmark` reports it.

| Scenario | Redis | DistCache | Timed |
|---|---|---|---|
| `single` | `redis-server`, defaults (`io-threads 1`) | `distcache-server`, defaults | the job |
| `iothreads` | `redis-server --io-threads 4` | `distcache-server`, defaults | the job |
| `replication` | primary + 1 replica (`--replicaof`) | primary + 1 replica (`--replicaof`), `--threads 2` each | the job on the primary, then until the replica's `slave_repl_offset` reaches the primary's `master_repl_offset` (both from `INFO replication`) |
| `cluster` | 3 primaries, `--cluster-enabled yes` (plus `--cluster-bus-port-protected-mode no` on Redis 8.12 and later, which otherwise refuses a cluster bus without TLS; every node binds 127.0.0.1), `redis-cli --cluster create` | the same, `--threads 2` each | the job with `redis-benchmark --cluster` |

The replication time is split into the burst and the replica catch-up in the
per-server line and in the CSV.

## Fairness rules

- **Same CPUs.** Every server container runs with `--cpuset-cpus 0,1,4,5`
  and the load generator with `--cpuset-cpus 2,3,6,7` (`SERVER_CPUS`,
  `CLIENT_CPUS`). On a machine with hyperthreads pick lists that give each
  side whole cores (see `lscpu -e`); the defaults suit a 4-core, 8-thread
  CPU whose sibling threads are n and n+4.
- **Several nodes share the same four CPUs.** In `replication` (2 servers)
  and `cluster` (3 servers) all nodes of a side run on the same
  `SERVER_CPUS`; three nodes cannot each get two whole CPUs out of four, so
  none is given its own and the kernel shares the four between them. Both
  sides get the same budget. DistCache nodes are told
  `--threads ceil(CPUs / nodes)` (2 here), which is what the
  [deployment guide](../../docs/guides/03-deployment.md) says to do for
  several servers on one host; set `DC_SHARED_THREADS=0` to leave DistCache's
  automatic sizing instead. Redis has no equivalent setting and gets none.
- **Same base and flags.** Both servers run in containers of the same
  `redis` image, `--network host`, bound to `127.0.0.1`, with
  persistence off by the same flags: `--save '' --appendonly no`, and the
  data directory on a tmpfs. DistCache adds `--web-port 0` (no web console).
  DistCache is a static binary built from this tree (or `DISTCACHE_BIN`)
  and mounted into that image.
- **Same load tool, same job, same order.** Redis runs first, then
  DistCache, each on freshly started servers. Each side first gets a warm-up
  run of the same job with a tenth of the requests, then `FLUSHALL` (and, for
  replication, a wait until the replica is in sync), so both timed runs
  start from an empty keyspace with the servers warm.
- **Nothing else is touched.** Containers are named `distcache-race-*`; only
  those are removed, at the start and the end. No image is removed. Keep the
  machine idle while it runs.
- **One run is one sample.** `all.sh` repeats every scenario, alternating
  them, and reports the median.

## How to run

Needs Docker, bash and awk on a Linux host (`--network host`), and 8 CPUs or
`SERVER_CPUS`/`CLIENT_CPUS` set to fit. Go is optional: without it the
server is built in the `golang:1.27` image.

```sh
scripts/race/race.sh single
scripts/race/race.sh iothreads
scripts/race/race.sh replication
scripts/race/race.sh cluster
scripts/race/race.sh single --pipeline 1                  # 1000000 requests per test by default at P1
scripts/race/race.sh cluster --requests 5000000 --clients 200 --tests set,get,incr

scripts/race/all.sh                                       # all four, 3 rounds each, medians
REPS=5 SCENARIOS="single cluster" scripts/race/all.sh --pipeline 1
```

To build the server once and reuse it:

```sh
scripts/race/race.sh build /tmp/race/distcache-server
DISTCACHE_BIN=/tmp/race/distcache-server scripts/race/race.sh single
```

Every run appends rows to `RACE_CSV` (default `./race-results.csv`):

```text
date,run,rep,scenario,server,requests,clients,pipeline,tests,metric,value
```

with `metric` one of `wall_s`, `burst_s`, `catchup_s` (replication) and
`ops_s:SET`, `ops_s:GET`, ... The other settings are in the header of
[race.sh](race.sh): `LOAD_THREADS`, `KEYSPACE`, `WARMUP`, `RACE_IMAGE`,
`RACE_PORT` (ports 7600, 7601 and 7611-7613, buses 17611-17613).

## Recording the video with VHS

[demo.tape](demo.tape) is a [VHS](https://github.com/charmbracelet/vhs) tape
at 1920x1080 that types the four races one after another and waits for each
result line. VHS runs in its own container, so it needs the host's Docker
socket and CLI, and the paths the race mounts into its containers must be
the same inside the VHS container and on the host: build the server first,
and give the race a temp directory that is mounted at the same path.

```sh
mkdir -p "$HOME/race-tmp"
scripts/race/race.sh build "$HOME/race-tmp/distcache-server"
docker pull redis
docker run --rm \
  -v "$PWD":"$PWD" -w "$PWD" \
  -v "$HOME/race-tmp":"$HOME/race-tmp" -e TMPDIR="$HOME/race-tmp" \
  -e DISTCACHE_BIN="$HOME/race-tmp/distcache-server" \
  -e RACE_CSV="$HOME/race-tmp/race-results.csv" \
  -v /var/run/docker.sock:/var/run/docker.sock \
  -v "$(command -v docker)":/usr/local/bin/docker:ro \
  ghcr.io/charmbracelet/vhs scripts/race/demo.tape
```

The video is written to `race.mp4` in the repository root (the tape's
`Output` line; add `Output race.gif` for a GIF). VHS itself uses CPU while it
records: to keep it off the measured CPUs, add `--cpuset-cpus` with CPUs
outside `SERVER_CPUS` and `CLIENT_CPUS` if the machine has them, or record
the numbers from a separate, unfilmed `all.sh` run.
