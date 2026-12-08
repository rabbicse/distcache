# Guide 5 — Security

This guide shows how to give DistCache its credentials, what the server does
when you give it none, and what to check before you expose it. The threat
model is in [../threat-model.md](../threat-model.md). To report a problem, see
[../../SECURITY.md](../../SECURITY.md).

## 1. The defaults

- `protected-mode yes`: with no password, only loopback and Unix socket
  clients are served.
- If there is no password, the server is reachable from other hosts and
  protected mode is off, the server generates a password (section 3). It does
  not start open unless you say `allow-no-auth yes`.
- `enable-protected-configs no`: `CONFIG SET` cannot change `dir` or
  `dbfilename`.
- `enable-debug-command no`.
- Snapshot, AOF and generated password files are created with mode 0600.

## 2. Where the password comes from

The server reads credentials itself, so they need not appear on the command
line. A source lower in the list of precedence loses to one higher up:
command line, then environment, then config file, then built-in default.

| Source | Form | Written by `CONFIG REWRITE` |
|---|---|---|
| Config file | `requirepass <password>` | yes |
| Config file | `requirepass-file <path>` | the `requirepass-file` line only |
| Environment | `DISTCACHE_PASSWORD=<password>` | no |
| Environment | `DISTCACHE_PASSWORD_FILE=<path>` | no |
| Implicit | `/run/secrets/distcache_password`, only if nothing above is set | no |
| Command line | `--requirepass <password>` (logs a warning) or `--requirepass-file <path>` | as the config file |
| Generated | section 3 | no |
| Runtime | `CONFIG SET requirepass <password>` | yes |

The same forms exist for a replica's password to its master:
`masterauth`, `masterauth-file`, `DISTCACHE_MASTERAUTH` and
`DISTCACHE_MASTERAUTH_FILE`.

Rules:

- Setting both `DISTCACHE_PASSWORD` and `DISTCACHE_PASSWORD_FILE` is a startup
  error. The same holds for the master pair.
- The server removes these variables from its environment after reading
  them.
- `requirepass-file` and `masterauth-file` can be set only at startup, not
  with `CONFIG SET`.
- `DISTCACHE_USERNAME` set to anything but `default` is a startup error:
  named users arrive with ACL support.
- A secret from the environment, a secret file or generation is never written
  to the log, to `INFO`, to an error message or by `CONFIG REWRITE`.

**Secret files.** The file must be a regular file. It must be mode 0600 or
0400 and owned by the server's user or by root. A file under `/run/secrets`
is also accepted when nobody can write it (for example 0444 or 0440), because
Docker and Kubernetes mount secrets that way. The server reads at most 4 KiB,
removes one trailing newline and refuses an empty file. When it refuses a
file, the message names the path, the mode found and the fix
(`chmod 600 <path>`).

## 3. The generated password

The server generates a password when all of these hold:

- the `default` user has no password;
- some `bind` address is not loopback (`0.0.0.0`, `*`, `::`, a host name or
  another IP);
- protected mode is off;
- `allow-no-auth` is not set.

| No password | Exposed | Protected mode | `allow-no-auth` | Result |
|---|---|---|---|---|
| no | any | any | any | Normal start |
| yes | no | any | any | Only local clients connect |
| yes | yes | yes | any | Remote clients get `-DENIED`; the server logs a warning |
| yes | yes | no | yes | Starts open; warning at startup and every 10 minutes |
| yes | yes | no | no | Generated password |

The password is 64 lowercase hex characters from `crypto/rand`. The server:

1. Saves it in `<dir>/distcache.password` with mode 0600.
2. Prints it once to standard error in a framed block. The log file never gets
   it.
3. Logs the path of the file.

On the next start the server reads the file again (so a file with a loose mode
is refused) and prints nothing. If you configure a password later, the file
is ignored and the log says you can delete it. In the container image the
password is in `docker logs <container>`.

Runtime changes that would put a reachable server in the last row of the
table are refused: `CONFIG SET requirepass ""` and `CONFIG SET protected-mode
no`. The reply is `ERR <param> would let clients from other hosts connect
without a password; set allow-no-auth yes at startup to allow it`.

## 4. Output limits

`client-output-buffer-limit` is enforced, by bytes, as in Redis. The format
is `class hard soft soft-seconds`. The defaults are Redis's:

```
client-output-buffer-limit normal 0 0 0
client-output-buffer-limit replica 268435456 67108864 60
client-output-buffer-limit pubsub 33554432 8388608 60
```

- A client above the hard limit is closed at once.
- A client that stays above the soft limit for more than the soft number of
  seconds is closed. The timer counts whole seconds, as Redis's does.
