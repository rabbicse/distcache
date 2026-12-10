# Vector search with a durable copy in Qdrant and optional GPU search

**Status: DRAFT.** Written 2026-12-10. The request was for in-memory vector
search, durable storage in Qdrant, and use of a GPU, with the defaults left to
the author. Every choice below is a proposal that can be changed. Nothing here
has been measured.

## 1. Summary

| Stage | What you get | Where it runs | Needs |
|---|---|---|---|
| 1. Search in memory | Redis 8.4 vector sets: `VADD`, `VSIM`, `FILTER` | inside the server, on the CPU | being built now (`wave2/vectorset`) |
| 2. Durable copy | selected vector sets mirrored into Qdrant, and a way to load them back | new program, `distcache-sync` | a Qdrant instance |
| 3. GPU search | the same `VSIM` query answered by a GPU | new optional program, `distcache-gpu` | a machine with an NVIDIA GPU |

```
 clients ──VADD/VSIM──► distcache-server  (HNSW in memory, AOF/snapshot)
                              │ replication stream
                 ┌────────────┴─────────────┐
                 ▼                          ▼
          distcache-sync              distcache-gpu ◄──VSIM── clients that
                 │ REST                 (vectors in             want GPU search
                 ▼                       GPU memory)
              Qdrant
```

The server gains vector sets and nothing else. It does not talk to Qdrant or a
GPU, so with both programs off it pays nothing.

## 2. Goals and non-goals

**Goals**
- Vector search compatible with Redis 8.4 clients.
- A copy of chosen vector sets in Qdrant that follows adds, updates, deletes,
  key deletion and expiry.
- Rebuild a vector set in DistCache from Qdrant after data loss.
- Use a GPU where it measurably beats the CPU.
- The server stays standard library only and its command path is unchanged.

**Non-goals**
- Writes made directly to Qdrant flowing back into DistCache continuously.
  Restore is a manual, one-shot command.
- Write-through: a client's `VADD` does not wait for Qdrant.
- GPU code inside the server process.
- Distributed or sharded vector search.

## 3. Stage 1: search in memory

Covered by the vector set work already under way; this design adds nothing to
it. Durability without Qdrant already exists: vector sets are saved by
snapshots and the append-only file like any other key. Qdrant is for keeping
the vectors queryable outside DistCache and for a second copy elsewhere, not a
requirement for surviving a restart.

When it merges, measure recall and queries per second on 100,000 and 1,000,000
vectors. Those numbers are the baseline Stage 3 has to beat.

## 4. Stage 2: `distcache-sync` with a Qdrant target

### 4.1 Approaches

- **A. A companion that attaches as a replica (chosen).** The design already
  drafted in `2026-12-04-write-behind-sync-design.md` (branch
  `write-behind-sync-design`): follow the replication stream, keep a mirror,
  write changes to a database, acknowledge only what is committed. Qdrant is
  one more `Target`. Server unchanged. Qdrant's REST API needs only
  `net/http` and `encoding/json`.
- **B. The server writes to Qdrant itself.** Fewer processes, but a slow or
  down Qdrant would reach the command path. Rejected.
- **C. The application writes to both.** No work here, but the two drift when
  one write fails. Rejected.

My call: build the sync core with Qdrant as its **first** target, ahead of
Postgres from the earlier draft.

### 4.2 Mapping

A rule in the sync config maps key patterns to a collection:

```
qdrant-url http://127.0.0.1:6333
qdrant-api-key-file /run/secrets/qdrant_key
sync vectorset "docs:*" collection docs
```

| DistCache | Qdrant |
|---|---|
| element of a vector set | one point |
| `(db, key, element)` | point ID: a UUIDv5 of the three, so replays overwrite rather than duplicate |
| key, element name | payload fields `_key` (indexed), `_element`, `_db` |
| `VSETATTR` JSON | payload field `attr` |
| vector | the point's vector, distance `Cosine`; the original length is kept in payload field `_norm` |

All keys mapped to one collection must have the same dimension. A key that does
not match is reported and skipped, and shows on the status page.

### 4.3 Changes

The earlier draft writes a changed key's whole state. For a vector set that
would rewrite every point on each `VADD`, so vector sets are synced **per
element**:

| Effect | Qdrant operation |
|---|---|
| `VADD`, `VSETATTR` | upsert the named element, read from the mirror |
| `VREM` | delete that point |
| `DEL`, expiry, type change, `RENAME` source | delete by filter `_db` + `_key` |
| `RENAME` target, `COPY`, `RESTORE` | delete by filter, then upsert every element |
| `FLUSHDB`, `FLUSHALL`, `SWAPDB` | delete or re-tag by `_db` |

