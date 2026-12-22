# GPU vector search (`distcache-gpu`) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A `distcache-gpu` helper that answers exact top-k vector searches on an NVIDIA GPU, and a server that mirrors large vector sets to it and routes `VSIM` there when that is faster, falling back to the CPU silently.

**Architecture:** A shared, standard-library wire-format package `src/gpuproto`. A helper in a new `gpu/` module, with a pure-Go backend and a CUDA backend (cgo, build tag `cuda`). On the server side: a socket client, mirror upload and freeing, and a `VSIM` prepare hook. The hook reads the query under the read lock, waits for the GPU with no lock held, and leaves slots and distances for the handler. The handler maps them to names under the read lock if the set's version has not changed.

**Tech Stack:** Go 1.27 (root module stdlib only), CUDA 12.4 / nvcc for sm_52 + PTX in `gpu/` only, Docker on .196 for every GPU step.

**Spec:** `docs/superpowers/specs/2026-12-16-gpu-vector-search-design.md`

## Global Constraints

- Root module (`github.com/rabbicse/distcache`) stays standard-library only; no cgo there. cgo and CUDA only in `gpu/` (`github.com/rabbicse/distcache/gpu`, own `go.mod`, `replace github.com/rabbicse/distcache => ../`).
- `src/gpuproto` is not under `internal` and imports only the standard library.
- The Mac only runs gofmt, `go build` and `go vet` on the touched packages. Every `go test`, benchmark and Docker command in this plan runs on .50 in `golang:1.27`; anything that needs the GPU runs in containers on .196 (`--device nvidia.com/gpu=all`). Implementer subagents do not have host access. They build and vet, then list in their report the exact test commands for the controller to run on the host.
- With no helper connected, or `vset-gpu off`, `VADD`/`VSIM`/plain commands may not slow down by more than 1% (vectorbench and the race jobs, .50).
- No shard lock is held while waiting for the helper.
- Helper slow, behind, out of memory, dead or wrong protocol version: the search runs on the CPU, no client-visible error, counted in `INFO gpu`.
- GPU distances must be bit-identical to the CPU's for the same stored vectors and the same quantized query (Q8 and NOQUANT). That is stricter than the spec's "about 1e-6" and is chosen to keep tests exact. Kernels compile with `-fmad=false`.
- Config defaults (spec 5.6): `vset-gpu auto` (values `auto`, `off`, `truth-only`), `vset-gpu-socket` empty meaning `<dir>/distcache-gpu.sock`, `vset-gpu-min-size 100000`, `vset-gpu-busy 0` meaning GOMAXPROCS, `vset-gpu-max-count 1000`, `vset-gpu-timeout-ms 50`. All live, read with atomics.
- Plan-level refinements of the spec (rulings):
  - `vset-gpu-timeout` becomes `vset-gpu-timeout-ms`, because module parameters are integers.
  - `vset-gpu-busy` 0 means GOMAXPROCS.
  - The helper drops every mirror on any `Hello`, a superset of "older run ID". The server already forgets its mirrors on disconnect, so nothing can be reused across connections.
- Helper flags: `--socket`, `--backend cuda|cpu`, `--gpu-mem-limit` (default 90% of free memory at start), `--batch-wait 200us`, `--batch-max 256`.
- Socket mode 0600. Never log vectors or secrets.
- Gates (spec 5.8): Task 9 and Task 10 are measurements; a failed gate stops the plan and goes to the owner.
- Commits: author Md Mehedi Hasan, no Co-Authored-By or "Generated with" lines. No pushes.
- Every new or touched Go file: idiomatic names and a doc comment on each declaration (project rule).

## Review Focus

1. **A set deleted, renamed, flushed or replaced while it has a mirror.** The mirror is freed within a few seconds, and a `VSIM` on the new value never uses the old mirror. Test in Task 6.
2. **A `VADD` or `VREM` between the prepare and the handler.** The version check makes the handler use the CPU, so no stale or freed slot ever reaches the reply. Test in Task 7.
3. **The helper killed mid-batch, or never replying.** The `VSIM` answers from the CPU within `vset-gpu-timeout-ms` plus the CPU time; the server reconnects later and re-uploads. Test in Task 7.
4. **`VSIM ... COUNT` larger than the set, `EPSILON`, `WITHSCORES`, `WITHATTRIBS`, `ELE`, `REDUCE` sets.** These must reply exactly as on the CPU path, field for field. Test in Task 7.
5. **`net-mode epoll` client sending `VSIM` without `TRUTH`.** It stays on the loop, the GPU is never waited on from a loop thread, and throughput matches the no-helper case. Test in Task 7.

---

### Task 1: Wire format `src/gpuproto`

