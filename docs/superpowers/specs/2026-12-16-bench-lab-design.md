# Bench Lab: design

Date: 2026-12-16. Status: approved by the owner on 2026-12-16 with the
recommended option for each of the three choices (A1, B1, C2). Points the
draft left open and that have a sensible default are settled below and
marked **builder's call**; the owner can overturn any of them. The
implementation plan for the first slice is
[2026-12-16-bench-lab.md](../plans/2026-12-16-bench-lab.md).

## Intent

Today our Redis-vs-DistCache numbers come from shell scripts
(`scripts/bench-compare.sh`, `scripts/bench-cluster.sh`), `distcache-bench`
and `src/cmd/vectorbench`, run by hand on the .50 host, with the results
written up in [docs/benchmarks.md](../../benchmarks.md). That works for us but
not for a stranger: they need Docker, Go, 8 free CPUs, the right environment
variables and patience to read a 250-line script.

Bench Lab is a small web app in this repository. Someone clones the repo,
starts one container, opens a browser, picks targets (Redis default, Redis
with `--io-threads 4`, DistCache), picks a scenario, presses Run, watches the
numbers arrive, and gets a stored result they can compare and export. The
point is trust: anyone can reproduce what we claim, including the cases where
Redis wins.

## Goals

1. **Vector search first.** `VADD`/`VSIM` on real datasets with recall@k
   printed next to every speed number. Datasets: glove-100-angular,
   sift-128-euclidean, and one embedding set with 384 to 1536 dimensions.
   Measure ingest time, search QPS and latency, filtered search
   (`VSIM ... FILTER`), many tenants (one key per tenant), search while
   ingesting, memory per vector, and the `Q8`/`BIN`/`NOQUANT`, `M` and `EF`
   options.
2. **Plain key-value scenarios.** `SET`/`GET` (and the other loads
   `bench-compare.sh` already covers) against Redis default, Redis
   `--io-threads 4` and DistCache; primary + replica with time for the replica
   to catch up; a 3-primary cluster.
