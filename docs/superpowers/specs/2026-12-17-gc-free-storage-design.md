# GC-free entry storage (cluster-speed C4): design

Date: 2026-12-17. Status: **draft, waiting for the owner's approval.** Nothing
here is built yet. Every number marked *estimate* is arithmetic, not a
measurement; Phase 0 replaces them with measured values.

## 1. In one paragraph

Keep the shards and their locks exactly as they are, but inside each shard
replace `map[string]*Entry` with our own pointer-free hash table plus large
`[]byte` pages that hold the keys and small string values packed end to end.
The Go garbage collector does not look inside memory that has no pointers, so
millions of small keys cost it almost nothing to mark. Lists, hashes, sets,
sorted sets, streams, module values, compressed and large strings stay what
they are today (a heap `*Entry`), reached through a small side table. The new
engine is chosen at startup with `storage-engine packed` (default stays `map`),
and is built in phases, each one measured against the race and against
single-node `bench-compare` before the next starts.

## 2. Why

From the two-machine cluster race (Redis 8.12.2 vs DistCache 2.1.0 at
c3f0813, 3 nodes per machine): Redis 1.21x faster, SET p99 2.84 ms vs
3.76 ms, **RSS per node 354 MB vs 1,147 MB**. The profile shows GC at about
20% of CPU (heap ~470 MB per node, 7 cycles), Go map growth at 9%, and SET
probing the map twice. The race inserts a growing set of new keys, which is
the worst case for both GC and map growth. A larger GC heap floor already
helped a little (57 to 53 s) and is not the answer by itself.

### Where a small key's memory goes today (*estimate*)

For a redis-benchmark SET (key about 22 bytes, value 3 bytes):

| Piece | Today (map engine) | GC must scan it? |
|---|---|---|
| Map slot (key string header + `*Entry`) at ~80% load | ~30 B | yes |
| Key string bytes | 24 B object | no, but it is one more object to mark |
| `Entry` (value interface, expiry, mem, lru, lfu) | 48 B object | yes |
| `[]byte` boxed into the `any` value | 24 B object | yes |
| Value bytes | 8 B object | no |
| **Total** | **~135 B, 4 heap objects** | 3 of them hold pointers |

Go then keeps up to twice the live heap before collecting (GOGC=100), so the
resident cost is roughly 270 B per key. Redis spends about 60 to 70 B. In the
packed engine the same key is a 32 B table slot (~38 B at 85% load) plus a
~32 B record in a page: **~70 B and zero heap objects per key**.

## 3. Goals, non-goals, anti-goals

**Goals**
1. GC CPU in the cluster race down from ~20% to under 5%.
2. RSS per node in the race down by at least 40% (target 600 MB or lower,
   stretch 450 MB).
3. One probe per SET (find-or-insert), and no stop-the-world style map growth
   cost on the insert path.
4. No regression on any single-node `bench-compare` test (strings or any
   other family), at 1 client and at high concurrency.

**Non-goals**
- Repacking lists, hashes, sets, zsets or streams. They keep their Go
  structures; a key holding one costs what it costs today.
- Changing the shard count, the lock scheme, the SCAN cursor format or the
  snapshot (DCSNAP) format.
- Windows support for anything new (it is deferred project-wide; the
  recommended design is portable Go anyway).

**Anti-goals (things this must never do)**
- Change any reply, error, or observable behaviour versus Redis 8.4. Redis
  compatibility is a hard constraint.
- Add a dependency. Root module stays standard library only.
- Slow the default (`map`) engine at all. The switch must be free when off.
- Use `unsafe`. **Stance:** the design needs none. Keys are compared with
  `string(b) == key`, which Go compiles without allocating; hashes come from
  `hash/maphash`; slot fields are plain integers and `atomic.Uint32`, which
  keep the slot array pointer-free. If a later profile shows one spot that
  truly needs `unsafe`, it goes in one function in one file, with a lifetime
  comment, and comes back to the owner for approval first.
- Use memory outside the Go heap (mmap) in the first version. See Approach C.

## 4. Approaches

### A. Packed shard store: own pointer-free table + byte pages + side table (recommended)

Per shard and per database: an open-addressing table of 32-byte slots with no
pointers, pages of 64 KiB (`[]byte`, which Go allocates as "no scan"), and an
`objs []*Entry` side table for the values that stay Go objects.

- GC: marks a handful of page headers and the side table per shard, not one
  object per key. Small string keys cost the GC nothing.
- Speed: one hash per command serves both shard choice and table index (today
  we hash twice: `ShardOf` and then the Go map). SET does a single
  find-or-insert. Growth copies 32-byte integer slots with no rehashing of
  keys, because the slot keeps 32 bits of the hash.
