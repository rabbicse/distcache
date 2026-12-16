# DistCache system design

This document describes how DistCache works today, from the TCP socket to the
disk and the replicas. The diagrams are written in Mermaid, so GitHub renders them inline.

## In short

Each connection has its own goroutine. A command is parsed, checked as Redis
would check it (arity, auth, `MULTI` queueing, OOM, read-only replica), then
takes read or write locks on only the shards its keys live on, in ascending
order so two commands cannot deadlock. Commands on other shards run at the
same time on other cores, and reads run in parallel even on the same shard.
Writes to one hot key still take turns, and `MULTI`/`EXEC` and Lua scripts
hold their locks until they finish, so they stay atomic. Every write then goes
into one ordered stream that feeds the append-only file, the replication
backlog and the replicas.

```mermaid
flowchart LR
    C1[Client] --> G1[goroutine]
    C2[Client] --> G2[goroutine]
    C3[Client] --> G3[goroutine]
    G1 --> D[Parse and check<br/>arity, auth, MULTI, OOM]
    G2 --> D
    G3 --> D
    D --> L{Lock only the<br/>shards of the keys}
    L --> S0[(shard 0)]
    L --> S1[(shard 1)]
    L --> SN[(... shard 255)]
    S0 & S1 & SN --> P[Ordered write stream]
    P --> AOF[Append-only file]
    P --> R[Replication backlog<br/>and replicas]
```

`BGSAVE` takes a copy-on-write snapshot while writers continue, without
`fork`. With `net-mode epoll` (Linux; the default is `goroutine`), event
loops serve TCP clients instead and hand a client to its own goroutine before
anything that could wait. The sections below go through each part; C4,
sequence and data-flow diagrams are in [diagrams](diagrams/README.md).

## 1. The big picture

```mermaid
flowchart LR
    subgraph Clients
        C1[redis-cli / go-redis / Jedis / redis-py / ioredis]
    end
    subgraph DistCache["distcache-server (one process)"]
        L[TCP / Unix listener<br/>protected-mode check] --> G1[client goroutine]
        L --> G2[client goroutine]
        L --> G3[client goroutine ...]
        G1 & G2 & G3 --> D[Dispatcher<br/>command table + pre-exec checks]
        D --> KS[(Sharded keyspace<br/>256 shards × RWMutex)]
        D --> LUA[Lua 5.1 VM]
        D --> PS[Pub/Sub hub]
        D --> P[Propagator<br/>single ordered RESP stream]
        P --> AOF[(appendonly.aof)]
        P --> BL[Shared replication stream]
        BL --> R1[replica writer<br/>cursor]
        KS --> SNAP[(dump.dcs snapshot)]
        CRON[server cron<br/>active expiry, eviction, stats] --> KS
    end
    C1 -- RESP2/RESP3 over TCP --> L
    R1 -- PSYNC stream --> REP[(Replica DistCache)]
```

**The key idea:** Redis runs every command on one thread. DistCache gives each
connection its own goroutine and splits the keyspace into shards. Commands that
touch different shards run in parallel on all CPU cores. Commands on the same
shard are serialized by that shard's lock.

## 2. Request lifecycle

### End to end: what happens to one command

```mermaid
flowchart TD
    A[Client connects] --> B{protected mode on,<br/>no password,<br/>client not local?}
    B -- yes --> B1[reply -DENIED, close]
    B -- no --> C[client goroutine starts]
    C --> D[read one RESP frame<br/>size limits; tighter before AUTH]
    D --> E{command known,<br/>arity right,<br/>authenticated?}
    E -- no --> E1[error reply]
    E -- yes --> F{inside MULTI?}
    F -- yes --> F1[queue it, reply QUEUED]
    F -- no --> G{server state allows it?<br/>LOADING, BUSY script, READONLY replica,<br/>OOM, MISCONF after a failed save or AOF write}
    G -- no --> E1
    G -- yes --> H[lock the shards of its keys<br/>write or read locks, ascending order]
    H --> I[run the handler]
    I --> J{changed data?}
    J -- no --> M
    J -- yes --> K[propagate the effect, still holding the locks:<br/>AOF buffer + shared replication stream]
    K --> K2[invalidate WATCHes, wake blocked clients,<br/>publish keyspace notifications]
    K2 --> M[unlock]
    M --> N[buffer the reply; flush when the pipeline is drained]
    N --> D
```

