# Guide 5 — Security

For a plain-language start, see [passwords in the getting-started guide](../getting-started/README.md#5-passwords).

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
- `DISTCACHE_USERNAME` names the user the password belongs to (section 4.6).
  Unset or `default` means the default user.
- A secret from the environment, a secret file or generation is never written
  to the log, to `INFO`, to an error message, by `CONFIG REWRITE` or by `ACL
  SAVE`.
- A password from the environment or the command line takes precedence over
  the aclfile and the config file's `user` lines (section 4.5).

**Secret files.** The file must be a regular file. It must be mode 0600 or
0400 and owned by the server's user or by root. A file under `/run/secrets`
is also accepted when nobody can write it (for example 0444 or 0440), because
Docker and Kubernetes mount secrets that way. The same goes for a file in
systemd's credentials directory (`$CREDENTIALS_DIRECTORY`, filled by
`LoadCredential=`): newer systemd lets the service user read it through an
ACL, so it shows as root-owned 0440. The server reads at most 4 KiB,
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

## 4. ACL users

DistCache has Redis 8.4's ACL users: `ACL SETUSER`, `DELUSER`, `GETUSER`,
`LIST`, `USERS`, `WHOAMI`, `CAT`, `LOG`, `DRYRUN`, `GENPASS`, `LOAD` and
`SAVE`, with Redis's rules, replies and errors. Every connection starts as
the `default` user; `AUTH <user> <password>` or `HELLO 3 AUTH <user>
<password>` switch it.

### 4.1 Rules

| Rule | Meaning |
|---|---|
| `on`, `off` | The user can or cannot authenticate. Connections already authenticated keep working. |
| `>pw`, `<pw` | Add or remove a password. |
| `#<sha256>`, `!<sha256>` | Add or remove a password by its SHA-256 in lowercase hex. |
| `nopass`, `resetpass` | Any password works; forget every password. |
| `+cmd`, `-cmd`, `+cmd\|sub`, `+cmd\|arg` | Allow or deny a command, a subcommand (`+config\|get`) or a first argument (`+select\|0`). |
| `+@cat`, `-@cat`, `allcommands`, `nocommands` | Allow or deny a category; `allcommands` is `+@all`. `ACL CAT` lists categories. |
| `~pat`, `%R~pat`, `%W~pat`, `allkeys`, `resetkeys` | Key patterns: read and write, read only, write only. |
| `&pat`, `allchannels`, `resetchannels` | Pub/Sub channel patterns. |
| `(...)`, `clearselectors` | Add a selector: a second set of command, key and channel rules. A command runs if any selector allows it. |
| `reset` | Back to a new user: off, no passwords, no permissions. |

Rules apply all or nothing. Passwords are stored as SHA-256 hashes, as in
Redis, and compared in constant time. `ACL LIST` and `ACL GETUSER` show the
hashes, never the passwords. `ACL SETUSER`, `DELUSER` and `GETUSER` are
redacted in `SLOWLOG` and hidden from `MONITOR`.

A command a user may not run gets Redis's `NOPERM` reply, for example
`-NOPERM User app has no permissions to run the 'flushall' command` or
`-NOPERM No permissions to access a key`, and an `ACL LOG` entry. The checks
cover commands inside `MULTI` (again at `EXEC`, in case the rules changed),
`redis.call` inside scripts and functions (`ERR ACL failure in script: ...`),
and the channels of `PUBLISH` and `(P|S)SUBSCRIBE`. Key patterns know which
keys a command reads and which it writes, from Redis 8.4's key
specifications: `%R~cache:*` allows `GET cache:1` but not `SET cache:1 v`.
`INFO stats` counts denials in `acl_access_denied_cmd`, `_key`, `_channel`
and `_auth`; `CONFIG RESETSTAT` keeps them, as Redis does.

### 4.2 Changes to a user

- `ACL SETUSER` applies to the user's open connections at once.
- If a user loses access to a channel that one of its connections is
  subscribed to, that connection is closed.
- `ACL DELUSER` closes the user's connections. The connection that runs it
  gets its reply first.
- `ACL LOAD` closes the connections of users the file no longer has.

### 4.3 The default user and requirepass

