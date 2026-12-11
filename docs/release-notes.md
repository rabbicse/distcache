# Release notes

## Unreleased

### Default port

- The default port is now 7390 instead of 6379, so DistCache no longer
  collides with Redis. To keep the old port, start the server with
  `--port 6379` (or `port 6379` in the config file). `distcache-cli`,
  `distcache-bench`, the container image, the Compose and Kubernetes files
  and the examples use 7390. The web console is still on 7380.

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
  or keep the port on a private network.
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
