# Missing Redis 8.4 commands: todo

Updated 2026-12-10. Master is at af38e99 (pushed). All 259 Redis 8.4 core commands
are implemented (270 commands in total, with the 11 Bloom filter `BF.*` commands).
Still missing: 143 of the 154 module commands.

Each work unit is its own branch off master, implemented by one agent in its own
worktree, independently reviewed, tested on .50, then merged. Docs
(`docs/commands.md`, `docs/redis-compatibility.md`) are regenerated at integration.

## Done

- Wave 1: strings 8.4, streams 8.2, MIGRATE, misc stubs, client-side caching, ACL users, Bloom (`BF.*`).
- Wave 1.5: module data-type foundation (streaming encode/decode, immutable params, COMMAND DOCS args), parked minors (XREADGROUP CLAIM time index, COMMAND INFO flags), FAILOVER, SCRIPT DEBUG, follow-ups.

## Next (in order)

1. [x] GET hot-path cost: recovered by moving the blocking loop out of `call` (branch perf/call-frame; .50 GET median 333 ns vs 337 ns before wave 1.5).
2. [x] Wave-2 blockers unit (branch prereq/wave2-blockers): persisted module state, keyspace hook, movable keys, bool/enum configs, streamed DUMP/MIGRATE, docs/internals/module-families.md. Merged and pushed (af38e99).
3. [ ] Wave 2 module families, in progress since 2026-12-10 on branches wave2/{cms-topk,cuckoo,tdigest,json,timeseries,vectorset} (read docs/internals/module-families.md first):
   - [ ] CF (14) [ ] CMS (6) [ ] TOPK (7) [ ] TDIGEST (14) [ ] JSON (25) [ ] TS (19) [ ] vector sets (13) [ ] FT (45, after JSON)
4. [ ] Measurements: the existing side-by-side tests pass against Redis 8.4.8, but they do not cover most wave 1 and 1.5 commands; a dedicated reply comparison and replica differential tests are in progress on wave2/diff-tests.

5. [ ] Benchmark showcase: full run on .50 and README update, branch docs/benchmarks-showcase (not pushed).

## Parked, smaller

- A client that stops reading a large reply holds the shard read lock until it disconnects (no write deadline); older than wave 2.
- Every snapshot deep-clones a shard's values under its lock, so very large module values will pause it.
- Vector set commands have no ACL category in Redis 8.4; the web explorer needs another way to group them.
- AOF-only module state (no rewrite since creation) is still accepted by a build without the module.
- PEL heap compaction runs only on push (about 24 bytes per key, at most 2x the PEL).
- No test for the `holdForFailover` stop-before-check race (timing dependent).
- About 28 commands' flag tables still differ from Redis; COMMAND DOCS argument trees and group names.
- SCRIPT DEBUG: YES-mode reads touch LRU; the session cap is checked only at debugger prompts (bounded by `busy-reply-threshold`).
- FAILOVER: full resync after a failover; a held command does not know its BLOCK timeout; `CLIENT UNBLOCK` returns 0 while held; lost PSYNC reply window.
- `georadiusKeys` false NOPERM when a member is named "store"; selector with a stray quote parity; replica minors in the scratchpad ledger.

## Not planned

- MODULE LOAD / LOADEX: loads Redis C modules into the process; impossible in a stdlib-only Go server. Stays an error.
- CLUSTER subcommands: need cluster mode, a separate sub-project.