`requirepass` is the default user's password, as in Redis: setting it runs
`resetpass` and `>password` on the default user, and an empty value makes the
default user `nopass`. `ACL SETUSER default ...` changes the same user. The
startup rule of section 3 looks at the default user: it is "without a
password" while it is `on` and `nopass`. For the same reason, `ACL SETUSER
default on nopass` and `ACL LOAD` of a file that does that are refused on a
reachable server unless `allow-no-auth yes`.

The web console signs in through the same user table, with the same checks
as `AUTH`: a username and password, or the password alone for the default
user. Its pages run as the user that signed in, with that user's
permissions; the dashboard's own statistics sampler runs as the default
user. So `ACL SETUSER default resetpass >new` changes the console password,
`ACL SETUSER default off` locks the default user out of the console, and
`ACL DELUSER` ends the deleted user's console sessions. A change of a
user's passwords or of its on/off state (including `CONFIG SET requirepass`
for the default user) also ends that user's open console sessions, since a
session cookie outlives a connection; RESP connections keep working, as in
Redis. Without ACL users this is the same as signing in with
`requirepass`. The console offers this machine a session without a password
only while the default user is `on` and `nopass`; turning it off ends those
sessions.

### 4.4 Users in the config file

```
user app on >app-password ~app:* &app:* +@all -@dangerous
user metrics on >metrics-password +info +ping
```

`CONFIG REWRITE` writes every user as a `user` line, with password hashes.
It leaves out the default user while that user is just `requirepass`, so a
password from the environment or a secret file is not written.

### 4.5 The aclfile

`aclfile /etc/distcache/users.acl` keeps users in a separate file, one `user`
line each, in the same format. A relative path is relative to `dir`. `ACL
LOAD` replaces every user with the file's, or changes nothing if the file has
an error. `ACL SAVE` writes the file through a temporary file and a rename,
with mode 0600. A file without a `default` user gets the built-in default
user with `requirepass` applied. `aclfile` and `user` lines cannot be used
together.

A password from the environment or the command line (`DISTCACHE_PASSWORD`,
`DISTCACHE_PASSWORD_FILE`, `--requirepass`, `--requirepass-file`) takes
precedence over the aclfile and the `user` lines, following section 2's
order. After the users are loaded at startup, and again after every `ACL
LOAD`, it replaces the passwords of the user it belongs to (the default
user, or the `DISTCACHE_USERNAME` user), which keeps the rules the file
gives it. So changing `DISTCACHE_PASSWORD` and restarting takes effect even
when the file defines that user. A password from the
config file does not: as in Redis, a `default` user in the aclfile wins over
`requirepass`.

`ACL SAVE` never writes a password from the environment, the command line,
a secret file or generation. A user the server created from such a password
is left out; a file's user whose password the environment replaced is
written as the file had it; once `ACL SETUSER` changes such a user, it is
written without the configured password. After `ACL SETUSER` on a user
whose password came from the environment, `ACL SAVE` keeps neither the
environment's password nor the file's original passwords, only those
`ACL SETUSER` gave it. A password from the config file or from `CONFIG SET
requirepass` is written, as Redis writes every user: after `CONFIG SET
requirepass new` and `ACL SAVE`, the default user has the new password at
the next start (unless the environment sets one, which takes precedence
again). `CONFIG REWRITE` follows the same rules for `user` lines, except
that it leaves out a default user that only carries `requirepass`, since
the `requirepass` line recreates it.

### 4.6 DISTCACHE_USERNAME

With `DISTCACHE_USERNAME=app` and a password from `DISTCACHE_PASSWORD`,
`DISTCACHE_PASSWORD_FILE`, `requirepass-file` or a secret mount, the server
creates user `app` with that password and full access (`on ~* &* +@all`),
and turns the default user off with no password. Clients then need `AUTH app
<password>`. The server does not start if there is no password. If the
config file or the aclfile already defines `app`, that definition keeps its
rules and gets the configured password instead of its own (section 4.5). A
file without a `default` user gets one that is off. `ACL LOAD` keeps `app`
and its connections even when the file does not list it. Neither `CONFIG
REWRITE` nor `ACL SAVE` writes the configured password.

With `DISTCACHE_USERNAME`, the password from `requirepass-file` in the
config file is treated like the environment's: it is `app`'s password,
whatever the file says.

### 4.7 Replicas

A replica authenticates to its master with `AUTH <masteruser> <masterauth>`
when `masteruser` is set, else `AUTH <masterauth>`. The master's user needs
at least `+psync +replconf +ping`.

### 4.8 Other settings

- `acllog-max-len` (default 128): how many `ACL LOG` entries are kept.
- `acl-pubsub-default` (default `resetchannels`): whether new users start
  with access to no channel or to every channel (`allchannels`).

## 5. Output limits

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

## 6. AUTH pacing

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

## 7. TLS

DistCache serves Redis clients over TLS with Redis's directives and
defaults. Any client that speaks `rediss://` or has a TLS option works
(`redis-cli --tls`, `distcache-cli --tls`, go-redis, redis-py, Lettuce,
ioredis, ...). TLS is off until `tls-port` is set.

