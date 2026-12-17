# Vector sets

DistCache implements the 13 vector set commands of Redis 8.4 (`VADD`, `VREM`,
`VSIM`, `VDIM`, `VCARD`, `VEMB`, `VLINKS`, `VINFO`, `VSETATTR`, `VGETATTR`,
`VRANDMEMBER`, `VISMEMBER`, `VRANGE`) as the `vectorset` module type. The
behaviour follows `modules/vector-sets/vset.c`, `hnsw.c` and `expr.c` of the
Redis 8.4 branch; the code is written from that behaviour, not copied.

## Where the code is

| File | What |
|---|---|
| `src/internal/ds/vectorset/hnsw.go` | The HNSW graph: slots, distances, quantization, insert, delete and relink, search, random walk |
| `src/internal/ds/vectorset/dot.go`, `dot_amd64.s` | The Q8 dot product, in Go and in AVX2 |
| `src/internal/ds/vectorset/queue.go` | Candidate queue, result heap and the pooled per-search visit marks |
| `src/internal/ds/vectorset/set.go` | `Set`: names, attributes, projection, the operations the commands use |
| `src/internal/ds/vectorset/expr.go`, `json.go` | The `FILTER` expression language and the attribute JSON reader |
| `src/internal/ds/vectorset/codec.go` | Encoded form, validation of untrusted input, the DEBUG DIGEST form |
| `src/internal/ds/vectorset/module.go` | Registration, `MemUsage`, `CloneModule` |
| `src/internal/server/cmd_vectorset.go` | The commands |
| `src/internal/web/explore_catalog_vectorset.go` | Console demos (family `vectorset`) |

## Data layout

Nodes live in slots of one `[]node`; vectors in one flat array of the
quantization's element type (`[]float32`, `[]int8` or `[]uint64` sign
words) indexed by slot; links are slot numbers. A removed node's slot is
reused. Counters of layers, links, link capacity, name and attribute bytes
are kept up to date by every write, so `MemUsage` and `EncodedSize` are O(1).
`CloneModule` copies the flat arrays and carves every node's layers and links
out of two arenas: a 50,000-element, 128-dimension Q8 set (about 25 MB)
clones in about 9 ms with 5,000 allocations (Apple M1).

Vectors are normalised on insert (the norm is kept for `VEMB`), Q8 stores a
per-vector range, BIN one sign bit per component. Arithmetic follows the
scalar C code operation by operation, with explicit `float32` conversions so
no multiply-add is fused; quantized vectors, `VEMB` values and similarity
scores therefore match Redis's.

On x86-64 CPUs with AVX2 the Q8 dot product, where a search spends most of
its time, runs in assembly (`dot_amd64.s`), 32 components per step. It is
integer arithmetic, so the result is bit for bit that of the Go version,
which other CPUs use. `NOQUANT` and `BIN` sets use the Go code everywhere.

`REDUCE` projections are a fixed Hadamard sign pattern scaled by
`1/sqrt(input dim)`, a function of the two dimensions only, so the matrix is
computed on the fly instead of stored or serialized.

Searches only read the set: the visit marks and queues come from a
`sync.Pool`, so `VSIM` runs under the shared shard read lock and several
searches on one key proceed in parallel.

## Adding in parallel

Most of an insertion is the search for the new element's neighbours, which
only reads the set. With `CAS`, `VADD` does that search under the shard read
lock (`prepare.go`), next to `VSIM` and other `VADD ... CAS`, and takes the
write lock just to link the element. Inserts that finish searching while
another holds the lock are linked together by the shard's combiner.

The search is thrown away, and made again under the write lock, if a
candidate was removed or updated in between, the key was replaced, or the
element appeared. Elements added by others in between are not considered as
neighbours, as in Redis, so sets under 1,000 elements are not prepared.
Without `CAS`, inside `MULTI` or a script, with `REDUCE`, or with
`vset-force-single-threaded-execution yes`, the whole command runs under the
write lock.

## Persistence and replication

