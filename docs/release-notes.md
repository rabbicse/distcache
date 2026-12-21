# Release notes

## Unreleased

### New

- **TLS** with Redis's directives: `tls-port` (with `port 0` for a TLS-only
  server), `tls-cert-file`, `tls-key-file`, `tls-ca-cert-file`/`-dir`,
  `tls-auth-clients` (mutual TLS by default), `tls-protocols`,
  `tls-ciphers`, `tls-replication` for replicas, and `tls-cluster` for the
  cluster bus and `MIGRATE`. In cluster mode a node announces both client
  ports (`cluster-announce-tls-port` overrides the TLS one and
  `cluster-announce-port` the plain one, each only its own, as in Redis) and, as in Redis and whatever `tls-cluster` says, a client gets the
  TLS or plain ports according to its own connection, a TLS-only node being
  given to plain clients with port 0. `CONFIG SET` of the
  certificate, key or CA applies to new connections and is refused, leaving
  the old configuration in place, when the new files cannot be used.
  `scripts/gen-tls-certs.sh` writes test certificates. See
  [guides/05-security.md](guides/05-security.md#7-tls), section 7, for what
  Go's TLS does differently (TLS 1.3 suites, DH parameters, PKCS#8-encrypted
  keys).

- **`gc-heap-floor auto`**, the new default, sizes the garbage collector's
  headroom from `maxmemory` or the machine's or container's memory (cgroup
  `memory.max`, `GOMEMLIMIT`) and keeps it above the live heap as the data
  grows, so a write-heavy server is expected to collect less often. `INFO memory`
  shows the setting (`gc_heap_floor`), the floor in effect
  (`gc_heap_floor_effective`) and `gc_percent`.

- **`gc-memory-limit auto`**, the new default, gives the Go runtime a soft
  memory limit when the server knows a ceiling: 90% of a cgroup memory limit,
  or `maxmemory` plus half of it (at least 64 MB more) and about 24 KB per
  connection, the smaller of the two. Near the limit the garbage collector
  runs sooner and gives up the `gc-heap-floor` headroom, so memory is
  expected to stay closer to the data than Go's default of about twice the
  live heap. Without a cgroup limit or `maxmemory`, or with `GOMEMLIMIT` set,
  nothing changes. When what the runtime uses (live heap, fragmentation,
  stacks, metadata) comes within 10% of the limit, the limit in effect is
  raised to 1.25x of it so the collector does not run constantly, but never
  above 98% of a container's memory limit. `INFO memory` shows the setting
  (`gc_memory_limit`), the limit in effect (`gc_memory_limit_effective`) and
  the runtime's heap goal (`gc_heap_goal`). `CONFIG SET gc-memory-limit`
  applies at once; `0` turns it off.

### Upgrade notes

- **`gc-memory-limit` defaults to `auto`.** A server with `maxmemory`, or
  in a container with a memory limit, now runs with a Go memory limit and
  collects garbage sooner as it nears it. Set `gc-memory-limit 0` for the
  old behaviour. Explicit sizes below 32 MB are refused.
- **With `GOGC` in the environment the GC watcher now runs in limit-only
  mode.** It still leaves `GOGC` and `gc-heap-floor` alone, as before, but it
  now applies `gc-memory-limit`. Set `gc-memory-limit 0` (or `GOMEMLIMIT`)
  to keep the runtime's own limit.
- **`gc-heap-floor` defaults to `auto`** instead of `64mb`. On a machine
  with 16 GB and no `maxmemory` a server may hold up to 1 GB more garbage
  while its data is small (at most 2 GB, or half of `maxmemory`). Set
  `gc-heap-floor 64mb` for the old behaviour, or `0` for Go's default.
- **`tls-port` no longer fails the start.** A configuration that set it now
  needs `tls-cert-file`, `tls-key-file` and, with `tls-auth-clients` at its
  default `yes`, `tls-ca-cert-file` or `tls-ca-cert-dir`; the server refuses
  to start without them and names the missing one.

## 2.1.0

This release adds cluster mode, an HTTPS gateway for browsers and mobile
apps, vector sets, ACL users, the probabilistic data types of Redis 8.4,
client-side caching, compression and a redesigned web console. Data files
and replies stay compatible with 2.0.0. Read the upgrade notes first: the
default port changed, and some redis.conf settings that 2.0.0 ignored now
take effect.

### Upgrade notes

- **The default port is now 7390 instead of 6379**, so DistCache no longer
  collides with Redis. To keep the old port, start the server with
  `--port 6379` (or `port 6379` in the config file). `distcache-cli`,
  `distcache-bench`, the container image, the Compose and Kubernetes files
  and the examples use 7390. The web console is still on 7380.
- **Settings that 2.0.0 accepted and ignored now act.** Check a config file
  copied from Redis for these:
  - `io-threads N` (N above 1) now sets `threads`, the number of threads
    that run requests. Remove it to keep automatic sizing (one per CPU).
    `io-threads 1`, Redis's default, still means automatic.
  - `rdbcompression yes` now compresses snapshots, the AOF rewrite preamble
    and full syncs. 2.0.0 cannot read a compressed snapshot.
  - `cluster-enabled yes` now starts the server in cluster mode.
