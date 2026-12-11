# Guide 8 — Value compression

DistCache can store large string values compressed, so the same memory
holds more data. It is off by default; when it is off, nothing changes,
and the write path pays one flag check.

Compression is transparent to clients. Every command sees the original
bytes: `GET` returns them, `STRLEN` reports their length, `APPEND` and
`SETRANGE` work on them, `DUMP` exports them. Only memory use (`MEMORY
USAGE`, `INFO memory`, `maxmemory` and eviction) and `OBJECT COMPRESSION`
show the difference.

## 1. How it works

When a write is to be compressed, DistCache compresses the value and keeps
the result only if it saves at least an eighth of the size; otherwise the
value is stored as it is. A compressed value records its algorithm and its
original length, so `STRLEN` answers without decompressing, and changing the
algorithm later never affects values already stored. Reads decompress into a
new buffer; values that are not compressed are read exactly as before, at no
extra cost.

Two algorithms are built in, both without external dependencies:

| Algorithm | Setting | Notes |
|---|---|---|
| LZ4 (block format) | `lz4` (default) | DistCache's own implementation. Fast to compress, very fast to decompress, moderate ratio. |
| DEFLATE | `deflate` | Go's `compress/flate` at its fastest level. Better ratio, slower, especially to compress. |

For the measured trade-off (throughput, latency and ratio for 1, 4 and
16 KB JSON-like and random values) see
[benchmarks](../benchmarks.md#value-compression).

## 2. The four layers

Four settings decide whether a write is compressed. The most specific one
wins.

| Layer | Setting | Effect |
|---|---|---|
| 1. Server default | `value-compression yes\|no` (default `no`) and `value-compression-min-size` (default `4096` bytes) | Compress every value of at least the minimum size. |
| 2. Key patterns | `value-compression-keys "<glob> <glob> ..."` (default empty) | Keys matching a pattern are compressed even when `value-compression` is `no`. The minimum size still applies. Patterns use the `KEYS` glob syntax. |
| 3. Connection | `CLIENT COMPRESSION ON\|OFF\|DEFAULT` | `ON` compresses this connection's writes of at least the minimum size; `OFF` never compresses them, whatever layers 1 and 2 say; `DEFAULT` (the start state, and after `RESET`) follows layers 1 and 2. |
| 4. One write | `SET key value ... COMPRESS` or `NOCOMPRESS` | `COMPRESS` compresses this value whatever its size; `NOCOMPRESS` stores it as it is. |

`value-compression-algorithm lz4|deflate` chooses the algorithm for new
values. All four settings work in the config file, on the command line
(`--value-compression yes`) and with `CONFIG GET/SET/REWRITE`. A change at
run time affects new writes only: values already stored keep their form until
they are written again.

### Server default and key patterns

```
# distcache.conf
value-compression yes
value-compression-min-size 4kb
value-compression-algorithm lz4

# or only some keys, whatever value-compression says:
value-compression-keys "doc:* session:*"
```

```
$ distcache-cli CONFIG SET value-compression-keys "doc:* cache:html:*"
OK
$ distcache-cli SET doc:42 "$(cat big.json)"
OK
$ distcache-cli OBJECT COMPRESSION doc:42
"lz4"
```

### Per connection

```
127.0.0.1:7390> CLIENT COMPRESSION ON
OK
127.0.0.1:7390> SET report:2026 "...20 KB of JSON..."
OK
127.0.0.1:7390> OBJECT COMPRESSION report:2026
"lz4"
127.0.0.1:7390> CLIENT COMPRESSION DEFAULT
OK
```

### Per write

`COMPRESS` and `NOCOMPRESS` combine with every other `SET` option, in any
order: `EX`, `PX`, `EXAT`, `PXAT`, `KEEPTTL`, `NX`, `XX`, `GET`, `IFEQ`,
`IFNE`, `IFDEQ`, `IFDNE`. Giving both is a syntax error.

```
127.0.0.1:7390> SET page:/home "<html>...</html>" EX 300 COMPRESS
OK
127.0.0.1:7390> SET thumb:1 "<binary jpeg>" NOCOMPRESS
OK
127.0.0.1:7390> SET k v COMPRESS NOCOMPRESS
(error) ERR syntax error
```

Client libraries send the tokens as plain arguments:

```go
// go-redis
rdb.Do(ctx, "SET", "doc:42", body, "EX", 3600, "COMPRESS")
rdb.Do(ctx, "CLIENT", "COMPRESSION", "ON") // on one connection: use a Conn
```

```python
# redis-py
r.execute_command("SET", "doc:42", body, "EX", 3600, "COMPRESS")
r.execute_command("OBJECT", "COMPRESSION", "doc:42")   # b'lz4'
```

`CLIENT COMPRESSION` applies to one connection. With a connection pool (the
default in go-redis and redis-py) use a dedicated connection (`rdb.Conn()`
in go-redis, `r.client()` or a single-connection pool in redis-py), or prefer
the key patterns or the `COMPRESS` option, which do not depend on the
connection.

## 3. What is and is not compressed

Compressed: plain string values written whole, by `SET` (with any options),
`SETNX`, `SETEX`, `PSETEX`, `GETSET`, `MSET`, `MSETNX`, `MSETEX`, from a
client, a script or a transaction.

Commands that change a string (`APPEND`, `SETRANGE`, `INCR`, `INCRBY`,
`DECR`, `DECRBY`, `INCRBYFLOAT`, `SETBIT`, `BITFIELD`) and those that build
one (`BITOP` destinations, `RESTORE`) decompress, apply the change and store
the result by layers 1 and 2 only: the connection setting and the per-write
option do not carry over. A value written with `COMPRESS` and then changed
with `APPEND` on a server with `value-compression no` is stored plain.

Not compressed: lists, hashes, sets, sorted sets, streams, HyperLogLogs
(`PFADD` and friends store plain), vector sets and the probabilistic types.
Hash fields and list elements are not compressed even when they are large.

## 4. Reading and inspecting

All string reads return the original bytes: `GET`, `MGET`, `GETRANGE`,
`SUBSTR`, `GETDEL`, `GETEX`, `GETSET`, `SET ... GET`, `LCS`, `DIGEST`, the
`IFEQ`/`IFDEQ` conditions, `BITCOUNT`, `GETBIT`, `BITPOS`, `BITFIELD_RO`,
`SORT ... BY/GET`, `redis.call` in scripts and the web console.
`GETRANGE` and the bit commands decompress the whole value.

| Command | On a compressed value |
|---|---|
| `TYPE` | `string` |
| `STRLEN` | The original length, without decompressing |
| `OBJECT ENCODING` | What Redis would report for the original value: `int`, `embstr` or `raw` |
| `OBJECT COMPRESSION key` | The algorithm (`lz4`, `deflate`) or `none`; nil for a missing key |
| `MEMORY USAGE` | The stored (compressed) size |
| `DEBUG DIGEST` | The same as for the uncompressed value |

`INFO memory` reports, exactly:

| Field | Meaning |
|---|---|
| `compressed_values` | Compressed values stored, in every database |
| `compressed_bytes_original` | Their total length before compression |
| `compressed_bytes_stored` | Their total compressed length |

`maxmemory` and eviction count the compressed size.

## 5. Persistence, replication and DUMP

- **Snapshots** (`SAVE`, `BGSAVE`, `DEBUG RELOAD`, the AOF rewrite preamble)
  store compressed values as they are, under a record type of their own.
  Every older snapshot still loads. A DistCache release without value
  compression cannot load a snapshot that holds compressed values: before
  downgrading, rewrite them plain (for example `CONFIG SET value-compression
  no` and `CONFIG SET value-compression-keys ""`, then write the keys again,
  or `DUMP`/`RESTORE` them) and `SAVE`.
- **Replicas** get compressed values in the full sync and serve them even
  when their own `value-compression` is `no`.
- **The replication stream and the AOF** carry commands. A `SET`, `SETEX`,
  `PSETEX` or `GETSET` whose compression was decided by the connection or a
  `COMPRESS`/`NOCOMPRESS` option is propagated as `SET` with `COMPRESS` or
  `NOCOMPRESS`, so replicas and an AOF replay store the same form. Other
  writes (including `SETNX` and `MSET`-family commands from a connection in
  `CLIENT COMPRESSION ON`) are applied by the replica, or the restarted
  server, with its own `value-compression`, `value-compression-keys` and
  `value-compression-min-size`; keep these settings the same on all nodes. A
  replica compresses with its own `value-compression-algorithm`.
- **`DUMP`** always returns the uncompressed value, so the payload restores
  on any DistCache, with or without compression. `MIGRATE` (and cluster slot
  migration, which uses it) therefore moves values uncompressed; the target
  stores them by its own layers 1 and 2.
- Loading checks every compressed value: one that does not decompress to its
  recorded length is refused, like any other malformed value.

## 6. When to use it

Compression pays when values are large and compressible: JSON or XML
documents, HTML fragments, logs, serialised objects with repeated field
names. It does not pay for values that are already compressed (images,
video, gzip or zstd payloads, encrypted data): those fail the one-eighth rule
and are stored plain, after the time spent trying. Use `NOCOMPRESS`, a
narrower key pattern or `CLIENT COMPRESSION OFF` for them.

Each read of a compressed value decompresses it and each write compresses
it, so compression trades CPU for memory. Commands that change a compressed
string in place (`APPEND`, `SETRANGE`, `SETBIT`) decompress and recompress
the whole value each time: keep frequently modified values out of the
compressed set. Measure with your own data:

```
distcache-bench -t set,get -d 4096 -payload json -r 100000       # compression off
distcache-bench -t set-compress,get -d 4096 -payload json -r 100000
```