The encoded form (version 1) holds the whole graph with links as ordinals in
slot order, so a load does not rebuild it and clones, decodes and re-encodes
give identical bytes. `Decode` checks every field: dimensions, M, level
bounds, link counts against their limits, link targets in range and on a
node that has the layer, no self or repeated link, reciprocity (a salted
hash of every directed link must cancel out), unique names, and sizes
against the payload length; node and vector arrays grow as nodes are read and
long strings are read in chunks, so a forged snapshot length cannot make it
allocate more than the stream delivers. A projection over the size bound is
refused.

Replicas and the AOF receive the commands; a replica builds its own graph
with its own random levels. DEBUG DIGEST therefore hashes a graph-free form
(`storage.DigestModuleValue`): elements in name order with their stored
vector, norm, Q8 range and attribute, so master and replica digests agree.

`COPY` makes an independent deep copy, graph included. This is a DistCache
extension: Redis replies `ERR not supported for this module key`.

## GPU search

An optional helper, `distcache-gpu`, can answer large exact searches on an
NVIDIA GPU; see the [GPU guide](../guides/12-gpu.md) for setup. What matters
for the vector-set code:

- A set with at least `vset-gpu-min-size` elements (default 100000) gets a
  mirror in the helper while one is connected. Changes reach it as slot
  updates recorded under the write lock; a mirror that fell behind is not
  used until it is current again.
- `VSIM ... TRUTH` is routed to the GPU whenever the set has a current mirror.
  In `auto` mode (opt-in; the default is `truth-only`) a normal `VSIM` is
  routed too while the CPU is saturated (`vset-gpu-busy` goroutines waiting
  for a CPU, sampled from the Go run queue). `FILTER`, `BIN` quantization and a
  `COUNT` above `vset-gpu-max-count` always stay on the CPU.
- A routed normal `VSIM` returns exact results, what `TRUTH` returns, not the
  approximate answer HNSW would give. That is a more accurate answer to the
  same query.
- Q8 distances and `WITHSCORES` values are identical to the CPU's. With
  `NOQUANT` the GPU is built to give the same bits as the CPU's sum; the
  same caveat as on the CPU applies to elements with equal distances, which
  may come in another order.
- No shard lock is held while waiting for the helper. If the set changed in
  the meantime, or the helper is slow, behind or gone, the search runs on the
  CPU and the client sees no error; `INFO gpu` counts the fallback.

## Differences from Redis

- Redis runs `VSIM`, and `VADD ... CAS`, on threads. Here a command runs on
  its connection's goroutine; `NOTHREAD` is accepted and changes nothing.
  `VADD ... CAS` still adds in parallel, see below.
- Redis replicates `VADD` only when it adds an element, so an update of an
  existing element's vector never reaches replicas or the AOF. DistCache
  propagates updates too.
- An element added with `SETATTR ""` keeps an empty attribute (counted by
  `attributes-count`, as in Redis); Redis loses it on RDB reload, DistCache
  keeps it.
- The projection matrix is not stored, so it costs CPU on every
  `VADD`/`VSIM` instead of memory once. To bound that cost, creating a set
  whose input dimension times `REDUCE` dimension exceeds 2^26 fails with
  `ERR REDUCE projection too large: ...` (65536 -> 1024 is allowed); Redis
  accepts any size and allocates the matrix.
- Results with exactly equal distances may come in a different order.
- `VRANDMEMBER` with a count above a fifth of the set walks slots in order
  from a random element, where Redis walks its insertion-ordered node list.
  With a smaller count the random walks are bounded (10 × count + 100); if
  they find too few distinct elements the rest come from a slot scan. Redis
  keeps walking, forever if the graph is split.
- When the entry point is removed, the new one is always a node of the
  highest level (Redis may pick a lower one and fix it on load).
- `FILTER` compilation is linear in the expression length (Redis's lexer is
  quadratic on long operator runs); results and error positions are the same.

Like Redis, a set of many duplicate vectors builds a fragmented layer-0
graph: few elements are reachable from the entry point, so `VSIM` recall
drops (`TRUTH` still scans everything). Keep vectors distinct.
- The encoded form is DistCache's own (DUMP payloads are not RDB).
