# Module data types

Redis 8 ships several data types as modules loaded at startup: Bloom and
Cuckoo filters, Count-min sketch, Top-K and t-digest (RedisBloom), JSON
(RedisJSON), time series (RedisTimeSeries), vector sets and search.
DistCache builds them into the server. It reports them the way Redis 8.4
does: TYPE names, `MODULE LIST`, the `module` command flag and their ACL
categories.

A small registry in each layer lets a new type plug in without editing shared
tables. This page covers how the registry works, how to add a type, and what
to test. The Bloom filter (`BF.*`) is the reference implementation; copy its
layout.

## Design in one paragraph

Built-in types (string, list, hash, set, zset, stream) keep their concrete
cases in the type switches of `keyspace.go`, `codec.go` and `cmd_keys.go`. A
module value implements `storage.ModuleValue` and is reached only in the
`default`/interface branch of those switches, so GET, HSET, snapshot encoding
and the other built-in paths cost nothing extra. Watch the inlining budget
when touching those helpers: `TypeName` inlines only because streams and
module values go through the out-of-line `otherTypeName`. Check with
`go build -gcflags='<pkg>=-m=2'` and the microbenchmarks in
`src/internal/storage/bench_test.go`. Each layer has one registration call, and the call is made
from an `init` function in the type's own file:

| Layer | Registration | File of the type |
|---|---|---|
| Value, TYPE, codec | `storage.RegisterModuleType(&storage.ModuleType{...})` | `src/internal/ds/<type>/module.go` |
| CONFIG parameters | `config.RegisterModuleInt` / `RegisterModuleFloat` / `RegisterModuleString` | `src/internal/server/cmd_<type>.go` |
| Commands | `registerModuleCommands("<module>", moduleCommand{...}, ...)` | `src/internal/server/cmd_<type>.go` |
| Web explorer | `registerOps(demoEntry(...), ...)` | `src/internal/web/explore_catalog_<type>.go` |

## Assigned identifiers

All tags, modules and console families are assigned up front, so types built
in parallel never edit the same lines. Never renumber a tag. Snapshots, AOF
preambles and DUMP payloads store it.

| Type | Codec tag (`storage.Tag*`) | TYPE reply | Module (`knownModules`) | ACL category / explorer family |
|---|---|---|---|---|
| Bloom filter | `TagBloom` 0x10 | `MBbloom--` | `bf` | `bloom` |
| Cuckoo filter | `TagCuckoo` 0x11 | `MBbloomCF` | `bf` | `cuckoo` |
| Count-min sketch | `TagCMS` 0x12 | `CMSk-TYPE` | `bf` | `cms` |
| Top-K | `TagTopK` 0x13 | `TopK-TYPE` | `bf` | `topk` |
| t-digest | `TagTDigest` 0x14 | `TDIS-TYPE` | `bf` | `tdigest` |
| JSON | `TagJSON` 0x15 | `ReJSON-RL` | `ReJSON` | `json` |
| Time series | `TagTimeSeries` 0x16 | `TSDB-TYPE` | `timeseries` | `timeseries` |
| Vector set | `TagVectorSet` 0x17 | `vectorset` | `vectorset` | `vectorset` |
| Search | none (indexes are not keys) | none | `search` | `search` |

The five RedisBloom TYPE names were checked against the RedisBloom v8.4.0
source (`RedisModule_CreateDataType`). The JSON, time series and vector set
names, and the ACL categories of all types other than Bloom, were not
checked. Check them against the module source when you implement the type. Tags 0x18–0x3F are free for future types. A module only
appears in `MODULE LIST`, `HELLO` and `INFO modules` once at least one of its
commands is registered.

## Adding a type, step by step

### 1. The data structure: `src/internal/ds/<type>/`

Write the structure as a plain Go package with no server imports, plus a
`module.go` that registers it:

```go
var Type = &storage.ModuleType{
    Tag: storage.TagCuckoo, Name: "MBbloomCF", Display: "Cuckoo filter",
    InfoCommand: "CF.INFO", CountCommand: "", Decode: decodeValue,
}

func init() { storage.RegisterModuleType(Type) }

func (f *Filter) ModuleType() *storage.ModuleType  { return Type }
func (f *Filter) CloneModule() storage.ModuleValue { return f.Clone() }
// plus MemUsage() int64 and AppendEncoded(dst []byte) []byte
```

