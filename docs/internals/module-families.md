# Notes for the module family implementers

Read [module-types.md](module-types.md) first: it covers adding a data type.
This page records what was checked in the Redis 8.4 sources for vector sets,
JSON and time series, the two costs every family has to design for, and the
hooks for the parts of a module that are not a value under a key.

## Checked against the sources

Sources read: `modules/vector-sets/vset.c` and `vset_config.c` of redis 8.4;
RedisJSON `v8.4.2` (`redis_json/src/lib.rs`) and RedisTimeSeries `v8.4.16`
(`src/module.c`), the versions the 8.4 branch's `modules/*/Makefile` pins;
redis 8.4 `src/module.c`, `src/object.c` and `src/acl.c`. Nothing here was
compared with a running Redis.

| | Vector set | JSON | Time series |
|---|---|---|---|
| Module name | `vectorset` | `ReJSON` | `timeseries` |
| TYPE reply | `vectorset` | `ReJSON-RL` | `TSDB-TYPE` |
| OBJECT ENCODING | `raw` | `raw` | `raw` |
| Redis's own encoding version | 0 | 3 | `TS_LATEST_ENCVER` |
| ACL category | **none** | `json` | `timeseries` |
| INFO modules options | `handle-io-errors\|handle-repl-async-load` | `handle-io-errors` | `handle-io-errors` |

Every module value is `raw` because `createModuleObject` leaves the default
encoding.

### ACL categories

Redis gives a module command no implicit category; it has exactly what the
module sets.

- **Vector sets set none.** `vset.c` never calls
  `RedisModule_SetCommandACLCategories`, so no V command is in `@read`,
  `@write`, `@fast`, `@slow` or a category of its own. Register them with an
  empty `ACL`. The web explorer takes its family from the ACL category, so the
  vector set catalogue (`explore_catalog_vectorset.go`) keys its family by
  the module name, `vectorset`, and its coverage test lists the commands with
  `COMMAND LIST FILTERBY MODULE vectorset`; no ACL category is invented.
  [vector-sets.md](vector-sets.md) describes the implementation.
- **JSON**: every command is `read json` or `write json`. No `fast`.
- **Time series**: the command's own list plus `timeseries`.

### Command flags and keys

Vector sets (all keys `1 1 1`):

| Command | Flags |
|---|---|
| VADD | `write denyoom` |
| VREM | `write` |
| VSETATTR | `write fast` |
| VSIM, VRANDMEMBER, VISMEMBER, VRANGE | `readonly` |
| VDIM, VCARD, VEMB, VLINKS, VINFO, VGETATTR | `readonly fast` |

Vector sets have one Redis-compatible configuration parameter,
`vset-force-single-threaded-execution` (boolean, default `no`, mutable), and
six DistCache parameters for the optional GPU helper, all mutable with
CONFIG SET ([GPU guide](../guides/12-gpu.md)):

| Parameter | Default | Meaning |
|---|---|---|
| `vset-gpu` | `truth-only` | `truth-only` (only `VSIM ... TRUTH` is routed), `auto` (also normal searches while the CPU is busy; opt-in, it cost throughput where measured), or `off` |
| `vset-gpu-socket` | empty (`<dir>/distcache-gpu.sock`) | the helper's unix socket |
| `vset-gpu-min-size` | `100000` | elements a set needs before it is mirrored |
| `vset-gpu-busy` | `0` (GOMAXPROCS) | goroutines waiting for a CPU that count as saturated |
| `vset-gpu-max-count` | `1000` | largest `COUNT` that is routed |
| `vset-gpu-timeout-ms` | `1000` | how long a routed search waits before it runs on the CPU |

JSON (keys `1 1 1` unless noted):

| Commands | Flags | ACL |
|---|---|---|
| set, strappend, arrappend, arrinsert, toggle, merge | `write denyoom` | `write json` |
| mset (keys `1 -1 3`) | `write denyoom` | `write json` |
| del, forget, numincrby, nummultby, numpowby, arrpop, arrtrim, clear | `write` | `write json` |
| get, mget, type, strlen, arrindex, arrlen, objkeys, objlen, resp | `readonly` | `read json` |
| debug (keys `2 2 1`) | `readonly` | `read json` |

RedisJSON declares JSON.MGET with keys `1 1 1` although every argument but the
last is a key. DistCache locks by these positions, so register it with
`First: 1, Last: -2, Step: 1`; COMMAND INFO and GETKEYS then differ from Redis
for this command, which is the price of locking every key it reads.

Time series (`timeseries` is appended to every ACL list):

| Command | Flags | ACL | Keys as registered |
|---|---|---|---|
| ts.create | `write denyoom` | `write fast` | `1 1 1` |
| ts.alter, ts.add, ts.incrby, ts.decrby | `write denyoom` | `write` | `1 1 1` |
| ts.createrule | `write fast` | `write` | `1 1 1` |
| ts.deleterule | `write` | `write fast` | `1 1 1` |
| ts.range, ts.revrange | `readonly` | `read` | `1 1 1` |
| ts.info, ts.get | `readonly` | `read fast` | `1 1 1` |
| ts.del | `write` | `write` | `1 1 1` |
| ts.madd | `write denyoom` | `write` | `1 -1 3` |
| ts.mrange, ts.mrevrange, ts.mget, ts.queryindex | `readonly` | `read` | none (`0 0 -1`) |

`1 1 1` comes from the `__rmutil_register_cmd` macro of RedisModulesSDK.
TS.CREATERULE and TS.DELETERULE take a source and a destination key but are
registered with one, so register them with `First: 1, Last: 2, Step: 1`: both
must be locked. The module's command info (key specs) was not read.

