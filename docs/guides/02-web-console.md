# Guide 2 — The web console

DistCache starts a web console next to the Redis port. It is a set of pages
served by the server itself (htmx and the pages are embedded in the binary,
nothing to install) for looking at and changing a running server: live numbers, a browser and editor for
keys and their values, an operation explorer, a command box, a Pub/Sub viewer and server pages
(slow log, clients, config, replication). Every command it
runs goes through the same code path as a command from any client.

It is on by default, on port **7380**, and by default it listens on
`127.0.0.1` only. Start the server and open `http://127.0.0.1:7380`:

```sh
distcache-server --port 7390
# INFO web console at http://127.0.0.1:7380
```

![DistCache web console demo](../assets/screenshots/demo.gif)

The pages: a live dashboard with a per-shard heat map, the Playground
tutorials, a key browser with a chart for each type and confirm-before-run
editing, a keyspace overview, an operation explorer that shows what a command
does to a sample key, a command console, live pub/sub, server pages (slow
log, clients, config, replication, cluster, monitor), live Settings and a
Docs menu. [Section 6](#6-a-tour-of-the-pages) goes through each.

## 1. Ports and turning it off

| Setting | Default | Meaning |
|---|---|---|
| `web-port` | `7380` | The console's port. `0` turns the console off. |
| `web-bind` | `127.0.0.1` | The address it listens on. |

`web-port` and `port` must differ.

- If you set both explicitly to the same number, the server refuses to start
  and says why.
- If you only move the Redis port onto 7380 (`--port 7380`), the server starts,
  logs a warning and runs without the console. Pick another `web-port` to get
  it back.

Both settings are fixed at startup; `CONFIG SET` cannot change them.

Two servers on one machine would both want 7380. Give the second a different
port, or switch its console off:

```sh
distcache-server --port 6380 --web-port 0
```

If the console cannot start (port in use, a bad certificate), the server logs
`web console disabled: <reason>` and keeps serving Redis clients.

## 2. Who can open it

| `requirepass` | Browser on the same machine | Browser elsewhere |
|---|---|---|
| set | login page, then the console | login page, then the console |
| not set | the console, no login | refused with a 403 page that explains how to set a password |

A request counts as coming from the same machine when all of these hold:

- the TCP peer is a loopback address,
- it carries no `Forwarded` or `X-Forwarded-For` header, and
- its `Host` header is `localhost`, a loopback IP, or a name listed in
  `web-tls-hosts` (this stops a web page on another domain from rebinding its
  name to 127.0.0.1 and acting as a local browser).

There is no switch that serves the console to other machines without a
password. `protected-mode no` does not open it either, which matters for the
Docker image, where protected mode is off.

Requests that another site makes your browser send are refused, with or
without a password. When a page on another site, or on another port of this
machine, links to the console, loads one of its addresses as an image or
script, or posts a form to it, the browser marks the request with
`Sec-Fetch-Site: cross-site` or `same-site`. The console never creates a
session or runs a command for such a request. Following such a link shows a
short page with a link that opens the console; anything else gets an empty
403. Addresses you type, bookmarks and the console's own pages are not
affected. An address that does not exist (404) does not create a session
either. At most 1,024 browser sessions are kept; when the limit is reached,
sessions that were used for a single request go first, so a burst of new
sessions cannot push out one that is in use.

Setting a password with `CONFIG SET requirepass` takes effect at once: sessions
that were opened without a password end, and the next request shows the login
page. Login checks a user name and password against the ACL users, as `AUTH`
does; without a user name it is the `default` user, whose password is
`requirepass`. The console's pages then run with that user's permissions,
and a password change or `ACL DELUSER` ends its sessions (see
[the security guide](05-security.md#4-acl-users)). Failed logins are
throttled: five failures from one address (one `/64` for IPv6) in
five minutes lock that address out for five minutes. Sessions end after 30
minutes idle (`web-session-timeout`) or 12 hours in total.

If you bind to a non-loopback address without a password, the console starts and
logs a warning; remote browsers get the 403 page until you set one.

> **Set `requirepass` whenever anything forwards traffic to the console.** An
> `ssh -L` tunnel, a local nginx or any other process on the same machine
> connects from loopback. If it does not add `X-Forwarded-For` (and is not
> listed in `web-trusted-proxy`), its remote users look like local ones and
> get in without a password.

## 3. TLS

`web-tls` takes three values.

| Mode | Behaviour |
|---|---|
| `auto` (default) | Plain HTTP on a loopback bind, HTTPS on any other bind. |
| `on` | Always HTTPS. |
| `off` | Always plain HTTP. On a non-loopback bind this is refused unless `web-trusted-proxy` or `web-insecure yes` is set. |

HTTPS uses a self-signed certificate that DistCache creates, by default. It is
stored as `web-cert.pem` and `web-key.pem` in `dir`, covers `localhost`, the bind
address, the machine's hostname and everything in `web-tls-hosts`, and is
renewed 30 days before it expires or when the names change. Its fingerprint is
logged at start-up so you can compare it with what the browser shows. The
browser warns about a self-signed certificate; that is expected.

```sh
# PASSFILE is a file with mode 0600 that holds the password.
# Reachable from other machines, HTTPS with the generated certificate:
distcache-server --requirepass-file "$PASSFILE" --web-bind 0.0.0.0 --web-tls-hosts cache.example.com

# Your own certificate:
distcache-server --requirepass-file "$PASSFILE" --web-bind 0.0.0.0 \
  --web-tls-cert /etc/ssl/cache.crt --web-tls-key /etc/ssl/cache.key

# HTTPS even on loopback:
distcache-server --web-tls on

# Plain HTTP on a trusted network, knowingly:
distcache-server --requirepass-file "$PASSFILE" --web-bind 0.0.0.0 --web-tls off --web-insecure yes
```

`web-tls-cert` and `web-tls-key` go together. With `web-insecure`, pages show a
red "insecure connection" banner and the server repeats a warning every ten
minutes. Cookies carry the `__Host-` prefix over HTTPS.

## 4. Behind a reverse proxy

Terminate TLS at the proxy, let the console listen on loopback with plain HTTP
and tell it which address the proxy connects from:

```sh
distcache-server --requirepass-file "$PASSFILE" --web-trusted-proxy 127.0.0.1
```

```nginx
server {
    listen 443 ssl;
    server_name cache.example.com;
    # ssl_certificate ... ;

    location / {
        proxy_pass http://127.0.0.1:7380;
        proxy_set_header Host $http_host;
        proxy_set_header X-Forwarded-For $remote_addr;
        proxy_set_header X-Forwarded-Proto $scheme;

        # the dashboard and Pub/Sub page stream server-sent events
        proxy_http_version 1.1;
        proxy_set_header Connection "";
        proxy_buffering off;
        proxy_read_timeout 1h;
    }
}
```

`web-trusted-proxy` takes IPs or CIDRs. For a request from a trusted peer the
console reads the client address and scheme from `X-Forwarded-For` and
`X-Forwarded-Proto` (for login throttling, and to know the browser is on
HTTPS). Details worth knowing:

- Use a password. Behind a proxy, "same machine" is hard to judge and the
  rules below are strict on purpose.
- Without a password, a proxied request counts as local only if an
  `X-Forwarded-For` hop (the first one that is not itself a trusted proxy)
  is a loopback address, and the `Forwarded` header is absent. Any
  `Forwarded` header from a trusted peer makes the request remote.
- With a loopback proxy, an `X-Forwarded-For` of `127.0.0.1` is treated as
  another trusted hop, so the request counts as remote. `::1` is accepted as
  loopback.
- Without a password, the proxy's host name (`cache.example.com` above) must
  also be in `web-tls-hosts`, or the `Host` check refuses it.

## 5. Docker

The container's console listens on loopback inside the container, which the host
cannot reach. To use it, bind to all container addresses, set a password and
publish the port on the host's loopback only:

```sh
docker run -d --name distcache \
  -p 127.0.0.1:7390:7390 -p 127.0.0.1:7380:7380 -v distcache-data:/data \
  -v "$PASSFILE:/run/secrets/distcache_password:ro" \
  distcache:dev --dir /data --appendonly yes --web-bind 0.0.0.0
```

With `--web-bind 0.0.0.0` and `web-tls auto`, the container serves HTTPS with a
generated certificate, saved in `/data`. See the
[deployment guide](03-deployment.md) for Compose and Kubernetes.

## 6. A tour of the pages

The top bar links Dashboard, Playground, Keys, Keyspace, Explore, Console,
Pub/Sub, Server and Settings, and a Docs menu with Getting started, Connect
your app, Guides and Help, which opens the
[getting-started guide](../getting-started/README.md) on GitHub in a new tab.
A Logout button is shown when a password is set; without one there is no
login to end.

The console page and the other pages use two separate connections to the
server for each browser session. A `MULTI` left open, a `WATCH` or a
blocking command in the console does not affect the key browser, the
keyspace charts, the dashboard's memory control or the Pub/Sub page, and
their commands never end up in your transaction. Both connections use the
database you picked last: a `SELECT` in the console moves the other pages
to that database too. A `SELECT` queued inside `MULTI` has not run, so it
changes nothing until `EXEC` runs it.

### Dashboard (`/`)

![Dashboard with the status strip, headline tiles and the shard activity map under load](../assets/screenshots/dashboard.png)

A dense live view, refreshed once a second by server-sent events. From the
top:

- **Status strip.** The server's role (and, on a replica, whether the link to
  its master is up), the number of connected replicas, whether the AOF is on
  (and rewriting), how long ago the last save was (flagged when the last
  background save failed or one is running) and the writes since that save.
  Replication links to the Replication tab.
- **Window.** 1m, 5m (the default) or 15m: the span of every chart. The
  choice is in the address (`/?w=15m`), so it can be bookmarked.
- **Key figures.** Four large cards: operations per second (with the reads
  and writes of the last second as a split bar, and the window's peak), mean
  latency per command over the last second (with the window's peak), memory
  (with a gauge against `maxmemory` when one is set; it turns amber at 90%)
  and hit rate since start (with a gauge, or a dash before the first read).
- **Stats strip.** Clients (and how many are blocked), keys, CPU (percent of
  all cores, with a meter, and how many cores' worth is busy) and network
  in/out per second.
- **Throughput and shard activity.** The throughput chart (reads and other
  commands vs writes) runs wide, beside the shard heat map: one cell per
  shard, brighter the more keyed commands it served in the last second; an
  amber outline marks a shard that waited on its lock. A line counts the
  shards that were busy, and a table lists the busiest. This is where
  DistCache's multi-threading shows: under load most cells light up at once.
- **Charts.** Latency, CPU (user and system time), memory used (with a
  `maxmemory` line when the limit is close enough to show), network in and
  out, clients (connected and blocked), key lookups (hits and misses), keys,
  and expired vs evicted keys per second. Each shows its newest values above
  the plot; hover a chart, or focus it and use the arrow keys, to read earlier
  values. On the 15-minute window each point is the highest value of 6
  seconds.
- **Memory limit** (and, in cluster mode, the cluster tile) below.

Everything comes from counters the server already keeps (the ones `INFO`
reports), read once a second by the console's sampler, so an open dashboard
adds nothing to the command path. The history (15 minutes) lives in the
console process and starts empty when the server starts. CPU time is shown
on Linux and macOS; on other systems the CPU tile and chart say it is not
reported.

On your first visit a one-line welcome strip above the dashboard points to
the Playground, the Vector search tutorial, the Console, the key browser and
the getting-started guide. "Hide" hides it for good in that browser (the
choice is kept in the browser's `localStorage`, not on the server). The Keys,
Console and Explore pages each open with a line on what to do there.

### Playground (`/playground`)

Guided tutorials for people new to DistCache. Each tutorial is a handful of
steps; a step is one sentence of explanation, the exact commands, a **Run**
button and, once it has run, the replies (formatted as in the Console) and a
line on what happened. The tutorials are:

| Tutorial | What it shows |
|---|---|
| First steps | `SET`, `GET`, `EXPIRE`, `TTL`, `INCR` |
| Caching with expiry | cache miss, fill with `SET ... EX`, cache hit |
| Counters and rate limiting | `INCRBY`, `DECR`, a fixed-window limiter with `INCR` and `EXPIRE ... NX` |
| Hashes for objects | `HSET`, `HGET`, `HINCRBY`, `HGETALL` |
| Lists as a job queue | `LPUSH`, `RPOP`, `LMOVE` to a processing list, `BRPOP` with a 1-second wait, and the emptied queue key disappearing |
| Sets and tags | `SADD`, `SISMEMBER`, `SINTER`, `SUNION` |
| Sorted-set leaderboard | `ZADD`, `ZINCRBY`, `ZRANGE ... REV`, `ZREVRANK` |
| Streams with a consumer group | `XADD`, `XGROUP CREATE`, `XREADGROUP` by two workers, `XACK`, `XPENDING` |
| Pub/Sub | `PUBLISH` with nobody listening, then a second client subscribes and receives the message |
| Transactions | `MULTI`/`EXEC`, and `WATCH` with and without another client's change |
| Lua script | an `EVAL` that takes stock only when some is left |
| Geo search | `GEOADD`, `GEODIST`, `GEOSEARCH ... BYRADIUS` |
| Bloom filter and friends | `BF.ADD`, `BF.EXISTS`, `PFADD`, `PFCOUNT` |
| Vector search | `VADD` of four small vectors, `VSIM` by vector and by element |

Steps build on each other, so run them in order; running a later step first
simply shows what the keys hold at that moment. **Run all steps** deletes
the tutorial's keys and then runs every step from the top. **Reset** deletes
the tutorial's keys and clears the replies. Each command has an **Open in
Console** link that types it into the Console's command box (not run), so
you can change it and try your own version. The listening line of the
Pub/Sub tutorial links to the Pub/Sub page instead.

**Only the tutorial's own commands run.** The page sends a tutorial name and
a step number, nothing else; the commands come from the server's built-in
list, and there is no free-form input on this page.

**Where the keys live.** Every key and channel a tutorial uses is named
`pg:<tag>:<tutorial>:<name>`, where `<tag>` is the same per-session tag the
explorer uses. Before a step runs, each of its commands is checked: every
key argument (from the server's command table), the channel of `PUBLISH`
and `SUBSCRIBE`, and `SORT` patterns must start with the tutorial's prefix;
commands without keys are limited to a short list (`MULTI`, `EXEC`,
`DISCARD`, `UNWATCH`, `PUBLISH`, `PING`); blocking waits must be between 0
and 1 second; and the Console's deny list applies. If anything fails the
check, nothing runs. Reset therefore removes one tutorial's keys and never
another tutorial's, the explorer's or yours.

**Clean-up.** A playground key with no expiry of its own gets a one-hour
expiry after each run (`PEXPIRE ... NX`, so a step's own `EXPIRE` is kept).
When the browser session ends, its playground keys are deleted, as the
explorer's are.

**Permissions.** Steps run as the user you logged in as, with that user's
ACL rules. A step the user may not run stops with a message naming the user
and the server's `NOPERM` reply; Run all stops at that step. On a read-only
replica the page refuses to run ("This server is a read-only replica, so the
playground cannot write here."). The buttons send the session's CSRF token
like every other form, and each run is logged as a `web playground` line
with the user, client address, tutorial and step, never the arguments.

### Keys (`/keys`)

A key browser. It scans the keyspace page by page with a "load more" button,
filters by name pattern and by type, and shows type, TTL and memory use per
row. One page is one `SCAN` call. DistCache's `SCAN` treats the `COUNT` hint
(200 here) as a minimum and returns whole shards, so on a big database one
page can hold thousands of keys. Selecting a key opens a viewer for its type:

- **string:** as text, JSON or hex (values over 64 KiB are cut off);
- **list:** elements by index, with a strip showing where the page sits in the list;
- **hash:** fields and values, with a bar per row for value length;
- **set:** members, with the count and a random sample;
- **sorted set:** a table and a bar chart of the page, longest bar for the
  highest score;
- **stream:** a timeline of entry times, the entries, and consumer groups
  with their pending counts;
- **geo and HyperLogLog:** a map of the points, and a card with the
  estimated cardinality.

![Sorted set viewer: bars for each member's score and a table](../assets/screenshots/zset.png)

![Stream viewer: timeline of entry times and the entries](../assets/screenshots/stream.png)

![Geo key viewer: members by score and a map of the points](../assets/screenshots/geo.png)

Collections show 100 elements per page. A collection of more than 10,000
elements shows a sample of 100 elements instead of paging. Binary values are
shown as hex. Key names in the page address are base64url, so any byte string
is a valid link.

Geo detection is a guess: a geo key is just a sorted set. A sorted set
whose scores look like geohashes can show a Map tab that makes no sense, and
sets that use microsecond timestamps as scores are a known false positive.
The table view is always there.

### Editing keys

![Hash row in edit mode, with the confirm panel showing the command it will run](../assets/screenshots/edit.png)

Keys can be changed from the key pages. Nothing runs when you press Save: the
page first shows a confirm panel listing the exact commands and the database
they run in ("in db 3"), and only Confirm runs them.

**Which database.** A key page remembers the database it was opened in, and
every form on it carries that database. If you switch to another database
(with the selector, or `SELECT` in the console, in this tab or another)
before pressing Save, Save refuses with "changed since you opened it,
reload"; reload the page to edit the key in the database now selected. A
change you already saved runs in the database it was saved for, even if you
switch before pressing Confirm.

**Rows.** Each row has an Edit button. The row's form is loaded from the
server when you click, so the page never carries the values themselves. For
an element, Delete is in that form. Strings are editable in place up to 64 KB.
A value that a browser form cannot carry unchanged (not valid UTF-8, control
bytes, a carriage return) or that is over 64 KB shows Open in console
instead, plus Delete where the type allows it.

**Confirm.** Confirm runs the commands as a guarded transaction: `WATCH` the
key, read it again, compare it with what you opened, then `MULTI`/`EXEC`. If
the key changed in the meantime nothing is written, and the page says
"changed since you opened it, reload". A confirm id works once, only in the
browser session that created it, and expires after 5 minutes. When an
element or key change is a single command, the panel also offers Open in
console, which puts the command in the Console's box without running it; a
flush and Edit as text do not offer it. Removing the last
element of a collection deletes the key, and the panel says so. A conflict
offers Reload (the key page again) and Cancel. If Confirm fails part way, for
example because the server went away, the page says "The change may or may
not have been applied — reload the key."; check the key before trying again.

**Edit as text.** A string, hash, list, set or sorted set key of up to 1,000
elements and 64 KB can be edited as one block of text; the confirm panel shows
a diff. It checks the limits again on Confirm. The button is shown for
these five types, but clicking it is refused for hashes with field expiries
(rewriting them would drop the expiries) and for geo sets (edit the places on
the map rows), each with a message, and for values that are not valid UTF-8,
which get an Open in console link instead. The key's
exact expiry is kept, and an expiry that changed since you opened the editor
counts as a conflict.

**Finding and adding.** Hashes, sets and sorted sets have a Find by name box
that works at any size, including collections too big to page. New key (on the
Keys page) creates a key of type string, hash, list, set, sorted set, stream or
HyperLogLog with a first element and an optional
expiry. Adding a hash field, set member, sorted-set member or place to a key
that was deleted after you opened its page creates the key again, with just
that element, as the same command would in Redis (a list push, stream entry
or HyperLogLog element is refused as a conflict instead). Every key page has Expiry (seconds from now, or a Unix time, not both;
a time already past deletes the key, and the confirm panel warns about it),
remove the expiry, Rename and Delete. Rename uses `RENAMENX` unless you tick
"Replace an existing key"; when the name is taken it says "a key with that
name already exists". A hash field's form can also rename the field and set
or remove the field's own expiry (empty or 0 removes it). Sorted-set scores
and member names and geo positions can be edited, stream entries can be added
or deleted, and HyperLogLog elements can be added. Renaming a hash field or a
sorted-set member never overwrites another one: if the new name exists, Save
says "a field with that name already exists" (or "a member …"), and if it
appears before Confirm, Confirm reports a conflict.

**Flush.** The Keyspace page has FLUSHDB and FLUSHALL, in the Danger zone at the bottom of the page. FLUSHDB needs `db<N>`
typed (for example `db3`), FLUSHALL needs `all`; the confirm panel follows
and says how many keys go. A database number the server does not have is
refused at Save.

**Audit log.** Each Confirm that ran its plan, whether the change applied or the server
refused it, writes one line, message `web edit`, with the
attributes `user`, `ip`, `kind`, `cmds` (the command names) and `keys` (a
count). Key names, values and arguments are never logged. A conflict or an expired confirm id changes nothing and is not
logged.

**Who can edit.** Everyone who can log in to the console. Editing follows the
same access rules as the other pages, see
[Who can open it](#2-who-can-open-it).

### Server pages (`/server`)

![Slow log page listing the slowest commands with duration and client](../assets/screenshots/server-slowlog.png)

The Server item in the top bar opens six tabs: Slow log, Clients, Config,
Replication, Cluster and Monitor. `/server` goes to the first one. The Slow
log, Clients, Replication and Cluster tabs refresh every 2 seconds over
server-sent events, so you do not need to reload them. Config is read when you open it and when you search.

**Slow log.** The entries from `SLOWLOG GET 128`, newest first: id, time,
duration, the command, the client address and the client name. Above the table
it shows the current `slowlog-log-slower-than` and `slowlog-max-len`, each a
link to that setting on the Config tab. Reset runs `SLOWLOG RESET`.

![Clients page with a filter box, sortable columns and a Kill button on each row](../assets/screenshots/server-clients.png)

**Clients.** The network clients from `CLIENT LIST`: id, address, name,
database, age, idle time, last command, flags and memory. Click a column
header to sort by it; the Filter box matches id, address, name, command and
flags. Kill, at the end of a row, runs `CLIENT KILL ID` for that client. Its
confirm panel says that the connection closes and that most client libraries
reconnect. If the client is already gone, the page says "ERR No such client".
Below the table, Console sessions lists the browser sessions logged in to
the console itself.

![Config page: a password setting shows (not set) and its input starts empty](../assets/screenshots/server-config.png)

**Config.** Every setting from `CONFIG GET *`, grouped by the start of its
name, with a search box for names and values. A setting that `CONFIG SET` can
change has an input and a Save button. Save opens the confirm panel with
`CONFIG SET name value` and, under it, the value now in effect ("Now: ...").
A setting that cannot be changed shows its value and the reason: "set at
startup only", or "read-only in the console; set it in the config file". "Save to the config file" runs
`CONFIG REWRITE`, which writes the running settings into the config file the
server was started with; the confirm panel says so.

Secrets are never sent to the page. `requirepass` and `masterauth` show
"(set)" or "(not set)" and their input is empty, with that text as its
placeholder. The search matches the shown text, not the password. A new
password you type is not echoed either: the confirm panel shows
`CONFIG SET requirepass (hidden)`, and Confirm sets the value you typed.
The console refuses an empty password, because removing one from a remote
browser would lock that browser out; to remove a password, run
`CONFIG SET requirepass ""` from distcache-cli.

**Replication.** The role, read from `INFO replication`. A master shows its
replicas with address, state, offset and lag, and its replication offset. A
replica shows its master, the link status and its offset. Both show the
backlog: size, first byte offset and bytes held. This tab has no actions.

**Cluster.** The state of [cluster mode](07-cluster.md), read with
`CLUSTER INFO`, `CLUSTER NODES` and `CLUSTER SHARDS`. With cluster mode off
the tab says so and explains how to turn it on (`cluster-enabled yes`, at
startup). With it on it shows:

- a summary: `cluster_state`, slots assigned (and the share of the 16384),
  ok, pfail and fail, known nodes with the count of primaries and replicas,
  the current epoch, and this node's ID, address and role;
- a slot coverage bar, one segment per run of slots, coloured by the shard
  that serves it, with unassigned slots in grey, slots served by a failing
  primary in red, and a yellow mark over each slot this node is migrating or
  importing. The legend under it lists each shard's primary and slot count,
  and the unassigned ranges; the migrating and importing slots are also
  listed in words;
- the nodes, grouped by shard (a primary, then its replicas): node ID,
  address, role, flags (`myself`, `fail?`, `fail`, `handshake`, `noaddr`,
  `nofailover`), link state, slot count and ranges, replication offset, and
  how long ago the last ping was sent and the last pong received.

Under it, **Key to slot** takes a key and shows its hash slot, from
`CLUSTER KEYSLOT` (CRC16 of the key modulo 16384, or of its `{hash tag}`
when it has one), and the shard and primary that serve that slot. The tab
has no actions: failover, reset and forget stay in `distcache-cli`. A user
whose ACL does not allow `CLUSTER INFO` and `CLUSTER NODES` gets a message
saying so instead of the data.

In cluster mode the Dashboard also shows a cluster tile: the state, the
number of primaries and replicas, and the share of slots assigned, with a
link to this tab. It refreshes every 5 seconds.

![Monitor page running, with command lines whose values are shown as an ellipsis](../assets/screenshots/server-monitor.png)

**Monitor.** A live view of the commands the server runs, built on `MONITOR`.
It is off until you press Start. Before that you can set a command filter
(for example `SET`), a key pattern (for example `user:*`) and a run limit of
1, 2 or 5 minutes. A banner on the tab, and again above a running Monitor,
warns that MONITOR costs server throughput while it runs.

Each line shows the time, the database, the client address, and the command
with its keys. Values are hidden and show as `…`. Show values reveals them for
that run and writes a `web monitor` audit line with `action=reveal`. At most
50 lines a second reach the browser; the rest are counted and shown as "N
lines skipped". Pause holds new lines aside and shows "paused, N held";
Resume adds them back. Stop closes the stream. The page keeps the newest 500
lines.

A run also stops at its time limit, when you close or leave the page, and when
your browser session ends. The page says "Monitor stopped: <reason>" only for
the time limit, the session end and "too far behind" (the console fell more
than its buffer behind a very busy server). Stop shows "Monitor stopped." and
a dropped stream shows "Monitor connection ended.". The count of MONITOR
clients on the tab refreshes every second while a run is live. Commands from
in-process clients, such as console edits, show the address `console`. Each browser session can run one Monitor at a time. A second Start,
from another tab, is refused until the first one stops.

The console's own reads (the dashboard, key browser, and the Server pages
polling the server) are left out. Commands you run from the console do show:
key edits, flushes, Pub/Sub publishes and anything typed on the Console page.
As in Redis, `MONITOR` redacts the passwords of `AUTH` and `HELLO ... AUTH`,
and `CONFIG` commands never appear.

The audit log gets up to three `web monitor` lines per run, each with `user` and
`ip`: `action=start`, `action=reveal` if you used Show values, and
`action=stop` with a `reason` (such as "time limit reached", "page closed",
"session ended" or "too far behind"). A Start whose stream never connects logs
only `start`. The filter and the commands seen are never logged.

*Measured cost.* While a `MONITOR` client is attached, the server writes every
command to it, and the console's Monitor uses the same server `MONITOR` feed,
so it costs about the same; the console's Monitor was not measured separately. Measured on 2026-12-04 on an Intel Core
i7-4790 (4 cores, 8 threads), Linux, with the server on cores 0-3 and
`distcache-bench -c 50 -n 2000000 -t set,get` on cores 4-7: three runs without
a monitor, then three with `distcache-cli MONITOR > /dev/null` running. Median
SET fell from 196,313 to 113,720 requests per second (-42.1%) and median GET
from 196,824 to 114,726 (-41.7%). Use short runs and a filter on a busy
server.

**Confirm.** Slow log Reset, Clients Kill, Config Save and Save to the config
file all work like key edits: the button opens a confirm panel with the exact
command, and only Confirm runs it. A confirm id works once, in the browser
session that created it, and expires after 5 minutes. After Confirm the page
shows the result and reloads the tab.

**Audit log.** Each confirmed action writes one `web edit` line, as key edits
do, with `user`, `ip`, `kind` and `cmds` (the command name, such as
`CONFIG`). The line never holds arguments or values: not the client id, not a
setting's name or new value.

**Passwords in SLOWLOG and MONITOR.** As in Redis, the server keeps passwords
out of these. In `SLOWLOG GET` and `MONITOR`, the arguments of `AUTH` and of
`HELLO ... AUTH` appear as `(redacted)`, and so does the value of
`CONFIG SET requirepass` and `CONFIG SET masterauth`. `CONFIG` commands do not
appear in `MONITOR` at all. This holds for every client, not only the console.

### Settings (`/settings`)

![Settings page: cards of settings with their live values and controls](../assets/screenshots/settings.png)

The settings an operator changes most, one card per topic, so you can change
the running server without remembering names. Server › Config still lists
every setting; this page is the short, guided version of it.

| Card | Settings |
|---|---|
| Memory and eviction | `maxmemory`, `maxmemory-policy`, `maxmemory-samples`, `lazyfree-*` |
| Persistence | `appendonly`, `appendfsync`, `save`, `rdbcompression`, `auto-aof-rewrite-*` |
| Value compression | `value-compression-*`, on builds that have value compression |
| Slow log and latency | `slowlog-log-slower-than`, `slowlog-max-len`, `latency-monitor-threshold` |
| Clients and limits | `maxclients`, `timeout`, `tcp-keepalive`, `client-output-buffer-limit` |
| Security | `protected-mode` (read-only here), a change-password form, links to `ACL LIST` and the security guide |
| Replication | `replica-read-only`, `min-replicas-*`, `repl-backlog-size`, `repl-backlog-ttl` |
| Cluster | `cluster-node-timeout` and the other `cluster-*` settings; only in cluster mode |
| Performance | `shards`, `hz`, and the threading and batching switches the build has |

The page asks the server's own parameter table which settings exist, whether
`CONFIG SET` may change them, and what kind of value they take. A setting
this build does not have is not shown, and a card with none is left out.

**Rows.** Each row has the name, one line on what it does, the live value
("Now") and a control: a switch for yes/no settings, a list for choices such
as the eviction policy or `appendfsync`, a number and unit for sizes (the
value is shown as, say, `2gb (2147483648 bytes)`, and you may also type `2gb`
directly), a number field with the setting's bounds, or a text field. A
setting that is fixed at startup shows "restart needed"; a protected one
(`dir`, `dbfilename`) or `protected-mode` shows "read-only" with where to
change it instead. Settings that DistCache accepts only for redis.conf
compatibility (they store a value and have no effect, such as most
`lazyfree-*`, `auto-aof-rewrite-*` and `latency-monitor-threshold`) are left
out; a line at the bottom says how many, and Server › Config still lists
them.

**Applying.** Apply opens the same confirm panel as Server › Config, inside the
card, with the exact `CONFIG SET name value` and the value now in effect.
Confirm runs it. On success the card is read again from the server and says
what changed; a refusal shows the server's error in the card. Cancel puts the
card's controls back to the live values. When the server was started with a
config file, "Save to config file" (at the top, and under a change you just
made) runs `CONFIG REWRITE` through the same confirm step, so the change
survives a restart. Without a config file the page says the changes last
until the server restarts.

**Password.** The Security card never shows the password, only "(set)" or
"(not set)". To change it, type the new one twice; the confirm panel shows
`CONFIG SET requirepass (hidden)`. An empty password is refused, as on the
Config tab. After the change, clients and this console sign in with the new
password.

**ACL.** The page runs as the user you signed in as. A user that may read
settings (`CONFIG GET`) but not change them (`CONFIG SET`) sees every value
with "read-only" and no forms; the server refuses a change from such a user
in any case. A user without `CONFIG GET` gets a message instead of the
cards.

### Keyspace (`/keyspace`)

![Keyspace overview: keys and memory by type, prefixes and expiry](../assets/screenshots/keyspace.png)

Charts of a sample of keys, not of every key: how many of each type, how much
memory each type uses, and when keys expire. Use it to see what is in a data set
you do not know. Sampling keeps it cheap on a big database.

The database selector switches every page to another database. The console
follows too, unless a transaction is open in it or a command is still
running there; then it stays on its database and the page says so (run
`SELECT` in the console to follow).

### Explore (`/explore`)

![Explore: ZINCRBY on a sorted set, with the key before and after the run](../assets/screenshots/explore.png)

A catalogue of the commands, grouped by family, with a filter box. Pick one
to see what it does; before you pick, the page shows how a run works, a few
commands to start with and every family at a glance. The catalogue covers every command the server lists in
`COMMAND LIST`. Each command's
panel has a summary, a syntax line and one to three examples, and each
panel has an address of its own (`/explore/op?name=ZINCRBY`) you can link
to. There are two kinds of entry.

**Demos** cover commands that work on data: strings, bitmaps, hashes, lists,
sets, sorted sets, streams, geo, HyperLogLog, generic key commands,
transactions and scripts that use keys. A demo shows its setup commands,
then the steps. The last step is a text box you can edit, so you can try
other arguments. Run builds the example's small sample data, shows the
affected keys before, runs the steps, and shows the keys after, with the
change marked: a one-line summary (for example `bob: 250 → 350, rank 2 →
1`), the added, removed and changed elements, and the reply next to it. A
demo that deliberately changes nothing (such as `ZADD NX` on an existing
member) says so.

You can change the arguments of the last step, not the command: replacing
it with another command is refused. A blocking command needs a timeout
above 0 and at most one second. A step that calls a script (`EVAL`,
`EVALSHA`, `FCALL` and their read-only forms) is locked: its box is read
only, because the explorer cannot tell which keys a script touches. Edit
scripts in the Console instead. Some steps run on a second, temporary
connection, which is how a `WATCH` demo shows another client writing the
key; the page marks them "(second client)".

**Reference cards** cover server, connection, cluster, pub/sub and admin
commands, where before and after means little: a summary, the syntax and
examples. Read-only examples (`INFO`, `TIME`, `PING`, `CONFIG GET`,
`CLIENT LIST`, `SLOWLOG GET`, `MEMORY STATS`, `PUBSUB CHANNELS` and the
like, plus `PUBLISH` and `SPUBLISH`) have a Run button that shows the reply in place.
Commands that change server state (`FLUSHALL`, `CONFIG SET`, `SAVE`,
`SHUTDOWN`, `REPLICAOF`, `ACL` changes and so on) are never run here: each
example line has an Open in Console link that puts it in the Console's
command box, typed but not run. The subscribe commands point to the Pub/Sub
page.

**Where the keys live.** A demo only works on keys named
`ex:<tag>:<name>`, where `<tag>` is four random hex characters chosen for
your browser session, so two people exploring the same server do not meet.
Before a run, the explorer asks the server which keys the step touches
(`COMMAND GETKEYS`); if any is outside your namespace the run is refused
and nothing executes. Commands with no keys are allowed. Commands that read
the keyspace without naming a key (`KEYS`, `SCAN`, `RANDOMKEY`) have no key
for that check to test, so an edited step can list other key names, as the
Console can. Their demos match only `ex:<tag>:*`. `SORT` is stricter: its
`BY` and `GET` patterns read other keys, so each must start with your
`ex:<tag>:` prefix (or be `#` for `GET`, or a `BY` pattern with no `*`,
which reads nothing). The guard is about never changing or reading the
values of data that is not the explorer's.

**Clean-up.** After each run every explorer key your session has used gets
a 15-minute expiry (`PEXPIRE`), set after the after-view is taken so TTL
demos such as `PERSIST` and `EXPIRE` show their real effect. The Reset
explorer keys button deletes all of them at once. When your browser session
ends (logout, timeout or eviction), the explorer deletes its keys on a
best-effort basis, and a run that was already under way when the session
ended is refused. The session remembers the keys it touched, so none of this
scans the keyspace.

**Things a demo leaves behind.** Reset does not undo everything. The
`FCALL` and `FCALL_RO` demos load the function library
`distcache_explorer` (functions `ex_bump` and `ex_peek`) the first time and
leave it loaded; later runs reuse it. The explorer never replaces a library:
if a library with that name holds other code, the run is refused until you
delete it in the Console. The `EVALSHA` and `EVALSHA_RO` demos add their
script to the script cache (`SCRIPT LOAD`), and `PUBLISH` and `SPUBLISH`
examples send on the channel `explorer:demo`.

**Audit log.** Each explorer run is logged like a Console command, as a
`web explore` line with the user, client address, operation, example number
and whether the last step was edited. Arguments are never logged.

**Writes are real writes.** Demos run through the normal command path on
your session's selected database, so they reach the append-only file, the
replication stream and replicas, and show up in `INFO` and keyspace
notifications like any other write. On a read-only replica demos are
refused with a message ("This server is a read-only replica; the explorer
cannot change data here."); reference cards still work. The sample keys
are tiny and the snapshot of a key is capped at 200 elements and 64 KiB.

### Console (`/console`)

![Console with the command box and sample commands for each type](../assets/screenshots/console.png)

A command box. Type a command with the same quoting as `distcache-cli` and see
the reply formatted by type. The last 100 commands are kept per browser
session and reachable with the arrow keys. The page lists example commands
for each type: click one to put it in the command box, or its run button (or
Shift+click) to run it at once. Load sample data adds one `sample:` key of
every type for the examples to work on.

A few commands are refused. `SUBSCRIBE`, `PSUBSCRIBE` and `SSUBSCRIBE` get a
pointer to the Pub/Sub page; commands that would take over the console's
connection, such as `MONITOR`, `RESET` or `HELLO`, are refused outright; and
blocking commands are refused when their timeout is zero (wait forever) or
over 30 seconds, because the console waits for the reply. A shorter wait
holds up only the console, not the other pages.

### Pub/Sub (`/pubsub`)

![Pub/Sub page with a live message log and message rate chart](../assets/screenshots/pubsub.png)

Subscribe to channels or patterns and watch messages arrive live, and publish
a message. The Active channels box lists channels with subscribers and
refreshes every five seconds; that refresh does not count as activity, so an
idle Pub/Sub tab does not keep your session alive. Notes:

- If more than 8 MiB of messages back up unread, the page's stream is dropped
  and the page shows "Stopped: messages arrived faster than this page could
  show them. Subscribe again to resume." A single message larger than 8 MiB
  can therefore not be shown. This is stricter than Redis's
  `client-output-buffer-limit` for pub/sub clients.
- When the stream starts, the page subscribes to the channels first and to
  the patterns second. A message published while that is still in progress
  can be missed; messages published after the page shows the live log
  arrive.

### Docs (`/docs/start`, `/docs`)

**Getting started** (`/docs/start`) is six numbered steps: run DistCache
(Docker or the binary, with the password from `DISTCACHE_PASSWORD`), open the
console and log in, connect from your app (links into Connect), first
commands, a tour of the console, and what to set before production. Every
code block has a Copy button and carries this server's address and port; the
password is never shown.

**Guides** (`/docs`) are short pages on persistence and memory, security,
cluster mode, compression, vector search and the CLI, condensed from the
guides in this folder, each with a link to the full one.

### Connect (`/connect`)

Copy-paste code that connects your application to this server. Pick a
language on the left: Go, Java, Kotlin, Python, Node.js, PHP, Ruby, Rust and
C#, the frameworks Spring Boot, Laravel, Rails and ASP.NET Core, or the
distcache-cli/redis-cli and Docker lines. The page remembers your choice in
the browser, and `/connect?lang=python` links straight to one language.

Each language shows, in order, the install command, a short program that
connects and runs `SET` with an expiry and `GET`, the framework configuration
where there is one (`application.properties`, `.env`, `config/application.rb`,
`appsettings.json`), a cluster variant and a link to the full runnable project
in [examples/](../../examples/README.md). Every block has a Copy button. Over
plain HTTP from another machine the browser does not allow clipboard access,
so the button selects the code for you to copy with Ctrl+C (Cmd+C on a Mac).

The snippets are filled in for this server:

- **Host:** the address in your browser's address bar, without the console
  port. When the server is bound to one specific address (`bind 10.0.0.5`),
  that address. A Host header that is not a plain host name or IP address is
  ignored and `127.0.0.1` is used.
- **Port:** the server's client port (`port`, default 7390), not the console
  port.
- **User:** when you logged in to the console as an ACL user, that user's
  name. The default user is not named.
- **Password:** never shown. Every snippet reads it from the
  `DISTCACHE_PASSWORD` environment variable, and the page reminds you to set
  it. On a server without a password the snippets send none.

The snippets use the same client libraries and versions as the example
projects (go-redis v9, Jedis 5, Lettuce 7.9, redis-py 5, ioredis 5, Predis 3,
redis-rb 6, redis-rs 1, StackExchange.Redis). The cluster variant is folded
under "If you run a cluster" and opens by itself when the server runs with
`cluster-enabled yes`; StackExchange.Redis needs no separate cluster code.

## 7. Settings

These are the console's own settings, set in the config file or on the
command line. For the server's settings, see the Settings page above.

| Setting | Default | Meaning |
|---|---|---|
| `web-port` | `7380` | Console port; `0` turns it off |
| `web-bind` | `127.0.0.1` | Listen address |
| `web-tls` | `auto` | `auto`, `on` or `off` |
| `web-tls-cert`, `web-tls-key` | unset | Your certificate and key (set both) |
| `web-tls-hosts` | unset | Extra names for the generated certificate and the `Host` check |
| `web-trusted-proxy` | unset | Proxy IPs or CIDRs whose forwarding headers are trusted |
| `web-insecure` | `no` | Allow plain HTTP on a non-loopback bind |
| `web-session-timeout` | `30m` | Idle session lifetime (at least `1m`) |

All are read at start-up. `deploy/distcache.conf` shows `web-port` and `web-bind`.
