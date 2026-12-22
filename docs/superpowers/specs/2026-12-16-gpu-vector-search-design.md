# GPU vector search: `distcache-gpu`

**Status:** design, 2026-12-16. Approach approved by the owner ("go with
separate gpu module"). Supersedes stage 3 of
`2026-12-10-vector-search-qdrant-gpu-design.md` (stages 1 and 2 of that
document are unaffected).

## 1. Intent

AI vector search is the lead of DistCache's marketing. The owner wants
DistCache to use a GPU automatically when the machine has one, to make vector
search faster, and to show it with honest benchmarks against Redis 8.12.
Redis has no GPU path for vector search (queries run on the CPU, with SIMD),
so a measured GPU result is a difference Redis cannot match today.

## 2. What a GPU can and cannot do here (measured)

On .196 (GTX 970, 4 GB, compute capability 5.2, CUDA 12.4; i7-6700), exact
top-10 search over GloVe-100 (1,183,514 x 100), PyTorch spike of
2026-12-16 (`~/distcache-work/results/gpu-2026-12-16`):

| | searches/s | recall@10 |
|---|---|---|
| GPU exact, one query per call | 162 (p50 5.0 ms) | 1.000 |
| GPU exact, batches of 16 / 64 / 256 | 1,612 / 2,537 / 3,370 | 1.000 |
| CPU exact, same host, 4 threads, batch 256 | 207 | 1.000 |
| DistCache HNSW on .50, 50 clients (CPU, approximate) | 2,663 | 0.857 |
| Redis 8.12.2 HNSW on .50, 50 clients | 2,345 | 0.857 |

So the GPU wins in two places and loses in one:
- **Exact search** (`VSIM ... TRUTH`): about 16x the CPU at equal recall.
- **Many searches at once**, batched: exact answers (recall 1.0) at a rate
  comparable to or above approximate CPU search.
- **A single search at low load** is slower on the GPU (5 ms against well under
  1 ms for HNSW). The GPU must not be used for it.

NVIDIA cuVS / CAGRA needs compute capability 7.0 or newer, so it cannot run
on this card. The kernels are our own.

## 3. Goals, non-goals, anti-goals

**Goals**
1. `distcache-gpu`, a helper program in a new `gpu/` Go module, holding the
   vectors of large vector sets in GPU memory and answering exact top-k
   searches in batches.
2. The server finds the helper by itself and routes `VSIM` to it when that is
   faster: always for exact searches (`TRUTH`), and for normal
   searches when the CPU is saturated. No client change.
3. With no helper, or `vset-gpu off`, the server behaves and performs exactly
   as today.
4. A GPU Docker image that starts the helper when a GPU is present.
5. Benchmarks on .196 (Redis, DistCache CPU, DistCache + GPU) and over the
   LAN (server .196, load .50), then a new marketing video. The three
   existing videos stay as they are.

**Non-goals (v1)**
- GPU code or cgo in the root module. The server stays standard-library only.
- `FILTER` on the GPU (filtered searches stay on the CPU).
- `BIN` quantization on the GPU (stays on the CPU).
- Building the HNSW graph on the GPU (ingest speed).
- Approximate GPU indexes (CAGRA, IVF): exact search only.
- Several GPUs, a helper on another machine, or one helper shared by
  several servers.
- CPU-side vector speed-ups (small visited set, flat graph, prefetch): a
  separate project, proposed separately.

**Anti-goals** (fail even if it works)
- Any slowdown of `VADD`/`VSIM`/plain commands without a helper (gate: within
  run-to-run noise, at most 1%, on the existing vectorbench and race jobs).
- A GPU search that holds a shard lock while it waits on the GPU.
- A wrong answer or a client-visible error when the helper is slow, behind,
  out of memory or dead: the server falls back to the CPU silently (counted
  in INFO).
- Marketing that claims lower single-search latency, hides the card's age,
  or compares exact GPU answers with approximate ones without saying so.

## 4. Approaches

- **A. Separate `gpu/` module and helper process, local socket (chosen by the
  owner).** cgo and CUDA live only in `gpu/` (own `go.mod`, like `gateway/`).
  The server is a plain socket client. A helper crash cannot take the server
  down. Cost: a copy of the vectors is shipped to the helper, and each
  search pays a local round trip (tens of microseconds, small next to the
  5 ms GPU call).
- B. GPU code in a special server build (cgo, build tag). Saves the copy and
  the round trip but ends "stdlib only" for that build and lets a driver
  fault kill the server. Rejected.
- C. Mirror through the replication stream (the earlier draft's stage 3).
  The helper would have to decode DCSNAP and the command stream, duplicating
  `src/internal` code it cannot import. Rejected.

## 5. Design

```
clients --VSIM--> distcache-server  (CPU HNSW, as today)
                     |  router: exact or CPU saturated, set large, mirror current?
                     |  unix socket, binary frames
                     v
                 distcache-gpu  (vectors of mirrored sets in GPU memory,
                                 batched exact top-k)
```

### 5.1 Mirrors

- A **mirror** is the helper's copy of one set's stored vectors, by slot: the
  same flat array the graph already keeps (`graph.q8` with the per-slot Q8
  range, or `graph.f32`), keyed by the set's `uid`.
- A set gets a mirror when it has at least `vset-gpu-min-size` elements
  (default 100,000, tuned from measurements) and the helper reports room for
  it. Smaller sets never touch the GPU.
- Changes ship as slot updates: "slot s now holds this vector and range",
  "slot s is free". They are recorded while the write lock is already held
  (in `Set.Add`, `Set.Remove` and the paths that free or replace a set) into a
  bounded per-mirror buffer and sent by a background goroutine; the command
  never waits for the helper. A full buffer marks the mirror stale; a stale
  mirror is re-uploaded in chunks and is not used until it is current.
- Each set keeps a **version** (incremented by every vector change). A
  mirror is current when the helper has applied every change up to the
  set's version.
- A set that is deleted, replaced, flushed, renamed over or expired must free
  its mirror within a few seconds (the builder picks the mechanism, e.g. a
  periodic sweep of live uids). Copies made by `COPY`, `BGSAVE` clones or
  `RESTORE` are new sets with new uids.
- GPU memory is the helper's budget: it accepts a mirror only if it fits
  (`--gpu-mem-limit`, default 90% of free memory at start) and reports usage.

### 5.2 Routing (`vset-gpu auto`)

A `VSIM` goes to the GPU when all of these hold:
- a helper is connected, the key's set has a current mirror,
- no `FILTER`, quantization is Q8 or NOQUANT, `COUNT` at most
  `vset-gpu-max-count` (default 1000),
- and either `TRUTH` was given, or the CPU is saturated: in-flight CPU
  searches at least `vset-gpu-busy` (default: GOMAXPROCS; tuned from
  measurements).

Otherwise it runs on the CPU as today. A routed search does not hold the
shard lock while it waits: it reads the query and set version under the read
lock, releases it, waits for the batch result (slots and distances), then
takes the read lock again, checks the version is unchanged and maps slots to
names and attributes. A changed version, a timeout (`vset-gpu-timeout`,
default 50 ms), or any helper error re-runs the search on the CPU.

With `net-mode epoll`, `loopHandOff` decides from the arguments alone,
before any key lookup, and a handed-off client never returns to the loop.
*Builder's call:* in epoll mode only a `VSIM ... TRUTH` is handed off (and
only while a helper is connected); a normal `VSIM` from an epoll client
always stays on the CPU. Busy routing of normal searches therefore applies
to `net-mode goroutine` clients, which is the default. A way back onto the
loop is out of scope for v1.

A routed normal `VSIM` returns exact results (what `TRUTH` would return).
This is a valid answer to an approximate query and strictly more accurate;
the docs say so. `EPSILON` is applied to the returned list as on the CPU.

### 5.3 Results must match the CPU's

Distances and `WITHSCORES` values from the GPU must equal the CPU's for the
same stored vectors:
- Q8: the dot product is integer; computing it in float32 is exact while
  127 x 127 x dim < 2^24 (dim <= 1040). Larger dimensions need integer
  accumulation. Then the same scale and clamp as `distQ8`.
- NOQUANT: float32 sums in a different order may differ in the last bits;
  document it (scores agree to about 1e-6), or match the CPU's order.
- Equal distances may come in another order (already documented for the CPU).

### 5.4 Helper (`gpu/`)

- Module `github.com/rabbicse/distcache/gpu`, binary `gpu/cmd/distcache-gpu`.
  CUDA kernels compiled by nvcc for sm_52 and newer (PTX included so newer
  cards JIT), linked through cgo. No cuBLAS/cuVS requirement; the builder may
  use cuBLAS SGEMM for Q8 within the exactness bound above.
- A batcher collects searches per mirror for up to `--batch-wait`
  (default 200 us) or `--batch-max` (default 256) queries, runs one GPU call,
  and replies per query.
- A pure-Go backend implementing the same interface (`--backend cpu`, also
  the build without the `cuda` tag) so the protocol, batching and server
  routing are tested without a GPU, on CI and on the Mac build.
- Logs device name, compute capability, memory and per-batch timings on
  request; never logs vectors.

### 5.5 Protocol and discovery

- Unix socket, default `<dir>/distcache-gpu.sock` (mode 0600, the server's
  user), set by `vset-gpu-socket`. The server tries to connect at start and
  every 5 seconds while not connected; nothing is logged per retry after the
  first.
- Length-prefixed binary frames: hello (versions, device, memory), mirror
  create/update/free, search batch, results, stats. One definition of the
  wire format, in a standard-library package both sides import
  (`src/gpuproto`, not under `internal` so the `gpu/` module can import it),
  with golden-frame tests.
- Mismatched protocol versions: the server logs once and does not use the
  helper.
- **One helper per server** (*builder's call*). Set uids come from a
  per-process counter and repeat after a restart, so the server's hello
  carries a random run ID chosen at start; mirrors are keyed by (run ID,
  uid) and the helper drops every mirror of an older run ID. Several servers
  sharing one GPU (e.g. a cluster on one box) is a v1 non-goal; if someone
  does it, each helper's `--gpu-mem-limit` splits the card by hand.

### 5.6 Configuration and visibility

| Parameter | Default | |
|---|---|---|
| `vset-gpu` | `auto` | `auto`, `off`, `truth-only` (only `TRUTH` searches) |
| `vset-gpu-socket` | `<dir>/distcache-gpu.sock` | |
| `vset-gpu-min-size` | 100000 | elements before a set is mirrored |
| `vset-gpu-busy` | GOMAXPROCS | in-flight CPU searches that count as saturated |
| `vset-gpu-max-count` | 1000 | |
| `vset-gpu-timeout` | 50 ms | |

All live (CONFIG SET), read with atomics. `INFO gpu`: connected, device,
memory used/total, mirrors, routed searches (truth, busy), fallbacks by
reason, average batch size and GPU time. The web console's Server page shows
the same.

### 5.7 Packaging

- `deploy/docker/Dockerfile.gpu`: build `distcache-gpu` in
  `nvidia/cuda:12.4.x-devel`, run on `nvidia/cuda:12.4.x-runtime` with the
  normal server binary. The entrypoint starts the helper if `nvidia-smi -L`
  finds a GPU, then the server. Tag `distcache:<version>-gpu`. The plain
  image is unchanged.
- A systemd unit for the helper next to the server's.
- Publishing the image is a separate approval (Docker Hub rule).

### 5.8 Build order and the go/no-go gate (*builder's call*, from the owner's "performance first" rule)

1. Thin slice first: `src/gpuproto`, the helper with `--backend cpu`, then
   the CUDA backend, then `TRUTH` routing only, then a measurement on .196.
2. **Gate for `TRUTH` routing:** at least 3x the searches/s of DistCache CPU
   `TRUTH` on GloVe-100 at equal (exact) results. If it fails, stop and report.
3. Then busy routing. **Gate for `auto` as the default:** on .196 at 50 and
   100 clients, searches/s higher than DistCache CPU HNSW *and* p99 latency no
   worse. If throughput rises but p99 gets worse, the default becomes
   `truth-only` and `auto` stays available as an option; the numbers are
   reported either way.
4. Only after the gates: `INFO gpu` polish, the console, Docker image,
   systemd unit, benchmarks and the video.

## 6. Testing

- Unit: wire format goldens; mirror version logic; router decisions; CPU
  fallback on timeout, stale mirror, version change and helper death.
- Integration (root module, no GPU): the server against an in-process fake
  helper using `src/gpuproto`; results identical to CPU `TRUTH`.
- `gpu/` module with `--backend cpu`: batching, memory budget, protocol.
- Where things run: .50 has no NVIDIA GPU, so CUDA builds, `cuda`-tagged
  tests and GPU benchmarks run on .196, which has the driver (580), the CUDA
  12.4 toolkit (nvcc) and Docker with the NVIDIA CDI device
  (`nvidia.com/gpu=all`). *Builder's call:* builds, tests and the benchmark's
  server and helper all run in containers there (`nvidia/cuda:12.4.x-devel`
  plus golang:1.27); nothing is installed on the host. Everything without a
  GPU still runs on .50.
- GPU tests (build tag `cuda`) only on .196: GPU results equal the CPU's
  `TRUTH` on GloVe-100 and random sets, Q8 and NOQUANT, several dimensions
  including > 1040.
- Gate: vectorbench and the race jobs with no helper, before and after the
  change, on .50 (at most 1% difference).

## 7. Benchmarks and marketing

- vectorbench gains `-truth` (sends `VSIM ... TRUTH`).
- On .196, GloVe-100, clients 1/8/50/100: Redis 8.12.2 (HNSW and TRUTH),
  DistCache CPU (HNSW and TRUTH), DistCache + GPU (auto). Over the LAN:
  server .196, load .50. Recall shown next to every number.
- The CPU baselines are being measured now (2026-12-16, `vb3` runs on .50,
  .196 and the LAN).
- Expected headlines, to be confirmed or dropped by the numbers: exact
  vector search many times faster than Redis's exact search; under heavy
  load, exact answers at more searches per second than Redis's approximate
  ones. The card (GTX 970, 2014) is named on screen.
- A new video after the numbers are in; the three existing videos are final.

## 8. Left to the builder

Kernel design (tiling, top-k selection), frame layout, the mirror-freeing
mechanism, the re-upload chunk size, the saturation measure's exact form,
and Go package layout inside `gpu/`.