## Obligation 1: `MemUsage` is O(1)

`MemUsage` runs under the shard write lock after **every** write to a key
(`DB.Set`, `DB.Updated`), including keys the command only read, such as the
sources of a merge. A walk over a document, a series' chunks or a graph's
nodes turns each small write into work proportional to the value.

Keep a byte counter in the value and adjust it where memory is allocated or
freed:

- JSON: add and subtract the size of the subtree a command inserts or removes.
- Time series: count when a chunk is added, split, trimmed or compressed.
- Vector set: count per node (vector, links at each level, element name,
  attributes); a link added to a neighbour counts too.

`CloneModule` copies the counter and `Decode` rebuilds it. Test it against a
slow recomputation after a random sequence of operations; drift is silent and
only shows as wrong eviction.

## Obligation 2: snapshots deep-copy values

BGSAVE, SAVE, the AOF rewrite and a replica's full sync freeze the dataset by
copy-on-write, and the unit copied is the whole value:

- The first write to a key during a snapshot calls `CloneModule` before the
  handler runs, with the shard write lock held.
- The snapshot writer also calls `CloneModule` on every key it has not seen
  written, one shard at a time, with that shard locked
  (`Keyspace.SnapshotShard`), and encodes the copies after releasing it.

So a value of N bytes costs an O(N) pause for every command on its shard, once
per snapshot, and up to N bytes of extra memory until it has been written out.
With hundreds of MB in one JSON document or vector set, that is a visible
latency spike and a real out-of-memory risk. COPY and the Lua debugger's undo
log use `CloneModule` too.

What a family can do:

- Make `CloneModule` a few bulk copies (flat arrays, chunk slices) rather
  than one allocation per element.
- Share immutable parts between the clone and the original, for example closed
  time series chunks, copied only when one is modified. The contract only asks
  that no *mutable* memory is shared.
- Measure `CloneModule` on a large value with a benchmark and report it.

DUMP and MIGRATE of a module value of 1 MiB or more do not build the payload:
they stream `WriteEncoded` (it runs twice, once to measure). That relies on
the type implementing `EncodedSize`.

## State that is not a key (search indexes)

`registerModuleState(name, factory)` in an `init` function gives every server
an instance of the module's state (`module_state.go`):

| Interface | Methods | For |
|---|---|---|
| `moduleState` | `Reset`, `FlushDB`, `SwapDB` | all |
| `moduleAuxState` | `SaveAux`, `LoadAux` | state saved in snapshots, AOF rewrites and full syncs |
| `moduleKeyObserver` | `KeyChanged` | indexes that follow keys |

- A command that changes saved state is flagged `write lockall` and calls
  `c.Dirty(1)`. Without `lockall` the change is ordered neither against the
  snapshot instant nor against the replication stream.
- The state guards itself with a mutex; never take a shard lock under it.
- The auxiliary records are written before the keys and loaded first, so
  `KeyChanged` calls during a load already see the index definitions.
- A server that has no module of a record's name fails the load, as Redis 8.4
  does (`rdb.c`): startup stops, and a replica's full sync fails and is
  retried, leaving the replica's own dataset as it was. Builds from before the records existed ignore them, so their next
  save drops the module state.
- RediSearch 8.4: FLUSHDB of any database and FLUSHALL drop every index
  (`onFlush` in `spec.c`); it does not subscribe to SWAPDB; indexes can only
  be created in database 0 (`Cannot create index on db != 0`). RedisTimeSeries
  handles both FlushDB and SwapDB events for its label index.
- `KeyChanged(db, key, value)` reports what the key holds now (`nil`: gone),
  not which command ran. Do not keep `value`; copy what the index needs. It is
  called with the shard lock held, concurrently for different shards. A panic
  in it is recovered and logged; the write stands and the index has missed it.
- Hash field expiry reaches observers only when a write command next opens the
  hash, which may be never, and the value may still hold such fields. A query
  must check field TTLs itself.
- FT.CREATE indexes keys that already exist itself: walk the shards from the
  handler. Do not hold the state mutex while calling `Ctx.Lookup` or
  `DB.Lookup` on a write view: finding an expired key calls `KeyChanged` on
  the same goroutine, which deadlocks on that mutex.
- A read command that takes only the state mutex can see the middle of a
  MULTI/EXEC or script, a half-loaded full sync or DEBUG RELOAD, or changes a
  Lua debugging session will roll back. Lock shards first where that matters.

## Keys that move

See the comment at the top of `module_keys.go`. In short: use `First`/`Last`/
`Step` when they can describe the keys (also with a trailing non-key argument),
`Keys: keysNumKeys(numIdx, fixed...)` for a key count, and for commands that
find keys themselves the `readonly global` flags. A handler must not touch a
key its positions do not name, and must reply with an error when `Keys`
returned none.

The ACL check cannot cover keys a command finds itself, so the handler calls
`c.keyReadable(key)`. RedisTimeSeries v8.4.16 does not filter out the keys a
user cannot read:

| Command | An unreadable key among the candidates |
|---|---|
| TS.MGET, TS.MRANGE, TS.MREVRANGE | the whole command fails: `NOPERM TSDB: current user doesn't have read permission to one or more keys that match the specified filter` |
| TS.QUERYINDEX | not checked; its name is returned |

The candidates are every key in the index entry of the first matcher (the
smallest one), checked before the other matchers are applied (`QueryIndex` in
`indexer.c`), so a key that would not be in the result can fail the command.

## Configuration

Besides int, float and string there are `config.RegisterModuleBool` and
`config.RegisterModuleEnum` (name list, case-insensitive, Redis's error
texts).