**Files:**
- Create: `src/gpuproto/proto.go` (frame types, encode/decode), `src/gpuproto/dist.go` (reference distances), `src/gpuproto/proto_test.go`, `src/gpuproto/testdata/*.bin` (goldens)
- Test: `src/internal/ds/vectorset/gpuref_test.go` (proves the reference distances equal vectorset's)

**Interfaces:**
- Produces:
  - `const ProtoVersion uint16 = 1`.
  - `type Kind uint8` with `KindHello=1, KindHelloAck=2, KindMirrorCreate=3, KindMirrorAck=4, KindMirrorPut=5, KindMirrorFree=6, KindMirrorDrop=7, KindSearch=8, KindResults=9, KindError=10, KindStats=11, KindStatsReply=12`.
  - Frame layout, all little-endian: `uint32 bodyLen | uint8 kind | uint64 reqID | body`. `MaxFrame = 64 << 20`.
  - Messages (each with `AppendTo(b []byte) []byte` and `Decode(body []byte) error`):
    - `Hello{Proto uint16; RunID [16]byte}`
    - `HelloAck{Proto uint16; Device string; CC uint16; MemTotal, MemLimit, MemUsed uint64}`
    - `MirrorCreate{Mirror uint64; Quant Quant; Dim, Capacity uint32}` with `type Quant uint8` (`QuantF32=0, QuantQ8=1`)
    - `MirrorAck{Mirror uint64; OK bool; Reason string}`
    - `MirrorPut{Mirror uint64; Slots []uint32; Live []bool; Vecs []byte; Ranges []float32}`: explicit slot numbers (upload chunks are consecutive, drained changes are scattered), `len(Live) == len(Slots)`, Vecs `len(Slots)*vecBytes`, Ranges only for Q8.
    - `MirrorFree{Mirror uint64; Slots []uint32}`, `MirrorDrop{Mirror uint64}`
    - `Search{Mirror uint64; K uint32; Query []byte; QRange float32}`
    - `Results{Slots []uint32; Dists []float32}`, `Error{Code uint16; Text string}` with codes `ErrNoMirror=1, ErrBusy=2, ErrInternal=3`
    - `Stats{}`, `StatsReply{Mirrors uint32; MemUsed uint64; Batches, Queries uint64; GPUNanos uint64}`
  - `func ReadFrame(r *bufio.Reader, buf []byte) (kind Kind, reqID uint64, body []byte, err error)`, `func AppendFrame(b []byte, kind Kind, reqID uint64, msg interface{ AppendTo([]byte) []byte }) []byte`.
  - `func DistQ8(x, y []int8, rx, ry float32) float32`, `func DistF32(x, y []float32) float32`: pure-Go copies of `distQ8`/`distF32` in `src/internal/ds/vectorset/hnsw.go`, same operation order and the same explicit `float32()` conversions.

- [ ] **Step 1: Write the failing tests.** `TestFrameGolden`: one golden file per kind under `testdata/`, `AppendFrame` output equal byte for byte, and a decode of each golden equal to the value (regenerate with `-update`). `TestFrameRejects`: a body longer than `MaxFrame`, a truncated body, and an unknown kind each return an error and never panic. `FuzzDecode` over every kind's `Decode`. In vectorset, `TestGPURefMatchesCPU`: 10,000 random pairs at dims 1, 7, 8, 100, 1041 and 2048, with `math.Float32bits(gpuproto.DistQ8(...)) == math.Float32bits(distQ8(...))` and the same check for `DistF32`/`distF32`.
- [ ] **Step 2: Run on .50:** `go test ./src/gpuproto ./src/internal/ds/vectorset -run 'Frame|GPURef'`. Expect a build failure.
- [ ] **Step 3: Implement `proto.go` and `dist.go`.**
- [ ] **Step 4: Run the Step 2 command and the 30-second fuzz `go test ./src/gpuproto -fuzz FuzzDecode -fuzztime 30s`.** Expect PASS.
- [ ] **Step 5: Commit** `feat(gpuproto): wire format and reference distances for the GPU helper`.

### Task 2: Set versions, change log and GPU accessors in `vectorset`

**Files:**
- Create: `src/internal/ds/vectorset/gpu.go`, `src/internal/ds/vectorset/gpu_test.go`
- Modify: `src/internal/ds/vectorset/set.go` (`Add`, `Remove`, `New`, `AddPrepared`)

**Interfaces:**
- Consumes: `gpuproto.Quant`, `gpuproto.MirrorPut`, `gpuproto.MirrorFree`.
- Produces (all on `*Set`, callers hold the key's shard lock as noted):
  - `func (s *Set) UID() uint64` and `func (s *Set) Version() uint64` (read lock). The version is incremented by every change of a stored vector or slot.
  - `type ChangeLog struct` (own mutex, bounded to `maxPending` slot changes, `Overflowed()` once full). `func (s *Set) SetChangeLog(l *ChangeLog)` and `ChangeLog()` read and write an `atomic.Pointer` field, so the server may install a log under the read lock.
  - `Add`/`AddPrepared`/`Remove` (write lock) record `free(slot)` and `put(slot)` into the log when one is installed. An update records the old slot freed and the new slot put. A full log sets the overflow flag and stops recording.
  - `func (l *ChangeLog) Drain(s *Set, put *gpuproto.MirrorPut, free *gpuproto.MirrorFree) (version uint64, overflowed bool)` (read lock): moves the pending changes into the two messages, reading the current vector and range for put slots, and returns the set version they bring the mirror to.
  - `func (s *Set) CopySlots(first uint32, n int, m *gpuproto.MirrorPut) int` (read lock): fills a put for slots `first .. first+n-1` (live flags, raw vectors, Q8 ranges) and returns the count copied (0 past the end).
  - `func (s *Set) Slots() int`: `len(g.nodes)`, the capacity to announce.
  - `func (s *Set) GPUQuant() (gpuproto.Quant, bool)`: false for BIN.
  - `func (s *Set) QueryVector(vec []float32) (data []byte, qrange float32)`: the query exactly as `graph.query` quantizes it, as raw bytes.
  - `func (s *Set) ResultsFromSlots(slots []uint32, dists []float32, o SearchOptions) ([]Result, bool)` (read lock): applies `Count` and `Epsilon` as `Search` does. It returns false if any slot is not live, so the caller falls back to the CPU.

- [ ] **Step 1: Write the failing tests.**
  - `TestVersionBumps`: Add new, Add update, Remove each raise `Version()` by at least 1, and `SetAttr` does not.
  - `TestChangeLogReplays`: build a set of 2,000 Q8 elements, install a log, then do 500 random adds, updates and removes. A mirror rebuilt from an initial `CopySlots` plus the `Drain` output must equal a fresh `CopySlots` of the whole set, byte for byte.
  - `TestChangeLogOverflow`: past `maxPending` the log reports overflow.
  - `TestResultsFromSlotsMatchesTruth`: for 50 random queries, ranking all live slots with `gpuproto.DistQ8` over `QueryVector` and passing the top `Count` to `ResultsFromSlots` gives the same names and distances as `Search(..., Truth: true)`. Equal-distance ties may be ordered differently. Cover `Count` 1, 10 and larger than the set, and `Epsilon` 0.2.
  - `TestNoLogNoCost`: with no log installed, `BenchmarkAdd` allocates no more than before. Compare `-benchmem` with the baseline from master in the report.
- [ ] **Step 2: Run on .50:** `go test ./src/internal/ds/vectorset -run 'Version|ChangeLog|ResultsFromSlots'`. Expect FAIL.
- [ ] **Step 3: Implement `gpu.go` and the hooks in `set.go`.** With no log installed, the only cost in `Add`/`Remove` is one atomic load and one counter increment.
- [ ] **Step 4: Run the Step 2 command plus `go test ./src/internal/ds/vectorset` and `go test -run x -bench 'Add|Search' -benchmem ./src/internal/ds/vectorset` on .50, before and after.** Expect PASS, and benchmarks within noise.
- [ ] **Step 5: Commit** `feat(vectorset): set versions, change log and GPU accessors`.

### Task 3: `gpu/` module, backend interface and CPU backend

**Files:**
- Create: `gpu/go.mod`, `gpu/internal/backend/backend.go`, `gpu/internal/backend/cpu.go`, `gpu/internal/backend/cpu_test.go`, `gpu/internal/store/store.go` (mirrors and the memory budget), `gpu/internal/store/store_test.go`
- Modify: `Makefile` (add `test-gpu` that runs `go test ./...` in `gpu/`, and `test-gpu-cuda` with `-tags cuda`)

**Interfaces:**
- Consumes: `gpuproto.*`.
- Produces:
  - `type Backend interface { Name() string; Device() (name string, cc uint16, memTotal, memFree uint64); Alloc(quant gpuproto.Quant, dim, capacity int) (Mirror, error); }`
  - `type Mirror interface { Put(m *gpuproto.MirrorPut) error; Free(slots []uint32) error; Search(queries [][]byte, qranges []float32, k int) ([][]uint32, [][]float32, error); Bytes() uint64; Release() }`. `Search` is one batch with exact top-k per query, nearest first. Distances come from `gpuproto.DistQ8`/`DistF32` semantics.
  - `func NewCPU(threads int) Backend`
  - `store.New(b Backend, limit uint64) *Store` and `(*Store).Create(id uint64, q gpuproto.Quant, dim, capacity uint32) error`, `Get(id) (Mirror, bool)`, `Drop(id)`, `DropAll()`, `Used() uint64`. `Create` refuses with a reason when `Used()+need > limit`. Capacity grows by doubling on a `Put` past the end, within the same budget check.

- [ ] **Step 1: Write the failing tests.**
  - `TestCPUSearchExact`: 20,000 random Q8 and F32 vectors at dim 100, a batch of 64 queries, k=10. Results equal a brute-force sort with `gpuproto.Dist*`, bit-identical distances.
  - `TestCPUFreeExcluded`: freed slots never appear.
  - `TestStoreBudget`: a mirror over the limit is refused and the reason says so. `DropAll` returns `Used()` to 0.
- [ ] **Step 2: Run on .50:** `cd gpu && go test ./...`. Expect FAIL.
- [ ] **Step 3: Implement.** The CPU backend splits slots across `threads` goroutines, each keeping a top-k heap per query, then merges.
- [ ] **Step 4: Run the Step 2 command.** Expect PASS.
- [ ] **Step 5: Commit** `feat(gpu): helper module with backend interface, CPU backend and mirror store`.

### Task 4: Helper process: socket, batcher, protocol

**Files:**
- Create: `gpu/cmd/distcache-gpu/main.go`, `gpu/internal/helper/helper.go` (accept loop, one connection at a time), `gpu/internal/helper/batch.go`, `gpu/internal/helper/helper_test.go`

**Interfaces:**
- Consumes: Task 3's `Store`/`Backend`, `gpuproto`.
- Produces:
  - `helper.Config{Socket string; BatchWait time.Duration; BatchMax int}`, `helper.New(cfg Config, st *store.Store, b backend.Backend, log *slog.Logger) *Helper`, `(*Helper).Serve(ctx context.Context) error`.
  - Protocol behaviour the server relies on:
    - The first frame must be `Hello`. A different `Proto` gets `Error{ErrInternal, "protocol"}` and the connection closes. On any `Hello` the helper calls `DropAll` (one helper per server; the run ID is logged).
    - Frames on one connection are applied in arrival order. A `Search` sees every `MirrorPut`/`MirrorFree` that arrived before it.
    - `MirrorCreate` is answered by `MirrorAck` with the same reqID. `Search` is answered by `Results` or `Error` with its reqID, in any order across reqIDs.
    - A new connection while one is open replaces it.
  - The socket file is created with mode 0600, and a stale file is removed at start. The helper exits on SIGTERM.

- [ ] **Step 1: Write the failing tests.** All of them run with the CPU backend over a temp socket.
  - `TestHelloDropsMirrors`.
  - `TestSearchSeesEarlierPuts`: a put then a search on the same connection finds the new vector.
  - `TestBatching`: 200 searches sent at once reach the backend in at most `ceil(200/BatchMax)+1` `Search` calls, using a counting backend wrapper.
  - `TestBadProtoVersion`.
  - `TestSocketMode`: the socket file's mode is 0600.
  - `TestSearchUnknownMirror`: gets `ErrNoMirror`.
- [ ] **Step 2: Run on .50:** `cd gpu && go test ./internal/helper`. Expect FAIL.
- [ ] **Step 3: Implement.** The batcher is one goroutine per mirror with a pending queue. It flushes at `BatchMax` or after `BatchWait` from the first queued query. A reader goroutine plus a single writer guarded by a mutex handle the connection. `main.go` parses the Global Constraints flags, and `--backend` defaults to `cuda` when built with the tag, else `cpu`.
- [ ] **Step 4: Run the Step 2 command and `cd gpu && go vet ./... && go build ./cmd/distcache-gpu`.** Expect PASS.
- [ ] **Step 5: Commit** `feat(gpu): distcache-gpu helper process with batching`.

### Task 5: Server-side helper client and config

**Files:**
- Create: `src/internal/server/gpu_client.go`, `src/internal/server/gpu_config.go`, `src/internal/server/gpu_fake_test.go` (an in-process fake helper built on `gpuproto` and `gpuproto.Dist*`, brute force), `src/internal/server/gpu_client_test.go`
- Modify: `src/internal/server/server.go` (start the client in `Start`, stop it in `shutdown`)

**Interfaces:**
- Consumes: `gpuproto`.
- Produces:
  - Config handles, registered like `vsetForceSingleThread`:
    - `vsetGPU` (ModuleEnum `auto|off|truth-only`)
    - `vsetGPUSocket` (ModuleString, default `""`)
    - `vsetGPUMinSize` (ModuleInt, default 100000, min 1)
    - `vsetGPUBusy` (ModuleInt, default 0, min 0)
    - `vsetGPUMaxCount` (ModuleInt, default 1000, min 1)
    - `vsetGPUTimeoutMs` (ModuleInt, default 50, min 1, max 10000)
  - `type gpuClient struct` on `Server` as `s.gpu *gpuClient`:
    - `func (g *gpuClient) connected() bool`: a single atomic load.
    - `func (g *gpuClient) search(ctx context.Context, mirror uint64, k int, q []byte, qr float32) ([]uint32, []float32, error)`
    - `func (g *gpuClient) send(kind gpuproto.Kind, msg …) error`: ordered, under one write mutex.
    - `func (g *gpuClient) stats() gpuStats`.
  - The client dials `vset-gpu-socket` (or `<dir>/distcache-gpu.sock`) at start and every 5 s while not connected. It logs the first failure only and logs a successful connect once. It sends `Hello` with a random 16-byte run ID chosen at server start. On disconnect, in-flight searches fail at once, every mirror is marked stale (`onDisconnect` hook, used by Task 6), and `connected()` becomes false. `vset-gpu off` closes the connection and stops dialling.
  - `type gpuStats struct{ Connected bool; Device string; CC uint16; MemUsed, MemTotal uint64; Mirrors int; RoutedTruth, RoutedBusy uint64; Fallback map[string]uint64; Batches, Queries, GPUNanos uint64 }`. The fallback reasons are `stale`, `version`, `timeout`, `error`, `nomirror`.

- [ ] **Step 1: Write the failing tests** (in-process server via `testutil.StartServer`, fake helper on a temp socket).
  - `TestGPUClientConnectsAndReconnects`: kill the fake and restart it; the client reconnects within 6 s, and the log has one failure line.
  - `TestGPUClientNoSocketNoCost`: no socket file; `connected()` is false and the server answers `PING`.
  - `TestGPUClientWrongProto`: a fake that answers proto 2 is not used, with one log line.
  - `TestGPUConfigLive`: `CONFIG SET vset-gpu off` disconnects, `auto` reconnects, and `CONFIG GET vset-gpu*` shows the six parameters with their defaults.
- [ ] **Step 2: Run on .50:** `go test ./src/internal/server -run 'GPUClient|GPUConfig'`. Expect FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run the Step 2 command and `go vet ./src/internal/server`.** Expect PASS.
- [ ] **Step 5: Commit** `feat(server): distcache-gpu socket client and vset-gpu settings`.

### Task 6: Mirrors: create, upload, keep current, free

**Files:**
- Create: `src/internal/server/gpu_mirror.go`, `src/internal/server/gpu_mirror_test.go`

**Interfaces:**
- Consumes: Task 2 (`ChangeLog`, `CopySlots`, `Drain`, `Version`, `UID`, `Slots`, `GPUQuant`), Task 5 (`gpuClient.send`, `onDisconnect`).
- Produces:
  - `type gpuMirror struct { db int; key string; set weak.Pointer[vectorset.Set]; log *vectorset.ChangeLog; sentVersion atomic.Uint64; state atomic.Int32 /* uploading, current, stale */ }` in `s.gpuMirrors` (`sync.Map` keyed by uid).
  - `func (s *Server) gpuMirrorFor(set *vectorset.Set, db int, key string) (m *gpuMirror, current bool)`. It is called under the read lock from Task 7. It returns the mirror and whether `m.sentVersion == set.Version()`, the log is empty, and state is current. When no mirror exists and the set qualifies (`Len() >= vset-gpu-min-size`, `GPUQuant` ok, helper connected), it starts a creation in the background and returns `nil, false`.
- Creation and upload (one goroutine per mirror; the order of these steps is the correctness argument):
  1. Send `MirrorCreate{uid, quant, dim, capacity: Slots()}` and wait for `MirrorAck`. If refused, remember the refusal and do not retry until the set's `Len()` doubles or the helper reconnects.
  2. Repeat until all slots are sent:
     1. Take the key's shard read lock.
     2. Check that the key still holds this set. If not, drop the mirror.
     3. On the first round, install the log.
     4. `Drain` the log.
     5. `CopySlots` the next chunk (65,536 slots).
     6. Release the lock.
     7. Send the drained `MirrorFree`, then `MirrorPut`, then the chunk.

     Changes need the write lock, so nothing interleaves inside one locked step, and the helper's state after each step equals the set's state at that moment for the slots already sent.
  3. Mark the mirror current with `sentVersion` set to the version returned by the last `Drain`.
- Keeping current: a sender goroutine per mirror drains every 2 ms while the log is non-empty, using the same lock-drain-release-send step. On overflow it marks the mirror stale and re-uploads through step 2 from slot 0.
- Freeing: a sweeper runs every 2 s. For each mirror it checks whether `set.Value()` is nil, or whether a read-locked lookup of `(db, key)` returns a different value. If so it sends `MirrorDrop`, uninstalls the log and deletes the entry. A renamed set therefore loses its mirror and gets a new one on its next eligible `VSIM` (*builder's call*: simpler than following renames). On a helper disconnect, `onDisconnect` deletes all entries and uninstalls their logs.

- [ ] **Step 1: Write the failing tests.** Use a fake helper; it mirrors in plain Go and exposes its slot contents. Set `vset-gpu-min-size 1000` in the test.
  - `TestMirrorUploadMatchesSet`: 5,000 Q8 elements; after the first eligible `VSIM` and a wait, the fake's slots equal `CopySlots` of the whole set.
  - `TestMirrorFollowsWrites`: 2,000 `VADD`/`VREM` during upload and after it; the final contents are equal and `current` is true.
  - `TestMirrorFreedOnDelete`: the mirror is dropped within 5 s of each of `DEL`, `UNLINK`, `RENAME` away, `FLUSHALL`, a `SET` over the key, and expiry (`PEXPIRE 50`).
  - `TestMirrorOverflowReuploads`: shrink `maxPending` for the test; a write burst marks the mirror stale, then current again.
  - `TestMirrorRefusedNoRetrySpam`: a fake that refuses receives at most 1 `MirrorCreate` until the set doubles.
  - `TestMirrorSmallSetNever`: a set under the minimum size never sends `MirrorCreate`.
  - `TestMirrorBinNever`: a BIN set never sends `MirrorCreate`.
- [ ] **Step 2: Run on .50:** `go test ./src/internal/server -run Mirror -race`. Expect FAIL.
- [ ] **Step 3: Implement `gpu_mirror.go`.** Shard locking uses `ks.ShardSet`/`ks.Lock` as `prepareVAdd` does in `cmd_vectorset.go:244-278`.
- [ ] **Step 4: Run the Step 2 command.** Expect PASS, with no races.
- [ ] **Step 5: Commit** `feat(server): mirror large vector sets to distcache-gpu`.

### Task 7: Route `VSIM ... TRUTH` (thin slice; `auto` routes TRUTH only until Task 10)

**Files:**
- Create: `src/internal/server/gpu_route.go`, `src/internal/server/gpu_route_test.go`
- Modify: `src/internal/server/cmd_vectorset.go` (register `Prepare: prepareVSim` on `vsim`, and have `cmdVSim` consume `c.gpuPrepared`), `src/internal/server/command.go:287` (add `gpuPrepared *gpuPrepared` next to `prepared`), `src/internal/server/netloop_policy_linux.go` (`loopHandOff`), `src/internal/server/client.go` and `netloop_linux.go` (a `onLoop bool` on `Client`, set when a loop registers the connection and cleared in `handOff`)

**Interfaces:**
- Consumes: Tasks 2, 5 and 6.
- Produces:
  - `type gpuPrepared struct{ version uint64; slots []uint32; dists []float32 }`.
  - `func prepareVSim(ctx *Ctx)`. It returns at once, before parsing, when `s.gpu == nil || !s.gpu.connected() || vset-gpu == off`. Otherwise it parses `VSIM` with the same parser as `cmdVSim`, extracted into `vsParseSim(args) (simArgs, errText)` so both paths share it.
    - It routes only when all of these hold: no `FILTER`; `COUNT <= vset-gpu-max-count`; the reason is `TRUTH` (or the busy reason from Task 10); the client is not `onLoop` unless the search is a `TRUTH`.
    - Under the read lock it does the lookup, takes `gpuMirrorFor`, and computes `QueryVector` (after `Project` for REDUCE sets, and `ELE` reads the stored vector as `cmdVSim` does). It records `Version()`, then releases the lock.
    - It then calls `s.gpu.search` with `context.WithTimeout(vset-gpu-timeout-ms)` and `k = COUNT`. On success it sets `ctx.gpuPrepared`; otherwise it counts the fallback reason and leaves the field nil.
    - It recovers panics the way `prepareVAdd` does.
  - `cmdVSim`: when `c.gpuPrepared != nil` and the set's `Version()` still equals it, the handler builds the reply from `ResultsFromSlots`, and on a false return falls back to `Search`. Otherwise it calls `Search` as today and counts `version`. Reply writing is shared and unchanged.
  - `loopHandOff`: for `vsim`, return `loopLeaveWait` only when `s.gpu != nil && s.gpu.connected() && vset-gpu != off` and an argument equals `TRUTH` (case-insensitive). Otherwise stay.

- [ ] **Step 1: Write the failing tests** (fake helper, `vset-gpu-min-size 1000`, 5,000 elements).
  - `TestRouteTruthUsesHelper`: `VSIM ... TRUTH COUNT 10` is answered and the fake counted 1 search.
  - `TestRouteReplyIdenticalToCPU`: for each case, `Render` of the reply with the helper equals `Render` with `vset-gpu off`. The cases are: `WITHSCORES`, `WITHATTRIBS`, both together, `COUNT 1`, `COUNT 6000`, `EPSILON 0.3`, `ELE`, a `REDUCE` set, Q8 and NOQUANT. Distances are compared exactly. If two results tie, compare as sets.
  - `TestRouteVersionChangeFallsBack`: the fake blocks the search until the test does a `VADD`; the reply is the CPU's for the new state and `fallback version` is counted.
  - `TestRouteTimeoutFallsBack`: the fake never replies; the reply arrives within 50 ms plus the CPU time and counts `timeout`.
  - `TestRouteHelperDiesMidBatch`: closing the fake during a search gives a CPU reply and counts `error`.
  - `TestRouteNoLockHeld`: while the fake blocks a routed search, `VADD` on the same key completes within 10 ms.
  - `TestRouteFilterStaysCPU`: a `FILTER` search never reaches the fake.
  - `TestRouteSkippedInMulti`: a search inside `MULTI` never reaches the fake.
  - `TestRouteNormalVSIMNotRoutedYet`: with `auto`, a non-TRUTH `VSIM` never reaches the fake (until Task 10).
  - `TestLoopHandOffVSIM` (`netloop_policy_linux_test.go`): `VSIM k ... TRUTH` with a connected helper gives `loopLeaveWait`; without TRUTH, or with no helper, it gives `loopStay`.
- [ ] **Step 2: Run on .50:** `go test ./src/internal/server -run 'Route|LoopHandOff' -race`, and `go test ./src/internal/server -run 'VSim|VectorSet'` for existing behaviour. Expect FAIL on the new tests only.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run the Step 2 commands, then the integration suite `make test-integration` on .50.** Expect PASS.
- [ ] **Step 5: Commit** `feat(server): route VSIM TRUTH to distcache-gpu with CPU fallback`.

### Task 8: CUDA backend

**Files:**
- Create: `gpu/internal/backend/cuda.go` (`//go:build cuda`, cgo), `gpu/internal/backend/kernels.cu`, `gpu/internal/backend/kernels.h`, `gpu/internal/backend/cuda_test.go` (`//go:build cuda`), `gpu/build/Dockerfile.dev` (`nvidia/cuda:12.4.1-devel-ubuntu22.04` plus Go 1.27, used for building and testing on .196), `gpu/Makefile` (nvcc → `libdckernels.a`, then `go build -tags cuda`)

**Interfaces:**
- Consumes: Task 3's `Backend`/`Mirror`.
- Produces: `func NewCUDA(device int) (Backend, error)`, which returns an error and no panic when no device is present. In `main.go`, `--backend cuda` falls back to `cpu` with one log line if that fails.
- Kernel rules (the parts the tests pin):
  - Q8 dot products accumulate in `int32`, with no exactness bound on dimension. The distance is computed with exactly `distQ8`'s float32 expression.
  - F32 uses one accumulation chain per (query, slot) pair in `distF32`'s order: two accumulators over blocks of 8, then the tail. That keeps it bit-identical.
  - Build with `nvcc -arch=sm_52 -gencode arch=compute_52,code=compute_52 -fmad=false -O3`.
  - Free slots are skipped via a live mask on the device. Top-k selection, tiling and streams are the builder's choice.
- Memory: `Bytes()` covers the vectors, ranges and mask; `Device()` reports `cudaMemGetInfo`.

- [ ] **Step 1: Write the failing tests** (`-tags cuda`). The first three compare against `NewCPU` and the reference distances.
  - `TestCUDAMatchesCPU`: random sets at dims 3, 100, 768 and 1536, Q8 and F32, 200,000 vectors, batches of 1, 64 and 256, k = 1, 10 and 1000. Slots equal and distances bit-identical; equal-distance ties are compared as sets.
  - `TestCUDAGlove`: the GloVe-100 train file from `~/distcache-ci/vb3-c3f0813/data`, Q8, 1,000 test queries; equal to the CPU backend.
  - `TestCUDAFreeAndPut`.
  - `TestCUDAOutOfMemory`: a mirror larger than the card gives an error and no crash.
- [ ] **Step 2: Build on .196** with `docker build -f gpu/build/Dockerfile.dev` in a fresh directory, then run `go test -tags cuda ./internal/backend` in a container with `--device nvidia.com/gpu=all`. Expect FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run Step 2 again, plus the Task 4 helper tests with `--backend cuda` (`HELPER_BACKEND=cuda` env read by the tests).** Expect PASS. Record batch timings at 1, 64 and 256 in the report.
- [ ] **Step 5: Commit** `feat(gpu): CUDA backend for sm_52 and newer`.

### Task 9: vectorbench `-truth`, and Gate 1 on .196

**Files:**
- Modify: `src/cmd/vectorbench/main.go` and the search code there (`-truth` flag adds `TRUTH` to every `VSIM`; the output and CSV gain a `truth` column)
- Create: `~/distcache-work/vector-gpu-bench/gate1.sh` (not in the repo)

- [ ] **Step 1: Test:** `TestTruthFlagSendsTruth` in `src/cmd/vectorbench`, against an in-process server: with `-truth`, recall@10 is 1.000 on a 2,000-vector random set.
- [ ] **Step 2: Implement and run it on .50.** Commit `feat(vectorbench): -truth sends VSIM ... TRUTH`.
- [ ] **Step 3: Gate 1.** On .196, in containers, run GloVe-100 Q8 (load once, `-cleanup=false`), then `-truth -clients 1,8,50,100 -duration 20s` twice, first with no helper and then with the CUDA helper. Server on CPUs 0,1,4,5 and load on 2,3,6,7, as in `vb3-host.sh`.
  - Pass: the helper's searches/s are at least 3x the no-helper searches/s at 50 clients, and recall is 1.000 in both.
  - Fail: stop and report the numbers to the owner. Do not start Task 10.

### Task 10: Busy routing of normal `VSIM`, and Gate 2

**Files:**
- Modify: `src/internal/server/gpu_route.go`, `src/internal/server/cmd_vectorset.go` (an in-flight counter `s.vsimInFlight atomic.Int64` around `Search`), `src/internal/server/gpu_route_test.go`

**Interfaces:**
- Produces: the busy reason in `prepareVSim`. Under `vset-gpu auto`, a normal `VSIM` is routed when the client is not `onLoop` and `s.vsimInFlight.Load() >= busy`, where `busy` is `vset-gpu-busy`, or `runtime.GOMAXPROCS(0)` when that is 0. It is counted as `RoutedBusy`. `truth-only` never routes it.

- [ ] **Step 1: Write the failing tests.**
  - `TestBusyRoutes`: `CONFIG SET vset-gpu-busy 1` and 8 parallel clients; the fake sees normal searches, and replies are exact (equal to `TRUTH`).
  - `TestBusyTruthOnlyMode`: with `truth-only`, normal searches never reach the fake.
  - `TestBusyEpollStays` (Linux, `net-mode epoll`): the fake never sees a normal search.
- [ ] **Step 2: Run on .50:** `go test ./src/internal/server -run Busy -race`. Expect FAIL, then implement, then PASS.
- [ ] **Step 3: Commit** `feat(server): route normal VSIM to the GPU when the CPU is saturated`.
- [ ] **Step 4: Gate 2 on .196.** Use the setup from Gate 1, run without `-truth`, at clients 50 and 100, comparing no helper, `auto` at the default busy level, and `auto` with `vset-gpu-busy` at 2x and 0.5x GOMAXPROCS.
  - Pass: at both client counts, some setting gives higher searches/s than no helper, and its p99 is no worse. Set that busy level as the documented default: change the default `vset-gpu-busy` if it is not GOMAXPROCS.
  - Throughput rises but p99 is worse: change the default `vset-gpu` to `truth-only`.
  - Either way, report the table to the owner.

### Task 11: `INFO gpu` and the console

**Files:**
- Modify: `src/internal/server/cmd_server.go` (a `gpu` section after `keyspace`, off by default, included in `all` and `everything`), `src/internal/web/server_pages.go` plus a new `src/internal/web/server_gpu.go` (a "GPU" tab, shown only when `INFO gpu` reports `gpu_helper:connected` or `gpu_helper:disconnected`), and tests beside each.

**Interfaces:**
- Produces: the `INFO gpu` fields, in this order: `gpu_helper` (`connected`/`disconnected`/`off`), `gpu_device`, `gpu_compute`, `gpu_mem_used`, `gpu_mem_total`, `gpu_mirrors`, `gpu_routed_truth`, `gpu_routed_busy`, `gpu_fallback_stale`, `gpu_fallback_version`, `gpu_fallback_timeout`, `gpu_fallback_error`, `gpu_fallback_nomirror`, `gpu_batches`, `gpu_avg_batch`, `gpu_avg_batch_us`.

- [ ] **Step 1: Write the failing tests.**
  - `TestInfoGPUSection`: with a fake helper, all fields are present in that order. With `vset-gpu off`, `gpu_helper:off`. Plain `INFO` has no `# Gpu` section.
  - `TestServerGPUTab` (web): the tab renders the fields, and is absent when the helper is off.
- [ ] **Step 2: Run on .50:** `go test ./src/internal/server -run InfoGPU` and `go test ./src/internal/web -run ServerGPU`. Expect FAIL, then implement, then PASS.
- [ ] **Step 3: Commit** `feat: INFO gpu section and console GPU tab`.

### Task 12: Packaging and docs

**Files:**
- Create: `deploy/docker/Dockerfile.gpu`, `deploy/docker/gpu-entrypoint.sh`, `deploy/systemd/distcache-gpu.service`, `docs/guides/<next number>-gpu.md`
- Modify: `docs/vector-sets.md` (GPU section: when routing happens, that routed normal searches return exact results, NOQUANT bit-identical, FILTER/BIN stay on the CPU), the config reference doc listing module params, `README` (no marketing yet), `Makefile` (`docker-gpu` target), CLAUDE.md (one line on `gpu/` and `src/gpuproto`)

- `Dockerfile.gpu`: the build stage is `nvidia/cuda:12.4.1-devel-ubuntu22.04` plus Go, building `distcache-gpu -tags cuda` and the normal server. The run stage is `nvidia/cuda:12.4.1-runtime-ubuntu22.04`.
- `gpu-entrypoint.sh`: if `nvidia-smi -L` succeeds, start `distcache-gpu --socket /data/distcache-gpu.sock &`, then `exec distcache-server "$@"`, with the server's `dir` set to `/data`. With no GPU it runs only the server.
- The tag is `distcache:<version>-gpu`, built locally only. Publishing needs separate Docker Hub approval.
- The systemd unit runs `distcache-gpu` before `distcache-server.service` (`Before=`), as the same user, with the socket in the server's `dir`.

- [ ] **Step 1: Build the image on .196** with `docker build -f deploy/docker/Dockerfile.gpu -t distcache:dev-gpu .` from a fresh copy of the tree. Run it with `--device nvidia.com/gpu=all` and without, on ports that are not in use. With the GPU, `INFO gpu` shows `gpu_helper:connected` and the device name. Without it, the server runs and shows `gpu_helper:disconnected`.
- [ ] **Step 2: Run the smoke suite against the GPU container** (`SMOKE_ADDR`): `make test-smoke` passes.
- [ ] **Step 3: Regenerate docs and check them:** run `make docs-commands`, and `go vet ./...` on the Mac for touched packages.
- [ ] **Step 4: Commit** `build: GPU Docker image, systemd unit and GPU guide`.

### Task 13: No-helper performance gate on .50

- [ ] **Step 1: Run vectorbench (GloVe-100 Q8, clients 1/8/50) and the race jobs on .50**, with master `c3f0813` and this branch built the same way, the branch's `vset-gpu` at the default and no helper running, three runs each, alternating.
- [ ] **Step 2: Pass** if the branch's median is within 1% of master's for every row. A failure is a bug in this branch: profile it, fix it, and rerun before anything is merged.
- [ ] **Step 3: Write the table to `~/distcache-work/results/gpu-gate-<date>.md`** and report it.

### After the plan (not tasks here)

The full benchmark matrix comes next: on .196, Redis 8.12.2 HNSW and TRUTH, DistCache CPU HNSW and TRUTH, and DistCache + GPU `auto`; then the LAN run with the server on .196 and load from .50. The new video follows once those numbers are in. Each step that publishes something (video, README, Docker Hub) needs the owner's approval.
