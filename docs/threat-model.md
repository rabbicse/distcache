# Threat model

This page says what DistCache protects, who it defends against, and what it
leaves to you. It reflects the 2.0.0 release. To report a problem, see
[../SECURITY.md](../SECURITY.md). How to configure things is in
[guides/05-security.md](guides/05-security.md).

## Assets

- The data set.
- Credentials: passwords, ACL password hashes (SHA-256, in the aclfile, the
  config file after `CONFIG REWRITE`, `ACL LIST` and `ACL GETUSER`), and
  TLS private keys and their passphrases (`tls-key-file-pass` is shown by
  `CONFIG GET` and written by `CONFIG REWRITE`, as in Redis). A SHA-256 hash of a weak password can be brute-forced offline, as
  with Redis: use long random passwords (`ACL GENPASS`).
  A password from the environment, the command line, a secret file or
  generation is never written to the config file or the aclfile (`CONFIG
  REWRITE`, `ACL SAVE`). One from the environment or the command line takes
  precedence over the aclfile at startup and at every `ACL LOAD`, so rotating
  it and restarting cannot leave an old password in force.
- The data files on disk (snapshot and AOF).
- Availability of the process.
- The integrity of replicas and the AOF.

## Attackers considered

| Attacker | Example | What DistCache does |
|---|---|---|
| Anyone who can reach the RESP port | Port published on `0.0.0.0` by Docker, a flat pod network, a cloud VPC | A server reachable from other hosts needs a password, generated if you gave none, unless you set `allow-no-auth`. AUTH is paced after failures. |
| An authenticated application client | A web app whose credentials leaked, a buggy job | ACL users limit each client to the commands, keys and channels its user allows, also inside `MULTI` and scripts; denials go to `ACL LOG`. Output buffer limits. `RESTORE` validates payloads. A client of the default user, or of a user with `+@all ~* &*`, still has full rights. |
| An authenticated client using `MIGRATE` | A client that makes the server connect to an internal host:port, or names a slow target | As in Redis, `MIGRATE` opens a TCP connection to any address the client names and sends `AUTH`, `SELECT` and `RESTORE` there. It reads one reply line per command and shows an error line from the target to the client. The target applies its own password and protected mode. `AUTH`/`AUTH2` credentials are hidden in SLOWLOG and MONITOR and never logged. A cached connection keeps its authentication until it has been idle for 10 s, and every reuse restarts that window, so meanwhile any client's `MIGRATE` to the same host:port uses it without credentials, as in Redis. While it waits on the target, `MIGRATE` holds the locks of its keys' shards, so the move stays atomic. Commands that need every shard (`EVAL`, `FCALL`, `FLUSHALL`, `BGSAVE` and the automatic save, an AOF rewrite, a replica's full sync) wait behind it, and clients on the shards they already locked wait with them: one slow target can stall most of the server, as one `MIGRATE` stalls all of Redis. Each step (connect, every 64 KiB written, every reply line) is bounded by the client's timeout, which is not capped, so the hold can last several timeouts. Shutdown interrupts it, cancels a connect in progress and lets no queued `MIGRATE` start a new one. Payloads are DistCache DUMP payloads: a Redis target refuses them with a checksum error and the keys stay on the source. Use `rename-command MIGRATE ""`, or ACL users without `MIGRATE` (it is in `@dangerous`), and egress rules if clients must not reach other hosts. |
| A web console user | An operator account with limited rights, a leaked console password | The console signs in through the ACL users with the same checks as `AUTH`, and its pages run as the user that signed in. Rotating a password with `ACL SETUSER` or `CONFIG SET requirepass`, turning a user off, or `ACL DELUSER` ends that user's open console sessions and applies to the next login. Without a password the console answers only this machine, and only while the default user is `on` and `nopass`. The dashboard is the exception: it samples as the default user, so it shows server-wide totals (ops/s, memory, clients, hits, keys per shard; no key names or values) to every console user, and it needs a default user that may run `INFO` and the other sampling commands. |
| An authenticated client using `SCRIPT DEBUG` | A user with `+eval +script` (the `@scripting` category) starts a debugging session and goes quiet, or stops reading | Both debugger modes run the script inside `EVAL`, holding every shard lock, so while a session waits for its client no other client's key command runs. This is the trade-off for having no fork: Redis's `YES` mode forks and only blocks the child. Bounds: `script-debug-idle-timeout` (default 300 s, `0` = none) ends a session whose client completes no command for that long (a slow drip of an unfinished command does not reset it), in YES mode rolling the dataset back; `script-debug-max-session` (default 3600 s, `0` = none) caps the whole session however active the client is (it is checked at debugger prompts, so a runaway loop is stopped after `busy-reply-threshold` of free running: locks are held for up to the larger of the two); debugger output has a 5 s write deadline that ends the session too; `SCRIPT KILL` stops a session (a YES session even after writes, since they are rolled back); a client that disconnects releases the server at once. Until one of those fires, other clients wait on the locks. Deny `SCRIPT DEBUG` (`-script|debug`, or `-@scripting` for users who do not run scripts) to users who must not be able to stall the server, and lower `script-debug-idle-timeout` and `script-debug-max-session` on shared servers. See [the debugger](internals/lua-debugger.md). |
| A stalled or slow consumer | A subscriber paused in a debugger | Output buffer limits by bytes, counted in `used_memory`. |
| A malicious or impersonated master | `REPLICAOF attacker`, or a man in the middle on the replication link | Bounded, streamed and validated full sync. A panic on the link is recovered and the sync retried. With `tls-replication yes` the replica checks the master's certificate chain against its CA (not the name, as Redis). |
| A network observer | Shared network, a compromised node, traffic mirroring | TLS on `tls-port` (mutual by default), `tls-replication` and `tls-cluster`. The plain port and the protobuf port stay cleartext: keep them on a private network, or set `port 0`. |
| A local unprivileged user on the host | Another account on a shared machine | Secret files must not be readable by others. Data files are created 0600 and the server warns about loose ones. |
| Someone reading process metadata | `ps`, `docker inspect`, `/proc/<pid>/cmdline` | Secrets can come from files and environment variables. The server removes the variables after reading. The shipped Compose, Kubernetes and systemd files use files. |
| A compromised CI dependency | A retagged GitHub Action | Pinned actions and base images, least-privilege tokens, a split release workflow. |
| A malicious server, for `distcache-cli` | A user points the CLI at a hostile host | A limit of 1000 levels of reply nesting. |

## Out of scope

- Root, or the server's own user, on the host. They can read memory and the
  secret files.
- Memory dumps, swap and core files.
- Denial of service by connection volume beyond `maxclients`. Use the
  network for that.
- Side channels other than password-compare timing. The compare is constant
  time, and `AUTH` hashes the password for an unknown user too, so the reply
  time does not tell which users exist.
- A client with `ACL` rights (`@admin`): it can give itself any permission,
  as in Redis. Keep `ACL`, `CONFIG` and `@dangerous` for administrators.
- Key names seen through client-side caching. A client with
  `CLIENT TRACKING ... BCAST` is told the names of changed keys under its
  prefixes, whatever its key patterns allow, and a client whose invalidations
  are redirected to another connection, of any user, sends them there; both
  as in Redis. Deny `client|tracking` to users that must not learn other key
  names.
- Equality probes. `SET key value IFEQ guess` and `DELEX key IFEQ guess`
  need only write access to the key, as in Redis, and their reply tells
  whether the value was `guess`.
- A Lua script that allocates without bound, or loops forever under a write
  lock. Redis behaves the same.
- Encryption of data at rest.

## Trust boundaries

```mermaid
flowchart LR
    subgraph Untrusted
        C[Clients]
        B[Browser]
        M[Master a replica follows]
    end
    subgraph Host
        subgraph Process[distcache-server]
            R[RESP listener<br/>auth, limits]
            W[Web console<br/>login, CSRF]
            RL[Replica link<br/>bounded, validated]
            K[(Keyspace)]
        end
        F[(Snapshot, AOF<br/>mode 0600)]
        S[Secret files<br/>and environment]
    end
    C -->|"RESP, cleartext"| R
    B -->|HTTPS| W
    M -->|"replication, cleartext"| RL
    R --> K
    W --> K
    RL --> K
    K --> F
    S -->|read at startup| Process
```

Bytes that cross a boundary into the process are checked: RESP lengths and
nesting, output sizes, the replication stream and `RESTORE` payloads. Files
that the process reads back (snapshot, AOF) go through the same value
checks.

## Audit findings

The 2026-12-04 audit found 2 High, 3 Medium, 7 Low and 6 Info findings. This
table gives the state in 2.0.0.

| ID | Severity | Finding | Status |
|---|---|---|---|
| H1 | High | Image ran with no password and protected mode off | Fixed. A password is generated, or the server refuses remote clients. The image usage line publishes on `127.0.0.1`. |
| H2 | High | Pub/sub and MONITOR output capped by count, not bytes | Fixed. `client-output-buffer-limit` is enforced by bytes. |
| M1 | Medium | A malicious master crashes the replica | Fixed. Full sync is bounded to 1 TiB, streamed to a file and validated. The link recovers from panics. |
| M2 | Medium | `RESTORE` accepts invalid values | Fixed. Values are validated for `RESTORE`, snapshots, the AOF and full sync. Fuzz tests cover the loaders. |
| M3 | Medium | No TLS; `tls-port` ignored silently | Fixed. `tls-port` serves TLS with Redis's directives (see the security guide, section 7); an incomplete TLS configuration is a startup error. |
| L1 | Low | SLOWLOG records AUTH and password changes | Fixed by the web console redaction work before this release. |
| L2 | Low | MONITOR shows AUTH passwords | Fixed, same work. |
| L3 | Low | No AUTH brute-force throttling | Fixed. AUTH is paced per source. |
| L4 | Low | Unbounded recursion in the CLI reply reader | Fixed. The depth limit is 1000. |
| L5 | Low | CI and release workflow hardening | Fixed. |
| L6 | Low | Secrets on command lines in shipped manifests | Fixed. Files and environment variables, and the manifests use them. |
| L7 | Low | Secret and data files created world-readable | Fixed for new files. Existing files keep their mode and the server warns. |
| I1 | Info | No default output limit or idle timeout for normal clients | Same as Redis. The security guide and `deploy/distcache.conf` advise `timeout` and `maxclients`. |
| I2 | Info | Lua has no memory limit | Deferred, as in Redis. |
| I3 | Info | `string.rep` overflow check | Fixed. |
| I4 | Info | `CONFIG GET requirepass` returns the secret | Same as Redis. The web console masks the values. |
| I5 | Info | `unixsocketperm` ignored | Fixed. |
| I6 | Info | No NetworkPolicy; service-account token mounted | Fixed. The base adds a NetworkPolicy and turns off the token. |