### 7.1 Certificates

You need a CA certificate, a server certificate and its key, all PEM. For a
trial, `scripts/gen-tls-certs.sh [dir]` writes a throwaway CA, a server
certificate (for `localhost`, `127.0.0.1`, `::1` and the names in `HOSTS`)
and a client certificate, like Redis's `utils/gen-test-certs.sh`:

```sh
HOSTS="cache1.internal 10.0.0.5" scripts/gen-tls-certs.sh /etc/distcache/tls
```

The same with plain `openssl`:

```sh
openssl genrsa -out ca.key 4096
openssl req -x509 -new -nodes -sha256 -key ca.key -days 3650 -subj "/CN=My CA" -out ca.crt
openssl genrsa -out server.key 2048
openssl req -new -key server.key -subj "/CN=cache1" -out server.csr
printf 'extendedKeyUsage=serverAuth,clientAuth\nsubjectAltName=DNS:cache1.internal,IP:10.0.0.5\n' > server.ext
openssl x509 -req -sha256 -in server.csr -CA ca.crt -CAkey ca.key -CAcreateserial -days 365 -extfile server.ext -out server.crt
```

A certificate with an `extendedKeyUsage` must list `serverAuth` to be served
to clients and `clientAuth` to be presented as a client (to a master, to
cluster peers, or by a client application). One without the extension is
accepted for both, as in OpenSSL.

### 7.2 Server

```
tls-port 7391
tls-cert-file /etc/distcache/tls/server.crt
tls-key-file /etc/distcache/tls/server.key
tls-ca-cert-file /etc/distcache/tls/ca.crt
```

`tls-port` listens on every `bind` address next to `port`. With `port 0`
only TLS is served (`port 0` alone keeps its DistCache meaning, a free
port). The handshake runs on the connection's own goroutine with a 10 s
limit, so a slow or silent peer never holds up other connections, and a
failed handshake is logged at `debug` level only. Protected mode and
`maxclients` apply after the handshake, and their errors are sent over TLS.
TLS connections are always served by goroutines; `net-mode epoll` applies to
the plain port only.

`tls-auth-clients` decides whether clients must present a certificate signed
by the CA:

| Value | Client certificate |
|-------|--------------------|
| `yes` (default) | required (mutual TLS) |
| `optional` | verified if given, not required |
| `no` | not asked for |

With `yes` or `optional` the CA (`tls-ca-cert-file`, or `tls-ca-cert-dir`,
a directory of PEM files) is required. A TLS client certificate does not log
anyone in: AUTH and ACL users work as on the plain port.

The server refuses to start, and says why, when `tls-port`,
`tls-replication` or `tls-cluster` is set without `tls-cert-file` and
`tls-key-file`, without a CA where one is needed, or with a file that cannot
be read or a key that does not match its certificate.

### 7.3 Clients

```sh
# mutual TLS (tls-auth-clients yes)
distcache-cli -p 7391 --tls --cacert ca.crt --cert client.crt --key client.key PING
redis-cli -p 7391 --tls --cacert ca.crt --cert client.crt --key client.key PING
# tls-auth-clients no or optional
distcache-cli -u rediss://:password@cache1.internal:7391 --cacert ca.crt
```

Clients check the server's name against the certificate, so connect with a
name or address the certificate lists (`--sni` overrides it). See
[04-cli.md](04-cli.md) for every `--tls` option.

### 7.4 Replication and cluster

| Setting | Effect |
|---------|--------|
| `tls-replication yes` | A replica connects to its master with TLS. Point `replicaof` at the master's `tls-port`. The master needs nothing new. |
| `tls-cluster yes` | The cluster bus uses mutual TLS, `MIGRATE` connects to its target with TLS, and the default bus port is `tls-port` + 10000. Set `tls-replication yes` too, since cluster replicas follow their primary on its TLS port. |