The same path serves commands replayed from the AOF at startup, commands
arriving from a primary, and commands sent by the web console through an
in-process session. Those internal clients are already authenticated, and the
first two also skip the state checks.

With `net-mode epoll` (Linux) the read and flush steps above run on one of
a few event loops instead of a goroutine per connection: each loop waits on
an epoll descriptor, reads the sockets that are ready, runs every complete
request through the same per-request step (`serveCommand`) and writes the
replies. A client leaves its loop for a goroutine of its own, for good,
before a request that could wait (blocking commands, `WAIT`, Pub/Sub,
`MONITOR`, scripts, pauses, replication), on input the non-blocking parser
leaves to the full one, and when its socket cannot take its replies. A loop
runs its clients' commands one at a time, so slow ones are kept off it:
a client leaves before a command whose cost grows with the data (`KEYS`,
`FLUSHALL`, `SORT`, set and sorted-set algebra), before a write under
`appendfsync always`, and after any command that ran on the loop for longer
than `loop-slow-handoff-us` (default 1 ms), so one client can hold up its
loop at most once. `INFO stats` counts the hand-offs and `LATENCY LATEST`
shows the stalls as `loop-stall`.

### One write in detail

```mermaid
sequenceDiagram
    autonumber
    participant C as Client
    participant G as serveClient goroutine<br/>(client.go)
    participant R as RESP reader<br/>(src/internal/resp)
    participant D as processCommand<br/>(dispatch.go)
    participant K as Shards<br/>(storage/keyspace.go)
    participant H as Handler<br/>(cmd_*.go)
    participant P as Propagator<br/>(propagate.go)

    C->>G: *3\r\n$3\r\nSET\r\n$1\r\nk\r\n$1\r\nv\r\n
    G->>R: read and parse a frame (size limits enforced)
    R-->>G: args = [SET k v]
    G->>D: look up the command and check arity, AUTH, MULTI queueing,<br/>LOADING / BUSY / READONLY / OOM / MISCONF
    D->>K: lock the key's shards (write or read lock, ascending order)
    D->>H: run the handler with *Ctx
    H->>K: mutate the entry, ctx.dirty++
    D->>P: flushUnit (still holding the locks → per-key order preserved)
    D->>D: post-processing: WATCH invalidation, wake blocked clients,<br/>keyspace notifications
    D->>K: unlock
    G-->>C: +OK\r\n (buffered, flushed when the pipeline drains)
```

### How the lock mode is chosen

```mermaid
flowchart TD
    A[command flags from commands.go] --> B{lockall?}
    B -- yes --> X[take every shard lock<br/>inside the snapshot barrier<br/>FLUSHALL, SWAPDB, EVAL, FCALL]
    B -- no --> C{global?}
    C -- yes --> Y[handler walks the shards itself<br/>KEYS, SCAN, DBSIZE]
    C -- no --> E[compute key positions or KeysFunc<br/>→ set of shard indexes]
    E --> F{write flag?}
    F -- yes --> W[write locks, ascending index]
    F -- no --> RL[read locks, ascending index]
```

`EXEC` locks the union of the shards its queued commands need (every shard
if one of them needs them all), including
keys that a command names through a subcommand (`MEMORY USAGE key`,
`OBJECT ENCODING key`), and holds them until the last command has run.

A wrong key specification in the command table means a command touches data
without holding its lock. Each entry in `commands.go` therefore deserves the
same care as the handler code.

## 3. Blocking commands (BLPOP, BLMOVE, XREAD BLOCK, ...)

```mermaid
sequenceDiagram
    participant A as Client A (BLPOP q 0)
    participant D as Dispatcher
    participant W as FIFO waiter queue per key
    participant B as Client B (LPUSH q x)
    A->>D: BLPOP q 0
    D->>D: handler finds q empty → ctx.blocked
    D->>W: register A, release locks, wait
    B->>D: LPUSH q x (dirty)
    D->>W: signal the first waiter on q
    W-->>D: wake A → re-run its handler under the locks
    D-->>A: 1) "q" 2) "x"
    Note over W: If the woken client is gone or still sees an empty key,<br/>the wakeup passes to the next waiter.
```