The `ModuleValue` contract (see `src/internal/storage/module.go`):

- **`MemUsage`** runs after every write to the key, for maxmemory and
  eviction. Keep it O(1); never walk the data.
- **`CloneModule`** returns a deep copy with no shared mutable memory. COPY
  uses it, and so does the copy-on-write view of a running BGSAVE.
- **`AppendEncoded`** writes the value to snapshots, the AOF preamble, DUMP
  and replica full sync. Start it with a format version byte and keep the
  layout stable forever. The output must be deterministic: the same value
  gives the same bytes on every call, for a clone, and after a decode round
  trip. DEBUG DIGEST hashes it, so sort anything unordered (Go maps) before
  writing it.
- **`Decode`** reads input that may come from an untrusted RESTORE. Validate
  everything, and check sizes before allocating so that a short payload
  cannot request gigabytes. Return an error, never a value that breaks the
  type's invariants. The codec turns any error into `ErrInvalidValue` (DUMP
  payload version or checksum is wrong).
- **Resource bounds are the same on every path.** Any limit the type puts on
  growth (a memory cap, say) must be checked identically where the value is
  built by commands and where it is decoded. Otherwise a value that commands
  can build fails to load, and then the whole snapshot fails to load. Also
  bound per-operation cost: a decoded value must not declare parameters, such
  as a hash count, that no command could produce.
- **`Encoding`** is the OBJECT ENCODING reply. Leave it empty to get `"raw"`,
  which is what Redis reports for every module type.
- **`InfoCommand` and `CountCommand`** must be read-only commands that take
  the key as their only argument. The web console runs them; see step 4.

### 2. Configuration: `config.RegisterModule*`

Declare the module's CONFIG parameters as package variables in
`cmd_<type>.go`:

```go
var cfBucketSize = config.RegisterModuleInt(config.ModuleIntParam{
    Name: "cf-bucket-size", Default: 2, Min: 1, Max: 255,
})
// on the command path, lock-free:
n := cfBucketSize.Get(c.server.cfg)
```

The parameters behave like built-in ones. CONFIG GET, SET and REWRITE work,
and a config file or `--name value` argument sets them. Error replies use
RedisBloom's texts:

- ``Invalid value for `name` ``
- ``Value for `name` must be in the range [min, max]``

Float parameters use the open range `(min, max)`. They may take an `Adjust`
function, which bf-error-rate uses to cap values at 0.25. Integer parameters
may take a `Check` function for rules that depend on another parameter.

### 3. Commands: `src/internal/server/cmd_<type>.go`

Register every command with `registerModuleCommands(module, ...)`. A
`moduleCommand` mirrors what the module passes to `RedisModule_CreateCommand`,
`SetCommandACLCategories` and `SetCommandInfo`:

- `Flags` is the command flag string. The flags drive locking and
  propagation exactly as for built-ins, so `write`/`readonly`, `denyoom`
  and `fast` must match the module's own flags. The `module` flag is added
  for you.
- `First`/`Last`/`Step`, or `Keys`, give the key positions. They decide
  which shard locks are taken, so a wrong key spec means unlocked access
  to data.
- `ACL` lists exactly the categories the module sets, for example
  `"write fast bloom"`. Redis adds no implicit `@slow` to module commands.
  The type's own category, such as `bloom`, becomes the explorer family.
- `Summary`, `Complexity` and `Since` feed COMMAND DOCS. Leave them empty
  for a command the module gives no command info; such a command also has
  arity -1, like BF.DEBUG.
- `Notify` sets a keyspace event class for modules that notify on writes.
  RedisBloom 8.4 sends no keyspace notifications, so the Bloom commands
  leave it zero.

Handler rules:

- Use `lookupModule[*mypkg.T](c, key)`. It returns the value and one of
  `moduleKeyOK`, `moduleKeyEmpty` or `moduleKeyMismatch`, and never replies,
  because modules disagree on what a missing key or the wrong type means.