- Cost: the most new code (estimate 1,500 to 2,500 lines plus tests): a hash
  table, page allocator, compaction, and the compatibility path.

### B. Go map with pointer-free key and value, plus byte pages

`map[uint64]uint64` (key hash to page location) per shard and database, with
the key and value bytes in pages, and a small overflow `map[string]...` for
the rare 64-bit hash collision. Go allocates maps whose key and value types
hold no pointers as "no scan", so the GC win is most of A's.

- Less code (roughly half of A), and the hash table itself is Go's, well
  tested.
- But it keeps the two-probe SET (lookup, then insert) and the Go map growth
  cost (9% in the profile) that A removes, random sampling still depends on
  map iteration order, and the collision side path is rarely exercised code
  that must still be right.

### C. Approach A with pages outside the Go heap (`syscall.Mmap`)

Same as A, but pages come from anonymous mmap.

- Best RSS: page memory no longer counts toward the GC's heap goal, so Go's
  "keep twice the live heap" rule applies only to the small scanned part.
- But a stale reference to an unmapped page is a crash, not a harmless read;
  Linux and macOS only; `INFO memory` and `MEMORY` stats must add up a second
  memory pool by hand. Too much risk for a first version.

### Recommendation

**A**, with C kept as an optional later phase only if A misses the RSS target.
B would get much of the GC win but leaves two of the three profile hot spots
(double probe, map growth) in place, and those are part of why we lose the
race.

One honest caveat for A: pages are still Go heap, so they count toward the
GC's heap goal. The RSS win comes from (1) about half the bytes per key and
(2) marking becoming so cheap that we can afford to collect sooner. Phase 4
teaches the existing `gcfloor` package to size the heap goal by the scanned
part, and that is measured separately.

## 5. Data layout (approach A)

```
Shard (unchanged: RWMutex, combiner, counters)
 └─ dbs[d]  one store per database
     ├─ table   []slot            power of two, linear probing, ≤ 85% full
     ├─ pages   [][]byte          64 KiB each (first ones smaller, 4 KiB doubling)
     ├─ objs    []*Entry          values that stay Go objects; free-index list
     └─ counters                  live keys, volatile keys, live/dead bytes per page

slot (32 bytes, no pointers)
  hash    uint32   top 32 bits of maphash(key); 0 = empty, 1 = deleted
  kind    uint8    packed string | object
  flags   uint8
  _       uint16
  lru     atomic.Uint32
  lfu     atomic.Uint32
  ref     uint64   packed: page<<32 | offset   object: index into objs
  expire  int64    unix ms, 0 = no TTL

record in a page (8-byte aligned)
  | flags | key len (uvarint) | value len (uvarint) | key bytes | value bytes | pad |
```

- **Every key lives in a page**, including object keys (their record just has
  no value bytes). Iteration, key comparison and compaction are the same for
  all keys.
- **Packed values:** plain strings up to `packed-value-max` bytes (proposed
  default 512). Bigger strings, compressed strings and every non-string type
  are objects. An object slot's `*Entry` is authoritative for its value,
  expiry and access data, exactly as today.
- **Slot index:** the shard comes from the low bits of the key's maphash (or
  the cluster slot in cluster mode); the table index and the 32-bit tag come
  from the high bits, so they are independent. With 16 bits of index, the
  other 16 bits of tag make a wasted key comparison about 1 in 65,000.
- **Deletes** leave a "deleted" slot; the table is rebuilt in place when
  deleted slots pass a quarter of capacity. Slots never move between
  rebuilds.

## 6. How it works

**Lookup:** hash once, walk slots from the index, compare tag, then compare
the key bytes in the page. **SET:** the same walk remembers the first free
slot, so a miss inserts there with no second probe.

**Writing a value** appends a new record to the shard's current page and
marks the old record dead. Values that only change size within their record
(INCR on a counter) may be rewritten in place by native code paths that hold
no view of the old bytes.

**Reading a value** gives the handler a `[]byte` view into the page. The rule
is simple: **a view is valid until the command ends.** It holds because old
records are only marked dead, never overwritten mid-command, and compaction
runs only at command boundaries (after the handler, still under its locks)
or from the cron. Go keeps a page alive while any slice points into it, so
even a broken rule reads stale bytes rather than freed memory. A test-only
mode fills dead and moved records with a poison byte to catch any handler
that breaks the rule.

**Compaction:** each page tracks live bytes. A page under 50% live is
compacted a few records at a time: live records are copied to the current
page and their slot `ref` is updated (found by hashing the key in the
record). An empty page is dropped and the GC frees it. Work per step is
bounded so p99 stays flat.