## 4. Durability

```mermaid
flowchart LR
    H[write handler] --> P[propagator.propagate<br/>SELECT + command, or MULTI ... EXEC]
    P --> M{appendfsync}
    M -- always --> S1[write + fsync<br/>before the reply]
    M -- everysec --> S2[append to buffer; written before the reply,<br/>one write per batch; fsync every 1 s]
    M -- no --> S3[append to buffer; written before the reply,<br/>the OS decides when to fsync]
    P --> BL[shared stream → replica writers]
    P --> RW[rewrite buffer while<br/>BGREWRITEAOF runs]
```

| Mechanism | File | When it is used |
|---|---|---|
| Snapshot (`DCSNAP` binary, not RDB) | `dump.dcs` | `SAVE`, `BGSAVE`, the AOF rewrite preamble, replica full sync (all optionally compressed, `rdbcompression`), `DUMP`/`RESTORE` |
| Append-only file | `appendonly.aof` | Every write, if `appendonly yes` |
| Startup | — | Load the AOF if it is enabled, otherwise the snapshot. With the AOF enabled but no AOF file, load the snapshot and write the AOF from it (a rewrite with a snapshot preamble) before serving clients; Redis 8.4 starts empty in that case |

Under every `appendfsync` policy a reply is sent only after the AOF bytes of
the writes it acknowledges were handed to the kernel with `write(2)`, as in
Redis, so killing the process never loses an acknowledged write. Under
`everysec` and `no` the bytes wait in a buffer; the first client about to
send a reply writes the whole buffer, so clients replying at the same time
share one `write(2)`, and no shard lock is held while it waits. `always`
also fsyncs before the reply.

On startup a cut or half-written tail of the AOF (the usual result of a
crash) is truncated at the end of the last complete command or
`MULTI`…`EXEC` block, and loading continues. If writing or syncing the AOF
fails while the server runs, writes are refused with `MISCONF` until the log
can be written again.

`BGSAVE` takes a copy-on-write snapshot. While it runs, every write handler
calls `DB.Preserve(key)` before it changes a key, so the snapshot still sees
the old value. Commands that take every shard lock (`lockall`) wait at the
snapshot barrier.

## 5. Shutdown

```mermaid
flowchart LR
    S[SIGTERM, SIGINT or SHUTDOWN] --> A[stop accepting connections]
    A --> B[stop command execution:<br/>new commands are refused,<br/>blocked clients are woken,<br/>running commands finish]
    B --> C{appendonly?}
    C -- yes --> D[flush and fsync the AOF, close it]
    C -- no --> E[write a snapshot<br/>if save rules are set]
    D & E --> F[close clients, exit]
```

Execution stops before anything is saved. That order guarantees that a write
which received a success reply is in the snapshot or the AOF.

## 6. Replication

```mermaid
sequenceDiagram
    participant Rp as Replica
    participant M as Master
    Rp->>M: PING, REPLCONF listening-port / capa
    Rp->>M: PSYNC <replid> <offset>
    alt offset still in the stream's retained window
        M-->>Rp: +CONTINUE → the replica's cursor starts at that offset
    else unknown replid or offset too old
        M-->>Rp: +FULLRESYNC <replid> <offset>
        M-->>Rp: DCSNAP snapshot payload
        M-->>Rp: then the live command stream
    end
    loop every second
        Rp->>M: REPLCONF ACK <offset>
    end
```

Commands that arrive from the master skip the rejection checks, ignore expiry
(the master sends a `DEL` when a key expires), and are not propagated again.
Commands whose result depends on the clock or on chance are propagated as
their effect, not as typed: `EXPIRE` becomes an absolute `PEXPIREAT`, `SPOP`
becomes `SREM`, `XCLAIM` and `XAUTOCLAIM` become one forced `XCLAIM` per
entry with its delivery time and count, and a script becomes the commands it
ran. A replica with `appendonly yes` rewrites its own AOF from the snapshot
after a full sync.

A replica reads and parses the stream on one goroutine and applies it on
another, in batches of about 256 KiB, publishing its offset once per
batch. With `replica-apply-workers` above 1, writes whose keys are all in one
shard go to the worker that owns that shard, and every other command waits
for the workers to finish and runs alone; a batch is published only when the
workers are idle. Order is then kept per key and at batch boundaries, not
across keys within a batch.