In cluster mode each node announces both its client ports, with
`tls-cluster` yes or no, and, as in Redis, the port a client is given
depends only on its own connection: over TLS, `MOVED`, `ASK`,
`CLUSTER SLOTS`, `NODES` and `REPLICAS` carry every node's TLS port; on the
plain port, every node's plain port, and `0` for a TLS-only node (`port 0`).
`CLUSTER SHARDS` gives both kinds of client `tls-port` and, for a node that
has one, `port`. As in Redis, `cluster-announce-port` overrides only the
announced plain port and `cluster-announce-tls-port` only the TLS one, with
`tls-cluster` yes or no: `cluster-announce-port` never stands in for the TLS
port (redis.conf says it does when `cluster-announce-tls-port` is unset, but
Redis 8.4 does not), and neither changes the bus port.

As the client in these links DistCache presents `tls-client-cert-file` and
`tls-client-key-file`, or the server certificate when they are not set. It
verifies the master's or peer's certificate chain against the CA but not its
name, like Redis: nodes are reached by IP and often share one certificate.
The cluster bus always requires a client certificate, whatever
`tls-auth-clients` says.

### 7.5 Changing certificates at run time

`CONFIG SET` of `tls-cert-file`, `tls-key-file`, `tls-key-file-pass`,
`tls-client-*`, `tls-ca-cert-file`, `tls-ca-cert-dir`, `tls-auth-clients`,
`tls-protocols`, `tls-ciphers`, `tls-ciphersuites`, `tls-session-caching`
and `tls-replication` rebuilds the TLS configuration. New connections use
the new one; established connections keep theirs. Set the certificate and
its key in one command so they never mismatch:

```
CONFIG SET tls-cert-file /etc/distcache/tls/server-2027.crt tls-key-file /etc/distcache/tls/server-2027.key
```

If the new settings cannot be used (a missing file, a key that does not
match, an unknown cipher) the command fails with the reason, the parameters
keep their old values and the old configuration stays in use. `tls-port` and
`tls-cluster` are fixed at startup, like `port`.

### 7.6 Other settings and what Go does differently

| Setting | Behaviour |
|---------|-----------|
| `tls-protocols` | `TLSv1.2`, `TLSv1.3` or both (the default, shown as `""` by `CONFIG GET`, as in Redis). `TLSv1` and `TLSv1.1` are refused. |
| `tls-ciphers` | TLS 1.2 ciphers, OpenSSL names (`ECDHE-RSA-AES256-GCM-SHA384`) or Go's `TLS_...` names, colon-separated. Empty means Go's secure default. |
| `tls-ciphersuites` | Checked and otherwise ignored, with a warning in the log: Go always offers its three TLS 1.3 suites. |
| `tls-key-file-pass`, `tls-client-key-file-pass` | Decrypt a key in the legacy OpenSSL PEM encryption (`Proc-Type: 4,ENCRYPTED`, written by `openssl rsa -aes256 -traditional` or `openssl ec -aes256`). Keys in the PKCS#8 encrypted form (`ENCRYPTED PRIVATE KEY`, OpenSSL 3's default) are refused with an explanation, because Go's standard library cannot read them: convert the key, or store it unencrypted with mode 0600. |
| `tls-session-caching` | `yes` (default) lets clients resume sessions with session tickets; `no` turns resumption off. |
| `tls-session-cache-size`, `tls-session-cache-timeout` | Accepted and ignored: Go keeps no server-side session cache. |
| `tls-prefer-server-ciphers` | Accepted and ignored: Go chooses the cipher order itself. |
| `tls-dh-params-file` | Accepted and ignored: Go uses ECDHE, never finite-field DH. |

The protobuf port (`protobuf-port`) has no TLS: keep it on a private network.
For browsers and mobile apps, the HTTPS gateway ([09-gateway.md](09-gateway.md))
is the encrypted way in.
The web console has its own TLS settings (`web-tls*`,
[02-web-console.md](02-web-console.md)).

## 8. Hardening checklist

- [ ] A password is set (`requirepass-file`, a secret mount or the
      generated one), and nothing passes it on the command line.
- [ ] The port is reachable only from hosts that need it. Bind to a private
      address.
- [ ] `timeout 300` (or similar) for servers on an untrusted network, so idle
      and half-open connections do not pile up. The default is 0, never.
- [ ] `maxclients` is set for your file-descriptor limit (default 10000).
      Clients that have not sent AUTH count against it.
- [ ] Applications authenticate as their own ACL users, with only the
      commands, keys and channels they need (for example `-@dangerous`). The
      default user is kept for administration.
