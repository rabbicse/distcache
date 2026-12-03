# Guide 2 — The web console

DistCache starts a web console next to the Redis port. It is a set of pages
served by the server itself (htmx and the pages are embedded in the binary,
nothing to install) for looking at a running server: live numbers, a browser for
keys and their values, a command box and a Pub/Sub viewer. Every command it
runs goes through the same code path as a command from any client.

It is on by default, on port **7380**, and by default it listens on
`127.0.0.1` only. Start the server and open `http://127.0.0.1:7380`:

```sh
distcache-server --port 6379
# INFO web console at http://127.0.0.1:7380
```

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

Setting a password with `CONFIG SET requirepass` takes effect at once: sessions
that were opened without a password end, and the next request shows the login
page. Login uses the `default` user and the `requirepass` password. Failed
logins are throttled: five failures from one address (one `/64` for IPv6) in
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
# Reachable from other machines, HTTPS with the generated certificate:
distcache-server --requirepass "$PASS" --web-bind 0.0.0.0 --web-tls-hosts cache.example.com

# Your own certificate:
distcache-server --requirepass "$PASS" --web-bind 0.0.0.0 \
  --web-tls-cert /etc/ssl/cache.crt --web-tls-key /etc/ssl/cache.key

# HTTPS even on loopback:
distcache-server --web-tls on

# Plain HTTP on a trusted network, knowingly:
distcache-server --requirepass "$PASS" --web-bind 0.0.0.0 --web-tls off --web-insecure yes
```

`web-tls-cert` and `web-tls-key` go together. With `web-insecure`, pages show a
red "insecure connection" banner and the server repeats a warning every ten
minutes. Cookies carry the `__Host-` prefix over HTTPS.

## 4. Behind a reverse proxy

Terminate TLS at the proxy, let the console listen on loopback with plain HTTP
and tell it which address the proxy connects from:

```sh
distcache-server --requirepass "$PASS" --web-trusted-proxy 127.0.0.1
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
  -p 127.0.0.1:6379:6379 -p 127.0.0.1:7380:7380 -v distcache-data:/data \
  distcache:dev --dir /data --appendonly yes \
  --web-bind 0.0.0.0 --requirepass "$PASS"
```

With `--web-bind 0.0.0.0` and `web-tls auto`, the container serves HTTPS with a
generated certificate, saved in `/data`. See the
[deployment guide](03-deployment.md) for Compose and Kubernetes.

## 6. A tour of the pages

The top bar links Dashboard, Keys, Keyspace, Console and Pub/Sub, and a Logout
button.

### Dashboard (`/`)

![Dashboard with live tiles, sparklines and the shard heat map](../assets/screenshots/dashboard.png)

Live tiles pushed by server-sent events: operations per second, latency,
memory (against `maxmemory` when set), clients, hit rate, evictions, expired
keys, key count and the server's role, each with a five-minute sparkline,
plus a heat map of shard activity.

### Keys (`/keys`)

A key browser. It scans the keyspace in pages of 200 with a "load more" button,
filters by name pattern and by type, and shows type, TTL and memory use per
row. Selecting a key opens a viewer for its type:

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

### Keyspace (`/keyspace`)

![Keyspace overview: keys and memory by type, prefixes and expiry](../assets/screenshots/keyspace.png)

Charts of a sample of keys, not of every key: how many of each type, how much
memory each type uses, and when keys expire. Use it to see what is in a data set
you do not know. Sampling keeps it cheap on a big database.

### Console (`/console`)

![Console with the command box and sample commands for each type](../assets/screenshots/console.png)

A command box. Type a command (a few, such as `SUBSCRIBE`, are refused), with the same quoting as `distcache-cli`, and
see the reply formatted by type. The last 100 commands are kept per browser
session and reachable with the arrow keys. `SUBSCRIBE`, `PSUBSCRIBE` and
`SSUBSCRIBE` are refused with a pointer to the Pub/Sub page, and blocking
commands that wait are refused when their timeout is over 30 seconds or
zero (wait forever), because a long wait would freeze the session. The page lists example commands for each type.

### Pub/Sub (`/pubsub`)

![Pub/Sub page with a live message log and message rate chart](../assets/screenshots/pubsub.png)

Subscribe to channels or patterns and watch messages arrive live, and publish
a message. Notes:

- If more than 8 MiB of messages back up unread, the page's stream is dropped
  and the page shows a "too slow, disconnected" note. A single message larger
  than 8 MiB can therefore not be shown. This is stricter than Redis's
  `client-output-buffer-limit` for pub/sub clients.
- When you subscribe to several channels at once, only the first
  confirmation frame is displayed at subscribe time. Messages from all of
  them still arrive.

## 7. Settings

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