Known gaps: the snapshot does not store the replication ID and offset, so a
restarted replica always does a full resync (B27), and there is no automatic
failover.

## 7. Security boundaries

| Boundary | Mechanism |
|---|---|
| Who may connect | `bind`; protected mode refuses non-local clients while no password is set |
| Who may run commands | `requirepass` + `AUTH`; before `AUTH` a command may have at most 10 arguments of 16 KiB |
| Dangerous commands | `DEBUG` needs `enable-debug-command`; `rename-command X ""` disables any command |
| Where files go | `dir` and `dbfilename` cannot be changed at runtime unless `enable-protected-configs` allows it |
| Scripts | Read-only globals and library tables, bounded recursion, `BUSY` after `lua-time-limit` |
| Hostile input | Bulk lengths and snapshot/`RESTORE` payload lengths are never trusted for allocation |

TLS (`tls-port`, `tls-replication`, `tls-cluster`) is built in `server/tls.go` and `tls_client.go` from the shared helpers in `src/internal/tlsconf`; TLS connections are served by goroutines, never the epoll loops. See [guides/05-security.md](guides/05-security.md#7-tls).

## 8. Web console

`src/internal/web` holds a built-in console, started by `distcache-server` on
`web-port` (default 7380, `0` turns it off) once the server is ready and closed
before the final save on shutdown. Its pages are a dashboard fed by
server-sent events, a key browser with per-type viewers, keyspace charts, an
operation explorer (a catalogue of demos and reference cards that run in a
per-session `ex:<tag>:` key namespace and show keys before and after), a
command console and a Pub/Sub page. All charts are SVG drawn by `html/template`.
It talks to the server through in-process sessions (`server.Session`), so its
commands take the same path as any client's, and it never reads the keyspace
directly. Each browser session has two: one for the command console, which
carries the user's MULTI, WATCH and blocking commands, and one for every
other page, so those never interfere; both follow the database the browser
selected last. Access is checked per request: with `requirepass` set a
browser logs in, without one only a same-machine browser is served and
everyone else gets a 403. A request the browser marks as sent for another
site (`Sec-Fetch-Site: cross-site` or `same-site`) never creates a session or
runs a command. HTTPS uses a generated self-signed certificate or your own. See
[guides/02-web-console.md](guides/02-web-console.md) for use, and the designs in
[superpowers/specs/2026-11-10-web-console-design.md](superpowers/specs/2026-11-10-web-console-design.md)
and
[superpowers/specs/2026-12-02-web-console-project-1-design.md](superpowers/specs/2026-12-02-web-console-project-1-design.md).

## 9. Code map

| Layer | Package / file |
|---|---|
| Entry points | `src/cmd/distcache-server`, `src/cmd/distcache-bench` |
| Config (live, atomics), logging | `src/internal/config`, `src/internal/logger` |
| Wire protocol | `src/internal/resp` |
| Connection, dispatch, commands | `src/internal/server` (`client.go`, `dispatch.go`, `commands.go`, `cmd_*.go`) |
| Keyspace, eviction, codec | `src/internal/storage` |
| Data structures | `src/internal/ds` (list, hash, set, zset, stream, HLL, geo, glob) |
| Scripting | `src/internal/lua`, `src/internal/server/scripting.go` |
| Test helpers | `src/internal/testutil`, `src/test/e2e` |
| Client examples | `examples/` (Go, Java, Python, Node) |
| Web console | `src/internal/web` (templates and static files embedded in the binary) |
| Packaging | `deploy/docker`, `deploy/kubernetes`, `deploy/systemd`, `deploy/distcache.conf`, `scripts/release.sh`, `scripts/gen-homebrew.sh`, `scripts/gen-scoop.sh` |
| Benchmarks, generated docs | `scripts/bench.sh`, `scripts/bench-slow-command.sh`, `src/cmd/gencommands` |

## 10. Where this is heading

The seven sub-projects and their status are on the
[roadmap](roadmap.md).

Today every write passes through one propagator mutex (`propagator.mu`). That
is the main contention point sub-project 2 removes; the numbers it has to
beat are in [benchmarks.md](benchmarks.md).