- [ ] `rename-command` hides commands applications do not need, for example
      `rename-command FLUSHALL ""` or `CONFIG`. `rename-command MIGRATE ""`
      (or ACL users without `MIGRATE`, which is in `@dangerous`) stops
      clients from making the server connect to other hosts. While a
      `MIGRATE` waits on its target, up to its timeout per step, it holds its
      keys' shards, and commands that lock every shard (`EVAL`, `FLUSHALL`,
      `BGSAVE` and the automatic save, a replica's full sync) and the
      clients queued behind them wait too, as with Redis, where one
      `MIGRATE` blocks the whole server. A cached `MIGRATE` connection keeps
      its `AUTH` until it has been idle for 10 s (each reuse restarts that
      window) and is reused by any client's `MIGRATE` to the same target.
      The target must be a DistCache server: a Redis target rejects the
      payload with a checksum error and the keys stay here.
- [ ] `enable-debug-command` and `enable-protected-configs` stay at `no`.
- [ ] Kubernetes: the shipped NetworkPolicy admits only pods labelled
      `distcache-client: "true"` and the replicas. Your network plugin must
      enforce NetworkPolicy.
- [ ] The data directory is not readable by other users. The server warns at
      startup about files that are.
- [ ] Clients from other hosts connect to `tls-port` (section 7), or the
      plain port is on a private network: on the plain port AUTH passwords
      and data can be read by anyone on the path. For a TLS-only server set
      `port 0`.
- [ ] With TLS, `tls-auth-clients` stays at `yes` unless every client has a
      password or an ACL user, and replicas and cluster nodes use
      `tls-replication yes` and `tls-cluster yes`.

## 9. Known differences from Redis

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
- `ACL SETUSER default on nopass` (and an `ACL LOAD` that leaves the default
  user like that) is refused on a reachable server unless `allow-no-auth
  yes`.
- An aclfile without a `default` user keeps `requirepass` as the default
  user's password. Redis resets the default user to `nopass`.
- `ACL SAVE` creates the file with mode 0600. Redis uses 0644 less the umask.
- `CONFIG REWRITE` leaves out the default user while it only carries
  `requirepass`. `CONFIG REWRITE` and `ACL SAVE` leave out the user made from
  `DISTCACHE_USERNAME` and never write a password from the environment, the
  command line, a secret file or generation. Redis writes every user as it
  is.
- A password from the environment or the command line replaces the
  passwords of its user (default, or `DISTCACHE_USERNAME`) after the aclfile
  is loaded and after `ACL LOAD`. Redis has no such sources.
- A user other than `default` that has `nopass` takes any password, as in
  Redis. The startup password rule (section 3) and protected mode look at the
  default user only, so they do not cover it. DistCache logs a warning for
  such a user when the server is bound to an address other hosts can reach:
  at startup, on `ACL SETUSER` and on `ACL LOAD`. Redis does not warn.
- A restricted user who sends an unknown subcommand gets `NOPERM` for the
  container command when the container is not allowed, where Redis answers
  `unknown subcommand`. The reply for allowed users is unchanged.
- Bloom filter writes (`BF.ADD`, `BF.RESERVE`, `BF.LOADCHUNK`, ...) need
  read and write access to their key, and the reads (`BF.EXISTS`,
  `BF.SCANDUMP`, ...) need read access. RedisBloom's key specs carry no
  access flags, so Redis lets a user with only `%R~` or `%W~` on the key run
  every `BF.*` command.
- When a command's arguments do not fit its key specs, for example
  `PFMERGE dest` with no source keys, Redis checks no key at all, or keys
  with no access requirement, and lets the command run. DistCache checks the
  keys the command would lock, with read access (and write access for a
  write command).
- TLS (section 7): `tls-ciphersuites`, `tls-prefer-server-ciphers`,
  `tls-session-cache-size`, `tls-session-cache-timeout` and
  `tls-dh-params-file` have no effect, and PKCS#8-encrypted keys are
  refused. A connection whose TLS handshake fails
  is not counted in `total_connections_received`.
- For a command whose keys depend on its arguments, DistCache also checks
  every key the command locks that the key specs miss: write access for a
  write command, read access otherwise. `GEORADIUS ... STORE a STORE b`
  writes `b`; Redis checks only `a`, DistCache both.

## 10. Release notes: action needed

See [../release-notes.md](../release-notes.md), section "2.0.0". In short: if
you ran with no password and protected mode off, clients now need the
generated password, or you must set `allow-no-auth yes`.