**Growth:** at 85% load the table doubles. Rebuilding copies 32-byte slots
using the stored hash, without reading pages. A shard holds 1/256 of the
keys (about 16,000 slots per shard at 4 million keys), so a doubling is
expected to take tens of microseconds. If p99 shows otherwise, we switch to
Redis-style incremental rehashing; that is a Phase 3 decision based on
numbers.

**Concurrency:** unchanged. Every structural change (insert, delete,
compaction, growth, promotion) needs the shard write lock. Readers under the
read lock read slots and pages and update `lru`/`lfu` atomically, as they do
on `Entry` today. Multi-key commands still lock shards in ascending order.

**Compatibility path (promotion):** about 275 call sites use `Lookup`,
`Put`, `Peek` and friends, which return `*Entry`. We do not rewrite them all
at once. When code that has not been converted asks for a packed key:
- under a **write** lock, storage turns the key into an object (allocates an
  `Entry`, copies the value), and the caller works exactly as today;
- under a **read** lock, it returns a detached `Entry` copy (one
  allocation), because a read lock may not change the table.

Converted commands use new string-aware methods and keep keys packed. A
packed write to an object key that holds a plain string turns it back into a
packed key. INFO reports `packed_promotions` per command, which tells us
which commands to convert next. Correctness never depends on conversion;
only speed does.

## 7. How each existing feature keeps working