3. **Easy to deploy.** Docker first. Later a small agent on remote Linux hosts
   (the owner's two machines), then Kubernetes, then cloud VMs, behind one
   `Deployer` interface.
4. **Honest by construction.** Every target in a run uses the same image, the
   same CPU count and pinning, and the same flags except the one under test.
   The result page shows versions, image digests, CPU model, pinning and
   flags, and shows numbers as measured. No "best of" unless the run says so.
5. **Reproducible.** A stored run carries everything needed to rerun it, and
   exports as JSON and CSV.

## Non-goals

- A general-purpose benchmark tool for other databases (Valkey, Dragonfly,
  Qdrant). The `Target` shape should not forbid them later, but we do not
  build or test them now.
- Production monitoring, alerting or long-running soak tests.
- A hosted public service. Bench Lab runs on the user's own machine.
- Replacing `docs/benchmarks.md`. The lab produces raw results; writing the
  report stays a human job (`src/cmd/benchreport` can read the CSV).

## Anti-goals (things we must not do)

- Tune DistCache and not Redis, or pick defaults that quietly favour us.
  Redis gets the same CPUs, the same image, and its own recommended setting
  (`io-threads`) as a separate target.
- Hide or round away results where Redis is ahead, or show speed without
  recall for vector runs.
- Touch containers, volumes or networks the lab did not create. Everything it
  makes carries the label `distcache-lab=1`; everything else is invisible.
- Add a dependency to the root module (it stays stdlib only).
- Listen on a public address by default.

## Constraints

- Go 1.27, stdlib only, htmx and the htmx SSE extension vendored and
  embedded (as in `src/internal/web/static`). No JS build step.
- Linux and macOS (Docker Desktop) hosts. Windows deferred, as for the server.
- The load generator must not share CPUs with the servers. The default split
  follows `bench-compare.sh`: servers on CPUs 0-3, load on 4-7; fewer than 8
  CPUs gives a visible warning on the result.
- Two-machine mode is limited by the link. The owner's hosts are on 1 GbE,
  which caps small-value throughput and large-vector ingest; an iperf3 check
  runs first and its result is stored with the run.
- Datasets are large (sift-128: about 500 MB as fvecs). They are downloaded
  once into a cache volume, checksummed, never committed.

## Approaches

### A. Where the code lives

**Decided (owner, 2026-12-16): option 1, a separate `lab/` module set up
like `gateway/`**: own `go.mod`, module `github.com/rabbicse/distcache/lab`,
stdlib only for now, `make lab` / `make test-lab` / `make docker-lab`.

**Vectorbench reuse (builder's call): copy, do not export.**
`src/cmd/vectorbench` is `package main` (242 lines), so nothing in it is
importable, and `lab/` cannot import `src/internal/...`. Making its pieces a
public package in the root module would add a public API to the server
module and a `replace ../` coupling to the lab's build, for about 120 lines
(RESP connection, VADD load loop, VSIM search loop, recall). The lab copies
those into `lab/internal/vector` and `lab/internal/respc` with a comment
naming the source, and grows them (datasets, per-second samples, JSON-line
output). `vectorbench` stays as it is, the quick CLI. If the two drift in a
way that matters, phase 2's "vectorbench agrees with the lab within noise"
check catches it.

1. **New module under `lab/`, like `gateway/`.** `lab/cmd/distcache-lab`,
   `lab/internal/...`, own `go.mod`. Free to add a dependency later (for
   example an HDF5 reader or a Kubernetes client) without touching the
   root's stdlib-only rule. Cost: it cannot import `src/internal/...`, so the
   RESP client, the latency histogram and the vectorbench logic are copied
   or moved into a small shared package; CI needs one more `make` target.
2. **Inside the root module, `src/cmd/distcache-lab` + `src/internal/lab`.**
   Reuses `src/internal/resp`, the web console's asset and template helpers,
   and vectorbench directly. One build, one test run. Cost: everything stays
   stdlib only forever, and the server module grows code that is not the
   server.
3. **Separate repository.** Cleanest for outsiders but drifts from the server
   and from the scripts it replaces. Not recommended.

**Recommendation: 1 (`lab/` module).** The gateway already set the pattern,
Kubernetes and HDF5 are likely to want a dependency, and a stranger reads one
self-contained directory. Copying a few hundred lines of RESP client is cheap
(vectorbench already has its own).

### B. How to drive Docker

**Decided (owner, 2026-12-16): option 1, the Engine API over the unix
socket with stdlib `net/http`**, and every run stores the equivalent
`docker run` command lines so it can be reproduced without the lab.

Builder's calls under this decision:

- **API version.** The lab reads `GET /version` (unversioned) and uses the
  daemon's `ApiVersion` capped at the newest version the lab is tested with
  (1.47) and raised to the daemon's `MinAPIVersion` if that is higher
  (Docker 29 refuses anything below 1.44). A daemon whose `ApiVersion` is
  below 1.41 is refused with a clear error.
- **The label rule in one place.** Every create call adds
  `distcache-lab=1` and `distcache-lab.run=<run id>`. Every list call filters
  on `distcache-lab=1`. Stop and remove first inspect the object and refuse
  it if the label is missing. The lab pulls images but never removes,
  retags or prunes one.
- **Getting the DistCache binary into the `redis` image.** Bind mounts name
  host paths, which the lab cannot rely on when it runs in a container. So
  the lab creates a labelled volume `distcache-lab-bin`, creates (does not
  start) a labelled helper container from the Redis image with that volume
  at `/opt/distcache`, uploads `distcache-server` and the lab's own Linux
  binary with `PUT /containers/{id}/archive`, and removes the helper.
  Targets mount the volume read-only at `/opt/distcache`. The volume name
  carries the binary's SHA-256 prefix, so a new build gets a new volume.
  The binaries come from `--bin-dir` (in the lab image,
  `/usr/local/lib/distcache-lab`, built from the same checkout).
- **Reaching the targets.** Each run gets a labelled bridge network;
  targets are reached by container name on it and publish no ports. The
  lab itself talks to them only through `exec` of `redis-cli` inside the
  target container (readiness, `INFO`, `MEMORY USAGE`, replication
  offsets), so it works the same natively, in a container and on Docker
  Desktop.
- **Server flags both kinds get:** `--port 6379 --bind 0.0.0.0
  --protected-mode no --save "" --appendonly no`. DistCache also gets
  `--web-port 0 --allow-no-auth yes` (without the latter it would generate a
  password on a non-loopback bind); neither changes the data path. Redis's
  `--io-threads 4` target is a separate target, as in `bench-compare.sh`.
- **Leftovers.** On start the lab removes labelled containers and networks
  left by a run that did not finish (lab crash) and marks that run
  `failed: lab restarted`. Labelled volumes (binaries, datasets) are kept.

1. **Docker Engine API over the unix socket with `net/http`.** A custom
   `DialContext` to `/var/run/docker.sock`, JSON in and out. No CLI needed
   inside the lab image, exact control of labels, CPU sets
   (`HostConfig.CpusetCpus`), and container stats for memory. Cost: we write
   about ten endpoints (create, start, stop, remove, list by label, logs,
   stats, image pull, network create/remove, exec) and track API version
   negotiation.
2. **Shell out to the `docker` CLI.** Fastest to write and easy to debug
   (the user can copy the printed command). Cost: the lab image must ship the
   CLI, output parsing is brittle, and errors are strings.
3. **Generate a compose file per run and call `docker compose`.** Readable
   artefact the user can rerun by hand. Cost: same CLI dependency, and
   compose is a poor fit for start-stop-measure loops.

**Recommendation: 1 (Engine API).** It keeps the image small and the label
rule enforceable in one place. Each run still stores an equivalent
`docker run` command line in its record so a user can reproduce it without
the lab.

### C. Where the load generator runs

**Decided (owner, 2026-12-16): option 2, a separate short-lived container
per run step pinned to the load CPUs, with redis-benchmark as a second
engine.**

Builder's calls under this decision:

- **Which image.** The load container uses the same Redis image as the
  targets, with the `distcache-lab-bin` volume mounted, and runs either
  `/opt/distcache/distcache-lab load ...` or the image's own
  `redis-benchmark`. So redis-benchmark is always the one that ships with
  the Redis version under test, and the lab image needs no Redis tools.
- **Protocol.** The load container writes JSON lines to stdout (`progress`,
  `sample` once a second, `result` at the end, `error`); the lab follows
  `GET /containers/{id}/logs?follow=1&stdout=1` and demultiplexes Docker's
  8-byte frame headers. Stderr is kept for the run's error message.
- **First slice engines.** The built-in engine does vector workloads;
  SET/GET goes through redis-benchmark (`--csv`, one summary row per
  command, no per-second samples). A built-in KV engine with per-second
  samples is phase 3 work.

1. **In the lab process.** Simplest; live numbers come straight from memory.
   Cost: the lab's own CPU use (HTTP, SSE) competes with the load, and it
   cannot be pinned separately from the UI.
2. **A separate short-lived container per run** (`distcache-lab load ...`,
   same image, pinned to the client CPU set, `--network` shared with the
   targets), streaming per-second JSON lines back over its stdout or a
   socket. Same binary, so no second tool to keep in step. Cost: one more
   moving part and a small protocol.
3. **Only external tools** (redis-benchmark, vectorbench). No new engine.
   Cost: no per-second histograms, and redis-benchmark has no vector or
   recall support.

**Recommendation: 2**, with the built-in Go runner as the engine and
redis-benchmark offered as a second engine for people who trust it more. In
two-machine mode the load container runs on the machine without the servers.

## Component sketch

```
browser ── htmx + SSE ──> distcache-lab (one binary, 127.0.0.1:7480)
                           ├─ web      pages, templates, login, SSE hub
                           ├─ runs     scheduler: one run at a time, steps,
                           │           cancel, writes the run record
                           ├─ deploy   Deployer interface
                           │    ├─ docker   Engine API over unix socket
                           │    ├─ agent    (phase 3) remote lab-agent, token
                           │    └─ k8s      (phase 4)
                           ├─ engines  kv runner, vector runner,
                           │           redis-benchmark adapter
                           ├─ datasets download, checksum, convert, cache
                           ├─ sysinfo  CPU model, cores, pinning, kernel,
                           │           iperf3 link check
                           └─ store    one JSON file per run in a data dir
```

The `Deployer` interface, roughly:

```go
type Deployer interface {
    Up(ctx context.Context, t Topology) (Endpoints, error) // start and wait until ready
    Down(ctx context.Context, runID string) error           // remove what Up made
    Stats(ctx context.Context, runID string) ([]NodeStats, error) // memory, CPU
    Host(ctx context.Context) (HostInfo, error)             // CPU, kernel, Docker version
}
```

`Topology` is one of `single`, `primary+replica` or `cluster3`, with the
server kind (redis or distcache), image, version, flags and CPU set per node.
DistCache runs inside the same `redis:8.4` image as Redis, with the binary
mounted, as `bench-compare.sh` does today, so the base image and libc are
equal. A run lists both image digests.

Vector engine: starts from `src/cmd/vectorbench` (load with `VADD ... CAS`,
search with `VSIM`, recall against `VSIM TRUTH`) and adds real datasets,
precomputed ground truth from the dataset when it has one, filters, tenant
keys, ingest-while-search and `MEMORY USAGE` per key.

Security: binds 127.0.0.1 by default; a password is required to bind
anything else (same rule as the web console). Login sets a session cookie.
The docs state plainly that access to the Docker socket is root on that
host, so the lab's login protects a root-equivalent capability. The agent
(phase 3) authenticates with a token file and only manages its own labelled
containers.

Login details (builder's call): one password, from `--password-file`,
`DISTCACHE_LAB_PASSWORD_FILE` or `DISTCACHE_LAB_PASSWORD` (later wins). On a
loopback bind with no password the lab needs no login. On any other bind
with no password the lab generates one into `<data>/lab.password` (0600)
and logs the path, never the value, as the server does. The compose file
binds `0.0.0.0` inside the container and publishes only on
`127.0.0.1:7480`, so a compose user reads the generated password with
`docker compose exec lab cat /data/lab.password`. Sessions are 32 random
bytes in an `HttpOnly`, `SameSite=Strict` cookie, held in memory for 12
hours; state-changing requests also check `Origin`/`Host`. Wrong passwords
are paced (one try per second per client address).

Packaging: one image (`distcache-lab`), and `deploy/lab/compose.yaml` that
mounts the Docker socket and a data volume:
`docker compose -f deploy/lab/compose.yaml up`, then open
http://127.0.0.1:7480.

## Pages

**Targets** - what can be started and where.

```
Hosts       [local docker  Linux 6.8, 16 CPUs, i7-4790, Docker 27.3]  [+ agent]
Link check  (only with two hosts)  .50 -> .196  941 Mbit/s  [run iperf3]

Targets                                      image           CPUs
 [x] Redis 8.4.8 default                     redis:8.4.8     0-3
 [x] Redis 8.4.8 --io-threads 4              redis:8.4.8     0-3
 [x] DistCache 2.1.0 (HEAD 49abec9)          redis:8.4.8+bin 0-3
 Topology  (o) single  ( ) primary+replica  ( ) 3-primary cluster
 Load CPUs 4-7     Warning: none
```

**Runs** - start a run and watch it.

```
Scenario  (o) Vector: sift-128-euclidean, k=10, EF 200, M 16, Q8
          ( ) Vector: filtered / tenants / search-while-ingest
          ( ) KV: SET/GET, 50 & 500 clients, pipeline 1 & 16
          ( ) Replication catch-up   ( ) Cluster
Engine    (o) built-in   ( ) redis-benchmark      Repeats [3]   [Run]

Run 2026-12-16-0007  step 4/9: DistCache, search, 50 clients   [Cancel]
  second  ops/s     p50 ms  p99 ms  recall@10
  12      xx,xxx    x.x     x.x     0.9xx
  13      xx,xxx    x.x     x.x     0.9xx
  [live chart: ops/s per second per target]
```

**Results** - history, compare, export.

```
Run                    scenario        targets          status
2026-12-16-0007        vector sift128  R, R-io4, DC     done   [open]
2026-12-16-0006        kv set/get      R, R-io4, DC     done   [open]
Compare [0007] with [0004]   [compare]

Run 0007 detail: setup (versions, digests, CPU, pinning, flags, link)
  target     ingest s  QPS@50   p99 ms  recall@10  bytes/vector
  Redis      xx.x      x,xxx    xx.x    0.9xx      xxx
  Redis-io4  xx.x      x,xxx    xx.x    0.9xx      xxx
  DistCache  xx.x      x,xxx    xx.x    0.9xx      xxx
  (ratios shown both ways; no cell is hidden or coloured as a "win")
[Export JSON] [Export CSV] [Copy docker commands]
```

(Mockups show layout only; versions, hosts and link speed are examples.)

## Data model of a stored run

One JSON file per run, `runs/<id>.json`; CSV export flattens `samples` and
`summary`.

```
Run
  id, created, finished, status (running|done|failed|cancelled), error
  lab_version, git_commit
  host[]: name, cpu_model, cores, threads, kernel, docker_version, mem_bytes
  link: {tool: iperf3, mbit_s, measured_at} | null
  topology: single | primary+replica | cluster3
  targets[]: label, kind (redis|distcache), version, image, image_digest,
             flags[], server_cpus, nodes[] {role, host, container_id}
  load: engine (builtin|redis-benchmark), load_cpus, host, repeats
  scenario: kind (vector|kv|replication|cluster) + its parameters
            vector: dataset, dataset_sha256, dims, metric, n, k, quant, m, ef,
                    filter, tenants, ingest_concurrency, search_clients[]
            kv: commands[], clients[], pipeline[], value_size, keys, requests
  samples[]: target, step, repeat, second, ops, p50_us, p99_us, p999_us,
             errors, recall (vector only)
  summary[]: target, step, median_ops, p99_us, recall, ingest_s,
             catch_up_ms (replication), mem_bytes, bytes_per_vector,
             key_mem_bytes (MEMORY USAGE), container_mem_bytes
  (vector scenarios also store truth: lab-cosine, truth_queries, and the
   agreement with the shipped ground truth when the dataset has one)
  commands[]: the equivalent docker / load commands, for reproduction
```

## Phased delivery

Reordered on 2026-12-16 because the owner wants vector search first and a
first slice someone outside can use end to end.

1. **First shippable slice** (planned in detail in
   [the plan](../plans/2026-12-16-bench-lab.md)). `lab/` module, config,
   login; Docker deployer (Engine API, label rule); topologies `single` and
   `primary+replica` for Redis 8.4 and DistCache; vector workload on
   glove-100-angular, sift-128-euclidean and a synthetic set (ingest time,
   recall@10, search QPS and p50/p99 at several client counts, memory);
   SET/GET through redis-benchmark; replica catch-up time; Runs page with
   live SSE; Results history, compare two runs, JSON/CSV export; lab image
   and `deploy/lab/compose.yaml`. Done when a synthetic vector run and a
   SET/GET run against the three targets complete on .50 and the SET/GET
   numbers match `bench-compare.sh` within noise.
2. **More vector scenarios.** Filters, tenants, search-while-ingesting,
   one 384 to 1536 dimension embedding set, a time estimate before Run.
3. **More load.** Built-in KV engine with per-second samples, the other
   `bench-compare.sh` loads (CONNS, OPS, CMDS, SIZES), 3-primary cluster.
4. **Two machines.** `lab-agent` binary with token auth, iperf3 link check,
   load on one host and servers on the other, and a guide
   (`docs/guides/12-bench-lab.md`).
5. **Later.** Kubernetes deployer, then cloud VMs.

The `Deployer` interface, the `host` field on every node and the load step
are shaped so phases 3 to 5 add implementations, not new interfaces.

## Open questions and risks

- **Dataset formats.** Decided (owner, 2026-12-16): the lab reads
  fvecs/ivecs. Builder's call on how they are made: the lab's "prepare"
  step runs a labelled `python:3.12-slim` container with a converter script
  embedded in the lab binary (`pip install h5py==3.12.1 numpy==2.2.1`),
  which downloads `<name>.hdf5` from ann-benchmarks.com into the labelled
  `distcache-lab-datasets` volume, records its SHA-256, and writes
  `base.fvecs`, `query.fvecs`, `groundtruth.ivecs` and `manifest.json`.
  Python stays inside a throwaway container; the lab module stays stdlib.
  The manifest in the lab has an expected SHA-256 per dataset; while it is
  empty the first download's hash is recorded and shown on every run that
  uses it (filling the pins after the first download on .50 is a follow-up).
  A `synthetic` dataset (vectorbench's clustered generator, seeded) needs no
  download and is what the tests use. Which embedding set (384 to 1536 dims)
  is still open (phase 2); it must be licence-clean.
- **Recall reference.** Builder's call. Redis vector sets (and DistCache)
  rank by cosine similarity only, so sift-128-euclidean's shipped ground
  truth (L2) is not the right reference. The lab computes its own exact
  cosine top-100 by brute force for the first 1000 queries
  (`distcache-lab truth`, in a container on the load CPUs, cached next to
  the dataset) and reports recall@10 against that for every dataset. For
  angular datasets it also records the agreement between its truth and the
  shipped ground truth as a sanity check. It does not use `VSIM ... TRUTH`,
  so recall does not depend on either server being right.
- **Filtered-search fairness.** Both servers must get the same attributes
  and filter expressions; the filter syntax must be checked against Redis
  8.4 before results are published.
- **Memory per vector.** `MEMORY USAGE` and `INFO memory` may count
  differently in the two servers. Builder's call: every vector result stores
  all three of `MEMORY USAGE <key>`, `INFO memory used_memory` after ingest
  minus before, and the container's memory usage from the stats endpoint;
  `bytes_per_vector` is the `used_memory` delta divided by the vector count,
  and the page shows the other two beside it.
- **Run length vs datasets.** A full sift-128 run with three targets and
  three repeats may take an hour. Builder's call for the first slice: a
  vector-count limit on the form (default 100,000; "all" allowed) and step
  progress on the Runs page; the time estimate is phase 2.
- **Run order.** Builder's call, as `bench-compare.sh`: repeats are the
  outer loop and targets take turns inside each, each with a fresh server,
  so drift of the machine hits every target alike. One run at a time; a
  second Run gets "busy".
- **Storage.** Builder's call: `<data>/runs/<id>.json`, written to a temp
  file and renamed; ids are `YYYY-MM-DD-NNNN` (sequence per day).
- **1 GbE** makes two-machine vector ingest network-bound at high dims; the
  result must say so when the link check is near the measured bytes/s.
