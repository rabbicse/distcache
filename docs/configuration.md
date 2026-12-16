# Configuration

DistCache reads redis.conf-style files and redis-server-style `--name value`
arguments. `CONFIG GET`, `CONFIG SET` and `CONFIG REWRITE` work while the
server runs, and most settings change without a restart.

## Files and arguments

Pass a config file first, then any arguments that override it:

```sh
./bin/distcache-server /path/to/distcache.conf --maxmemory 2gb --appendonly yes
```

[deploy/distcache.conf](../deploy/distcache.conf) is a commented sample that
documents each setting. Files may use `include`. redis.conf directives that
DistCache does not support are accepted and ignored, so a config file copied
from Redis loads. Some settings that 2.0.0 ignored now take effect; the
[release notes](release-notes.md#upgrade-notes) list them.

A setting can come from several places. A later source wins over an earlier
one: the built-in default, then the config file (with its includes), then the
environment (`DISTCACHE_*` variables), then the command line.

## Defaults

| Setting | Default |
|---|---|
| Client port (`port`) | 7390 (Redis uses 6379, so both can run on one host) |
| Web console port (`web-port`) | 7380; `0` turns the console off |
| Snapshot file (`dbfilename`) | `dump.dcs` |
| Append-only file (`appendfilename`) | `appendonly.aof` |
| Keyspace shards (`--shards`) | 256, a power of two, fixed at startup |

To keep Redis's port, start the server with `--port 6379` or put
`port 6379` in the config file. 2.0.0 and earlier used 6379 by default.

## Security defaults

Security defaults follow Redis:

- With `protected-mode yes` and no `requirepass`, only loopback and Unix
  socket clients are accepted.
- A server with no password that is reachable from other hosts with
  protected mode off (as in the Docker image) generates a password, saves it
  in `<dir>/distcache.password` and prints it once. `allow-no-auth yes` turns
  that off.
- `dir`, `dbfilename` and `appendfilename` cannot be changed with
  `CONFIG SET` unless the server was started with
  `enable-protected-configs yes` (or `local`).
- `DEBUG` is refused unless the server was started with
  `enable-debug-command yes` (or `local`).

Beyond Redis, `requirepass-file`, `masterauth-file`, `DISTCACHE_PASSWORD_FILE`
and Docker or Kubernetes secrets keep passwords off the command line, and
`client-output-buffer-limit` is enforced.

TLS is off by default. `tls-port`, `tls-cert-file`, `tls-key-file` and
`tls-ca-cert-file` turn it on with mutual TLS (`tls-auth-clients yes`), as
in Redis; `tls-replication` and `tls-cluster` cover replicas and the cluster
bus. See the [security guide](guides/05-security.md#7-tls).

Coming from 1.x: since 2.0.0 a server reachable from other hosts without a
password generates one or refuses remote clients. Read the
[release notes](release-notes.md) before upgrading.

## More

- [Security guide](guides/05-security.md): where passwords come from, ACL
  users, output limits, AUTH pacing, TLS and a hardening checklist.
- [Threat model](threat-model.md): who the server defends against.
- [Deployment guide](guides/03-deployment.md): settings that matter in
  production, several servers on one host, compressed snapshots.
- [Web console guide](guides/02-web-console.md#1-ports-and-turning-it-off):
  the console's port, bind address and HTTPS.