| Feature | In the packed engine |
|---|---|
| Lazy expiry | Same check on `slot.expire` (or the object's `ExpireAt`); replica mode and `IgnoreExpiry` unchanged. |
| Active expiry | The cron walks each table from a rotating cursor, checking `expire`, with a slot budget per tick; stores with no TTL keys are skipped by counter. Replaces the `volatile` map, which is itself pointer-heavy. Redis's active expiry is best-effort too; a full sweep visits every key eventually. |
| Eviction LRU/LFU/random/TTL | Sampling picks random slots (cheaper and more uniform than Go map iteration). `volatile-*` sampling keeps only slots with TTL and falls back to the cursor walk when TTL keys are sparse. LRU clock and LFU counter live in the slot with the same Redis formulas. |
| `Entry.Mem`, `used_memory`, maxmemory | **Phase 3 keeps today's formula** (`EntryOverhead + len(key) + len(value)`), so eviction behaves exactly as now. Real packed cost (slot + record) is an owner decision for later (section 11). |
| BGSAVE copy-on-write, `Preserve`, undo log | `Preserve` clones a packed key into the overlay as a heap `Entry`, as today. `SnapshotShard` can copy a store's table and pages in bulk (two `copy` calls) instead of cloning every key under the lock: faster than today. The undo log reuses overlays, so it is unchanged. |
| SCAN | Cursor is still the shard index; iteration walks the table. Same guarantees as now. |
| KEYS, SCAN MATCH | Glob matching must work on `[]byte` keys so a scan does not allocate one string per key; only matching keys become strings. |
| RANDOMKEY | Random slot probes in a random shard; same fallback walk. |
| DUMP / RESTORE / snapshot codec / AOF rewrite | Format unchanged. The encoder gets key and value bytes straight from the page. |
| Replication, AOF, propagation | Logical commands, key-name based. Unchanged. |
| WATCH, keyspace notifications, client tracking | Key-name based. Unchanged. |
| OBJECT ENCODING | Same rules on the value bytes (`int`, `embstr`, `raw`). |
| OBJECT FREQ / IDLETIME | From slot `lfu` / `lru`. |
| MEMORY USAGE | Same formula as `Mem`. |
| TYPE, SCAN TYPE | Packed means `string`; objects as today. |
| Multi-DB, SELECT, MOVE, COPY | One store per database, created on first write. |
| SWAPDB | Swap two stores per shard (pointer swap, as now). |
| FLUSHDB / FLUSHALL | Drop the store; the GC frees its pages. Counters adjusted as today. |
| Cluster COUNTKEYSINSLOT / GETKEYSINSLOT | Same per-shard walk (one slot lives in one shard). |
| Defrag | `activedefrag` stays an ignored directive. Compaction is our defrag. MEMORY PURGE compacts every store and returns free pages to the OS. INFO gains `packed_pages`, `packed_dead_bytes`. |
| Lua, MULTI/EXEC, combiner | Same handlers, same locks. A view lives until the command ends, which inside EXEC or a script means the individual command. |
| Modules, compressed strings, big strings | Objects. |

## 8. Migration plan

Each phase ends with a measurement on .50 and an owner check before the next.

| Phase | What | Measure; must hold |
|---|---|---|
| 0 Baseline | Go benchmarks for the storage hot paths (lookup hit/miss, insert, overwrite, delete at 10K, 1M, 10M keys) reporting bytes/key and allocations; race and `bench-compare` baselines with GC CPU taken from `runtime/metrics`. No server change. | Replaces the estimates in section 2. |
| 1 Seam | Route the few direct `ForEachInShard` / `SampleShard` / `Peek` style callers outside `storage` through narrow methods (key as `[]byte`, byte-based glob). Default engine only. | `bench-compare` unchanged (noise band). |
| 2 Store | The packed store as a standalone type in `storage`, not wired in. Differential fuzzing against the map engine as oracle (random operations, compare every reply and counter), poison mode, `-race`. | Microbenchmarks: 0 allocations per packed GET/SET; lookup no slower than the Go map at every size. |
| 3 Wire | `storage-engine packed` (startup only; CONFIG SET refused). Native: GET, SET (all options), SETNX/SETEX/PSETEX, GETSET/GETDEL/GETEX, MGET/MSET/MSETNX, INCR family, APPEND, STRLEN, DEL/UNLINK, EXISTS, EXPIRE/TTL families, TYPE. Everything else through promotion. Every suite (unit, integration, functional, e2e, smoke, gateway) runs a second time with the packed engine in CI. | **Go/no-go gate** (section 9). |
| 4 Tune | Bulk snapshot copy, compaction thresholds, GC pacing by scanned heap in `gcfloor`, convert the next commands by `packed_promotions`. | RSS and p99 targets. |
| 5 Default | Owner decides whether `packed` becomes the default. Approach C (off-heap pages) only if RSS is still above target. | Full release test pass. |

## 9. Measurements that decide go / no-go

All on .50 (and .196 for the two-machine race), same setup as the race in
`rules.md`, each run repeated to see the noise.

| Measure | Today | Go if | Stop if |
|---|---|---|---|
| GC share of CPU, 3-node race | ~20% | ≤ 5% | > 10% after Phase 3 |
| RSS per node, 3-node race | 1,147 MB | ≤ 600 MB | < 30% lower |
| Race wall time, 3 nodes/box | 8.60 s (Redis 7.08) | ≤ 7.5 s | not better than today |
| SET p99, race | 3.76 ms | ≤ 3.0 ms | worse than today |
| Single node `bench-compare`, every test, 1 and 50 clients | baseline | within noise or better | any test > 2% slower outside noise |
| p99.9 while inserting 0 to 10M keys | baseline | no growth or compaction spikes over 2x baseline | |
| BGSAVE time and extra memory | baseline | not worse | |
| Correctness | all suites green | all suites green on both engines; differential fuzz clean | any reply difference |

## 10. Risks

1. **A view used after its bytes change.** Mitigated by append-on-write,
   compaction only at command boundaries, the poison test mode, and Go keeping
   pages alive (so a bug reads stale bytes, never freed memory).
2. **Hash table bugs** (probe chains, deleted-slot build-up, growth). Mitigated
   by differential fuzzing against the map engine, and INFO stats for longest
   probe and deleted-slot share. Hash flooding is no worse than today: maphash
   is seeded per process.
3. **Two engines to maintain** until the default flips; every storage change
   needs both. CI runs all suites on both.
4. **RSS win smaller than hoped**, because in-heap pages still count toward
   GOGC. That is why Phase 4 and approach C exist, and why RSS is a separate
   gate from GC CPU.
5. **Overwrite-heavy workloads** (hot counters, SET on the same keys) create
   dead bytes and compaction work. In-place rewrite for same-size values and
   bounded compaction steps; measured in `bench-compare`.
6. **Promotion overhead** for unconverted read commands under the packed
   engine (one allocation each). Visible in `packed_promotions`; converted by
   need.
7. **Sparse-TTL workloads** under `volatile-*` eviction sample less well than
   a dedicated volatile set. Measured with a load scenario; a pointer-free
   volatile index can be added if needed.
8. **Size of change.** Estimate 1,500 to 2,500 new lines in `storage` plus
   tests; handlers change only for the converted commands.

## 11. Questions for the owner

1. Approve approach A (with C only as a fallback)?
2. `used_memory` and MEMORY USAGE: keep today's formula (same eviction
   behaviour, numbers no longer match real bytes), or report the real packed
   cost once Phase 3 passes (closer to Redis's meaning, keys fit more per
   maxmemory)?
3. `packed-value-max` default of 512 bytes, or another size?
4. Is the Phase 3 gate (section 9) the right bar to continue?