Points go in batches (default 500 points or 200 ms) with `wait=true`. The
position is saved in the local state directory after Qdrant confirms the batch.
Delivery is at-least-once; deterministic IDs make a repeat harmless.

### 4.4 Restore

```
distcache-sync restore --collection docs --to 127.0.0.1:6379
```

Scrolls the collection and sends `VADD ... SETATTR` for each point, in
pipelines. It refuses to write into a key that already exists unless given
`--replace`. The restored set has the same elements, vectors and attributes;
the HNSW graph is rebuilt, so search results may differ slightly.

### 4.5 Failure handling

- Qdrant down or slow: the sync retries with backoff; the server is not
  affected. Lag is shown in bytes and seconds.
- Replication backlog overrun or server restart: full resync, then points not
  seen in it are deleted.
- A request Qdrant rejects: stop and report. No change is dropped silently.

### 4.6 Performance gate

Attaching a consumer costs the master what a replica costs it, and that cost is
significant (see `docs/benchmarks.md`). The gates of the earlier draft (§2.3)
apply. The documented setup is to attach `distcache-sync` to a **replica**.

## 5. Stage 3: GPU search

### 5.1 What a GPU can and cannot do here

- Qdrant's own GPU support speeds up **building** its index; its searches run
  on the CPU
  ([Qdrant GPU docs](https://qdrant.tech/documentation/ops-configuration/running-with-gpu/)).
  Turning it on is a Qdrant setting and needs no DistCache code.
- GPU **search** libraries such as NVIDIA cuVS report large gains, mostly in
  vendor benchmarks with big batches on large data sets. Whether it helps this
  workload is unknown until measured.

### 5.2 Approaches

- **A. Only enable GPU indexing in Qdrant.** Free, but DistCache searches get
  no faster. Documented as an option in Stage 2.
- **B. A separate GPU search program (chosen).** `distcache-gpu` follows the
  replication stream, holds the selected vector sets in GPU memory, and answers
  `VSIM` over RESP on its own port. Clients that want GPU search connect to it;
  everyone else is unaffected.
- **C. GPU calls from the server.** Needs cgo and CUDA in a standard-library
  server, and a GPU stall would hold shard locks. Rejected.

### 5.3 Design

- Its own Go module (like `src/test/e2e`), because it needs cgo and CUDA. The
  root module does not import it.
- Search backends behind one interface. First backend: **exact (brute-force)
  search** with cuVS. It has full recall and no index to keep up to date, which
  suits constantly changing data. An approximate index (CAGRA) comes only if
  exact search is too slow.
- Queries that arrive within 1 ms of each other are sent to the GPU as one
  batch.
- Supported: `VSIM` with `ELE`, `VALUES` or `FP32`, `COUNT`, `WITHSCORES`.
  `FILTER` is an error at first, not silently ignored. Writes are refused.
- Results lag the server by the replication delay.
- Memory: 1,000,000 vectors of 768 dimensions need about 3 GB of GPU memory as
  32-bit floats. When a set does not fit, loading fails with a clear error.

### 5.4 Gate

Stage 3 ships only if, on 1,000,000 vectors with the same recall (at least
0.95), it serves **at least 3 times** the queries per second of the CPU
`VSIM` on the same machine. Otherwise it is dropped.

### 5.5 Hardware

The test server (.50) has only Intel integrated graphics, so Stage 3 cannot be
built or measured there. It needs a Linux machine with an NVIDIA GPU, local or
rented. Apple GPUs would need a separate backend and are not planned.

## 6. Order of work

1. Merge vector sets and record the CPU baseline.
2. Sync core (replica link, mirror, batching, position) with the Qdrant target.
3. Restore command.
4. GPU program, once suitable hardware is available.

## 7. Testing

- Sync: unit tests against a fake Qdrant HTTP server; integration tests against
  a real Qdrant container; kill and restart each side mid-load and compare
  point sets with vector set contents.
- Restore: round trip and compare elements, vectors and attributes.
- GPU: compare results with an exact CPU search on the same data; the gate
  benchmark in §5.4.

## 8. Open questions

1. Is there an NVIDIA machine for Stage 3, or should it be rented?
2. Is Qdrant needed mainly as a backup, or do other applications query it
   directly? If only a backup, the existing snapshots and append-only file may
   already be enough.