- **Downgrading to 2.0.0** works with the same data files unless you used
  `rdbcompression` or value compression. In that case rewrite the data
  plain first, as described in
  [guides/08-compression.md](guides/08-compression.md), section 5.

### New

- **Cluster mode** (`cluster-enabled yes`): Redis Cluster's slots, node
  table, `nodes.conf`, cluster bus, failure detection and failover, so
  Redis Cluster clients work unchanged. See
  [guides/07-cluster.md](guides/07-cluster.md).
- **HTTPS gateway** (`distcache-gateway`, its own Go module): a JSON API for
  browsers and mobile apps over HTTP/1.1, HTTP/2 and HTTP/3, with a token
  file, per-token rate limits, Server-Sent Events subscriptions and cluster
  redirects. Examples for the browser, Android and iOS are in
  `examples/gateway`. See [guides/09-gateway.md](guides/09-gateway.md).
- **Vector sets**: `VADD`, `VSIM` and the other `V*` commands of Redis 8.4.
- **Probabilistic types**: Bloom filters (`BF.*`), cuckoo filters (`CF.*`),
  t-digest (`TDIGEST.*`), count-min sketch (`CMS.*`) and Top-K (`TOPK.*`).
- **ACL users** as in Redis 8.4: `ACL SETUSER` and the other `ACL`
  commands, rules, selectors, `aclfile`, `user` lines in the config file,
  `acl-pubsub-default`, `acllog-max-len` and `masteruser`. The web console
  signs in through the ACL users.
- **Client-side caching**: `CLIENT TRACKING` and `tracking-table-max-keys`.
- **Compression**, off by default: string values (`value-compression`, LZ4
  or DEFLATE, per key pattern or per connection) and snapshots
  (`rdbcompression`). See [guides/08-compression.md](guides/08-compression.md).
- **Protobuf port** (`protobuf-port`, off by default): a second listener for
  programs that already speak protobuf, with typed requests for the common
  string and key commands. See [guides/06-protobuf.md](guides/06-protobuf.md).
- **Lua debugger**: `SCRIPT DEBUG YES|SYNC` with the redis-cli `--ldb`
  protocol, EVAL shebang lines and script flags.
- **More Redis 8.4 commands**: `DIGEST`, `DELEX`, `MSETEX`,
  `SET IFEQ/IFNE/IFDEQ/IFDNE`, `XDELEX`, `XACKDEL`, `KEEPREF`/`DELREF`/`ACKED`
  on `XADD` and `XTRIM`, `XREADGROUP ... CLAIM`, `MIGRATE`, `FAILOVER`,
  `PFDEBUG`, `PFSELFTEST`, `ASKING`, `RESTORE-ASKING`, `TRIMSLOTS`, and
  `COMMAND INFO`/`COMMAND DOCS` with Redis 8.4's key specs, tips and history.
- **Web console**: a live dashboard with charts, a Settings page that
  changes the server live, a Playground of guided tutorials, a Connect page
  with client snippets, a Docs menu, a Cluster tab and a consistent design.
- **`net-mode epoll`** (Linux, default `goroutine`): serves TCP clients from
  event loops.
- **`threads`** sets how many threads run requests (default: one per CPU).

### Performance

- Pipelines of writes to one key run as one batch (`SET`, `LPOP`/`RPOP`,
  `SPOP` and others); requests are parsed in place and a repeated request
  once.
- `SET` overwrites an existing key's entry in place; connection buffers
  start small; the garbage collector runs less often while the heap is
  small (`gc-heap-floor`).
- `reply-coalesce` (default no) reads a split pipeline before replying.
- Write propagation encodes outside its lock into pooled buffers.
- Scripts waiting for the keyspace run under one lock acquisition and reuse
  their reply buffers. They run in the order they arrived, so a short
  script no longer waits behind a later one that runs long.
- Vector search uses AVX2 for the Q8 dot product, and `VADD ... CAS`
  searches for neighbours in parallel.
- The release binaries are built with profile-guided optimization.

Measurements are in [benchmarks.md](benchmarks.md).

### Replication

- All replicas now read one shared replication stream instead of each having
  its own send buffer. The backlog is the retained window of that stream.
  Each replica has its own writer, which sends with `writev` and joins small
  writes.
- The replica `client-output-buffer-limit` now acts on how far a replica is
  behind the end of the shared stream. The server checks it on its cron, so
  the interval depends on `hz`: 100 ms at the default `hz 10`, `1/hz` seconds
  below that. A stalled replica can pass its limit by up to the write rate
  times that interval.
- `INFO` has a new field, `mem_total_replication_buffers`. A replica's `omem`
  in `CLIENT LIST` is how far it is behind the end of the stream;
  `mem_clients_slaves` counts only the part beyond the backlog window.