- Create a key with `c.DB.Add(key, v)`. Change a value in place: `runHandler`
  preserves the keys of write commands for BGSAVE before the handler runs,
  and recounts their memory afterwards.
- Call `c.Dirty(1)` whenever the module would replicate
  (`RedisModule_ReplicateVerbatim`). The arguments are propagated
  verbatim. When a write needs something else propagated, such as a relative
  time turned absolute, set `ctx.prop` as built-ins do.
- Copy error texts from the module source exactly. `RedisModule_ReplyWithError`
  adds only the leading `-`, so texts without an `ERR ` prefix stay as they
  are.
- Pick RESP2/RESP3 reply shapes from the module source. For example,
  `RedisModule_ReplyWithMap` gives a map in RESP3 and a flat array in RESP2.

### 4. Web console

Without any type-specific code the console already:

- lists the key with its TYPE badge;
- opens the key page with the generic module viewer (`viewer-module` in
  `templates/key.html`), which shows the `InfoCommand` reply as a property
  table, uses `CountCommand` for the element count, and shows `raw` as the
  encoding;
- snapshots and diffs the key in the explorer through `InfoCommand`
  (`explore_snap.go`, `module.go`), so a demo that changes the value shows
  which properties changed.

A type with no info command shows "use the console to inspect this key". A
type that needs a richer view, such as a JSON tree or a time-series chart,
adds a case to `fillViewer` (`keys.go`) and to `snapshotKey`/`diffSnap`/
`sideView` before the module fallback.

The explorer needs a catalogue entry for **every** command
(`TestCatalog_Coverage` fails otherwise). Create
`src/internal/web/explore_catalog_<type>.go` with one `demoEntry` per
command:

- 1 to 3 `demoExample`s each, using `$name` placeholder keys.
- `Changes` must be true exactly when a watched key changes.
- An example whose last reply is an error must say "error" in its title.

The family keys are already in `opFamilies`.

### 5. Files that need no edit

For a new type you should not need to touch `commands.go`, `config.go`,
`codec.go`, `keyspace.go`, `cmd_keys.go`, `cmd_server.go` or
`explore_catalog.go`. If you must, the shared hook is missing something.
Add it generically and say so in the commit.

## What to test

Use `src/internal/ds/bloom/bloom_test.go` and
`src/internal/server/cmd_bloom_test.go` as templates.

- **Data structure (unit, `ds/<type>`).**
  - Bit-exact goldens from the module's own test suite, such as BF.DEBUG
    lines, sizes and MEMORY figures. Use the same hash functions and seeds.
  - Hash test vectors computed by the module's own C hash code, not
    trivial inputs.
  - An `AppendEncoded`/`Decode` round trip, and the same value encoded
    twice gives the same bytes.
  - With any memory cap lowered through a test hook, a value grown to the
    cap by commands still decodes.
  - `Decode` rejects truncated, oversized and corrupt input without
    allocating out of proportion to the input.
  - `CloneModule` shares no memory with the original.
- **Commands (integration, `server`).** Drive the commands through
  `testutil.RunScript` so they count for `TestZZCoverageGate`. Cover:
  - every error text and reply shape, in RESP2 and RESP3;
  - wrong-type keys, in both directions;
  - the CONFIG parameters, including their ranges and error texts;
  - COMMAND INFO and COMMAND DOCS output, `COMMAND LIST FILTERBY ACLCAT
    <category>` and `FILTERBY MODULE <module>`, ACL CAT, and MODULE LIST;
  - MULTI/EXEC and Lua (`redis.call`);
  - replication and AOF, by writing on the master and reading on a replica
    and after an AOF reload;
  - DUMP/RESTORE, DEBUG RELOAD and the snapshot digest;
  - a BGSAVE running while writes happen (copy-on-write);
  - keyspace notifications, or their absence.
- **Web (`web`).**
  - A `TestDemos_<Type>` test that calls `runFamilyDemos(t, "<family>")`.
  - A family-coverage test against `COMMAND LIST FILTERBY ACLCAT <family>`.
  - A key-page test, if the type adds a viewer.
- **Docs.** Run `make docs-commands` so `docs/commands.md` lists the new
  commands; CI fails if it is stale.

Run `go test -race` on every touched package, then `go test ./...` once.