- Replica connections use `replica`. Clients with subscriptions use `pubsub`.
  `MONITOR` clients use `pubsub` too (Redis counts them as normal).
- A replica's usage is the number of bytes it is behind the end of the shared
  replication stream. The server checks it on its cron, so the interval
  depends on `hz`: 100 ms at the default `hz 10` (never more than 100 ms at
  `hz` 10 or more), `1/hz` seconds below that (1 s at `hz 1`). A stalled
  replica can pass its limit by up to the write rate times that interval
  before it is closed.
- `pubsub-max-queued-messages` (default 100000) still caps the queue by
  count.
- Queued output counts in `used_memory`. Output queued for normal and pubsub
  clients also counts against `maxmemory`, as in Redis, so a slow subscriber
  can make the server evict keys or refuse writes; replica output does not.
  `INFO` shows `mem_clients_normal`, `mem_clients_slaves`,
  `mem_total_replication_buffers` and
  `client_output_buffer_limit_disconnections`. `mem_total_replication_buffers`
  is all the replication stream still held. `mem_clients_slaves` counts only
  the bytes beyond the backlog window, kept for replicas that are behind it.
- A close is logged as a warning.

## 5. AUTH pacing

A source that fails `AUTH` (or `HELLO ... AUTH`) 10 times within 60 seconds
has each further attempt wait for a token. Tokens refill at 10 per second.
The wait comes before the password is checked, and a correct password does
not skip it. Replies are the same as without the wait.

- A source is an IPv4 address, an IPv6 /64, or all Unix socket clients
  together.
- The server tracks at most 65,536 sources and drops the oldest.
- `auth-throttle no` turns the wait off.
- Each failure adds one to `acl_access_denied_auth` in `INFO`. That counter
  survives `CONFIG RESETSTAT`, as in Redis 8.4.8.
- The web console keeps its own login lockout.

## 6. Hardening checklist

- [ ] A password is set (`requirepass-file`, a secret mount or the
      generated one), and nothing passes it on the command line.
- [ ] The port is reachable only from hosts that need it. Bind to a private
      address.
- [ ] `timeout 300` (or similar) for servers on an untrusted network, so idle
      and half-open connections do not pile up. The default is 0, never.
- [ ] `maxclients` is set for your file-descriptor limit (default 10000).
      Clients that have not sent AUTH count against it.
- [ ] `rename-command` hides commands applications do not need, for example
      `rename-command FLUSHALL ""` or `CONFIG`. `rename-command MIGRATE ""`
      stops clients from making the server connect to other hosts. While a
      `MIGRATE` waits on its target, up to its timeout per step, it holds its
      keys' shards, and commands that lock every shard (`EVAL`, `FLUSHALL`,
      `BGSAVE` and the automatic save, a replica's full sync) and the
      clients queued behind them wait too, as with Redis, where one
      `MIGRATE` blocks the whole server. A cached `MIGRATE` connection keeps
      its `AUTH` until it has been idle for 10 s (each reuse restarts that
      window) and is reused by any client's `MIGRATE` to the same target. The target must be a DistCache server: a Redis target
      rejects the payload with a checksum error and the keys stay here.
- [ ] `enable-debug-command` and `enable-protected-configs` stay at `no`.
- [ ] Kubernetes: the shipped NetworkPolicy admits only pods labelled
      `distcache-client: "true"` and the replicas. Your network plugin must
      enforce NetworkPolicy.
- [ ] The data directory is not readable by other users. The server warns at
      startup about files that are.
- [ ] Traffic is cleartext until TLS exists: AUTH passwords and data can be
      read by anyone on the path. Use a private network or a service mesh
      with mutual TLS.
- [ ] `tls-port` is not set. It is a startup error in this release.

## 7. Known differences from Redis

These come from the security work. They are also listed in
[../redis-compatibility.md](../redis-compatibility.md).

- `CONFIG SET requirepass ""` and `CONFIG SET protected-mode no` are refused
  when they would open a reachable server, unless `allow-no-auth yes`.
- `MONITOR` output is limited by the pubsub class.
- AUTH can reply more slowly after repeated failures.
- A replica applies its own `proto-max-bulk-len` to the stream from its
  master. Redis exempts the master link. The value is read once per master
  connection.
- A blocking command that arrives on the master link gets a null reply
  instead of blocking, because the master never blocks.
- `RESTORE` rejects a payload that holds an empty collection, and snapshot
  loading skips empty collections.
- `CONFIG RESETSTAT` keeps `acl_access_denied_auth`. This matches Redis 8.4.8
  (checked).

## 8. Release notes: action needed

See [../release-notes.md](../release-notes.md), section "2.0.0". In short: if
you ran with no password and protected mode off, clients now need the
generated password, or you must set `allow-no-auth yes`.