- `MEMORY STATS` `replication.backlog` reports the bytes the backlog holds
  now, not the configured `repl-backlog-size`.
- `repl-backlog-ttl` (default 3600) frees the backlog after that many seconds
  with no replicas and gives the server a new replication ID. 0 keeps it
  forever. As in Redis, `REPLICAOF NO ONE` restarts the count.
- `repl-disable-tcp-nodelay` (default no) sets whether replica links use
  Nagle's algorithm.
- `WAIT` now returns as soon as the replica's acknowledgement arrives, instead
  of on the next 5 ms poll.
- A replica reads and parses its master's stream on one goroutine and applies
  it on another, still in the master's order.
- New setting `replica-apply-workers` (1 to 64, default 1, live). Above 1 a
  replica applies single-shard writes on that many per-shard workers. Each
  key keeps the master's order and the data equals the master's at every
  batch boundary, but within a batch a reader may see writes to different
  keys out of order. The default keeps the exact order.

## 2.0.0

This release changes a default. A server that was reachable from other hosts
with no password used to start open. It now generates a password, or refuses
remote clients. Version 2.0.0 reports it by number.

### Action needed

Read the list for your setup.

- **You ran the container image, or `--protected-mode no`, with no password.**
  Clients now get `NOAUTH Authentication required.` At first start the server
  prints a generated password to standard error once, saves it in
  `<dir>/distcache.password` (mode 0600) and logs the path. Pick one:
  1. Use the generated password: `docker logs <container>`, or read the file.
     Clients send `AUTH <password>`.
  2. Choose your own: set `requirepass-file` or `DISTCACHE_PASSWORD_FILE`,
     or mount a secret at `/run/secrets/distcache_password`.
  3. Keep the old behaviour: `allow-no-auth yes` or
     `DISTCACHE_ALLOW_NO_AUTH=yes`. The server logs a warning at startup and
     every 10 minutes.
- **You run a replica of such a master.** The replica logs "master requires
  authentication (set masterauth)". Set `masterauth-file` or
  `DISTCACHE_MASTERAUTH_FILE` to the master's password.
- **You start the server with a password on the command line.** It still
  works, with a warning. Move it to `requirepass-file` or
  `DISTCACHE_PASSWORD_FILE`.
- **You set `tls-port`.** It used to be ignored without a message. The server
  now refuses to start. TLS is not implemented yet; terminate it in a proxy
  or keep the port on a private network. (Later releases implement TLS; see
  "Unreleased" above.)
- **You change `requirepass`, `protected-mode` or the default user at
  runtime.** `CONFIG SET requirepass ""` and `CONFIG SET protected-mode no`
  are refused when they would let clients from other hosts connect without a
  password. Start with `allow-no-auth yes` if you need that.
- **Another account on the host reads your data files.** New snapshot, AOF
  and temporary files are created with mode 0600. Existing files keep their
  mode until they are rewritten. The server warns at startup about files that
  group or others can read.
- **You set `DISTCACHE_USERNAME` to anything but `default`.** The server
  refuses to start. Named users arrive with ACL support.

Nothing changes for a server that already has a password, or one that only
listens on loopback, or one that runs with the default protected mode on
(`0.0.0.0` bind, no password): local clients keep working and the server logs
one warning line.

### Also in this release

- `client-output-buffer-limit` is enforced, by bytes, for normal, replica and
  pubsub clients, with Redis's defaults. Client output counts in
  `used_memory`. INFO gains `mem_clients_normal`, `mem_clients_slaves` and
  `client_output_buffer_limit_disconnections`.
- Output queued for normal and pubsub clients now counts against
  `maxmemory`, as in Redis: with `maxmemory` set, a slow subscriber can make
  the server evict keys or refuse writes, which 1.x never did.
- AUTH waits after repeated failures from one source. Replies are unchanged.
  INFO gains `acl_access_denied_auth`.
- A replica survives any bytes from its master: the full sync is bounded and
  streamed to a file, and checked while loading.
- With `appendfsync everysec` or `no`, a write is acknowledged only after it
  reaches the kernel, so killing the server process no longer loses
  acknowledged writes (before: 10 of 20 kill runs lost some; now 0 of 20).
  Power loss can still lose up to about one second under `everysec`.
- Starting with `appendonly yes` when only a snapshot exists loads the
  snapshot and writes it into the new AOF, instead of starting empty.
- `RESTORE`, snapshot loading and AOF loading validate values.
- `distcache-cli` stops at 1000 levels of reply nesting instead of crashing.
- New directives: `requirepass-file`, `masterauth-file`, `allow-no-auth`,
  `auth-throttle`. `unixsocketperm` works.
- Compose, Kubernetes and systemd files no longer put passwords on command
  lines. Kubernetes adds a NetworkPolicy.
- Differences from Redis introduced here are listed in
  [docs/redis-compatibility.md](redis-compatibility.md).

See the [security guide](guides/05-security.md) for details.
