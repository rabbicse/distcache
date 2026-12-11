# Guide 1 — Trying DistCache by hand

New to DistCache? Start with the [getting-started guide](../getting-started/README.md).

This guide walks you through building DistCache, starting it, and checking each
major feature yourself: data types, expiry, transactions, pub/sub, Lua,
persistence, crash recovery, replication and load. Every step lists the reply
you should see.

Prerequisites: Go 1.27.3 and macOS or Linux. A Redis client is optional (see step 2).

## 1. Build and start the server

```sh
git clone https://github.com/rabbicse/distcache && cd distcache
make build                       # writes bin/distcache-server and bin/distcache-bench
mkdir -p /tmp/dc1
./bin/distcache-server --port 7390 --dir /tmp/dc1
```

Leave this terminal running. Open a second terminal for the rest of the guide.

## 2. Connect a client

DistCache uses the Redis protocol (RESP), so any Redis client works. Pick one:

| Option | Command |
|---|---|
| `redis-cli` from Homebrew | `brew install redis`, then run `redis-cli -p 7390` |
| `redis-cli` from Docker (Linux) | `docker run --rm -it --network host redis:8.4 redis-cli -p 7390` |
| `redis-cli` from Docker Desktop (macOS, Windows) | `docker run --rm -it redis:8.4 redis-cli -h host.docker.internal -p 7390 -a yourpassword`. Here the container is not a local client, so start the server with `--requirepass yourpassword`. |
| No install at all | `nc 127.0.0.1 7390`, then type commands such as `PING` and press Enter |

The examples below are written for `redis-cli`. With `nc` you see raw RESP replies
instead: `+OK` for a status, `$1` followed by `v` for a bulk string, and `:1` for an integer.

```text
> PING
PONG
> INFO server
# Server
redis_version:...
distcache_version:2.0.0
```

## 3. Data types

```text
> SET user:1 alice            → OK
> GET user:1                  → "alice"
> INCR visits                 → (integer) 1
> LPUSH queue a b c           → (integer) 3
> LRANGE queue 0 -1           → 1) "c" 2) "b" 3) "a"
> HSET u:1 name ann age 30    → (integer) 2
> HGETALL u:1                 → name ann age 30
> SADD tags go redis go       → (integer) 2
> ZADD board 10 amy 20 bob    → (integer) 2
> ZRANGE board 0 -1 WITHSCORES→ amy 10 bob 20
> XADD events * type login    → "1731234567890-0"
> PFADD visitors a b c        → (integer) 1
> PFCOUNT visitors            → (integer) 3
> GEOADD city 13.36 38.11 palermo  → (integer) 1
```

## 4. Expiry

```text
> SET session x EX 5          → OK
> TTL session                 → (integer) 5
  ...wait 6 seconds...
> GET session                 → (nil)
```

## 5. Transactions and WATCH

```text
> MULTI                       → OK
> INCR a                      → QUEUED
> INCR a                      → QUEUED
> EXEC                        → 1) (integer) 1 2) (integer) 2
```

To check WATCH, run `WATCH a`, then `MULTI` and `INCR a`. Before you send `EXEC`,
run `SET a 100` from a **second** client. The `EXEC` then replies `(nil)`, which
means the transaction was aborted because the watched key changed.

## 6. Pub/Sub (two clients)

| Client A | Client B |
|---|---|
| `SUBSCRIBE news` | |
| | `PUBLISH news hello` → `(integer) 1` |
| prints `message news hello` | |

### Client-side caching (two clients)

`CLIENT TRACKING` works as in Redis 8.4. A RESP3 client gets an `invalidate`
push when a key it read changes; a RESP2 client names another connection,
subscribed to `__redis__:invalidate`, with `REDIRECT <id>`.

| Client A (`distcache-cli -3`) | Client B |
|---|---|
| `CLIENT TRACKING ON` → `OK` | |
| `GET user:1` | |
| | `SET user:1 alice` → `OK` |
| prints `invalidate` with `user:1` | |

`BCAST` with `PREFIX p` sends every change to keys starting with `p` without
a read first; `OPTIN`/`OPTOUT` with `CLIENT CACHING YES|NO` choose which reads
are remembered; `NOLOOP` skips the client's own writes. `FLUSHALL` and
`FLUSHDB` send a null ("everything"). `CLIENT TRACKINGINFO` shows the mode;
INFO reports `tracking_clients` and `tracking_total_keys`/`_items`/`_prefixes`.
The table holds at most `tracking-table-max-keys` keys (default 1000000, 0
for no limit); past it, random keys are dropped and invalidated.

Commands run in parallel in DistCache, but the order Redis gives is kept.
While a tracking client runs a command, every push for it (invalidations,
`BCAST` messages, flush nulls and Pub/Sub messages) waits until the replies
it has buffered are sent. So an invalidation never arrives before a reply
that carried the old value, and never inside a reply, however large. The
invalidation of a client's own write comes right after that write's reply,
or after the whole `EXEC` or script. Pushes waiting this way count toward
`client-output-buffer-limit`.

Some differences remain, none of which can leave a stale cache:

- A `BCAST` message covers the keys of one command, not of one event-loop
  pass, and holds the keys of all of a client's matching prefixes (Redis
  sends one message per prefix).
- A multi-key write such as `DEL a b` or `LMPOP` may also invalidate keys it
  listed but did not change. Store commands such as `SUNIONSTORE`, `COPY` and
  `SORT ... STORE` invalidate only their destination, as in Redis.
- A blocking read such as `XREAD BLOCK` remembers its keys when it completes,
  not on its first, blocked run.
- When two new prefixes overlap and the first of them is not the first prefix
  given, `CLIENT TRACKING` replies with the error only. Redis 8.4 also sends
  `OK` and turns tracking on.

## 7. Lua scripting

```text
> EVAL "return redis.call('INCRBY', KEYS[1], ARGV[1])" 1 counter 5   → (integer) 5
> FUNCTION LOAD "#!lua name=lib\nredis.register_function('hi', function() return 'hi' end)"
> FCALL hi 0                  → "hi"
```

## 8. Persistence: snapshot

```text
> SET keep me                 → OK
> SAVE                        → OK        (writes /tmp/dc1/dump.dcs)
```

Stop the server with Ctrl-C and start it again with the same command. Then
`GET keep` should return `"me"`.

## 9. Persistence: AOF and crash recovery

```sh
./bin/distcache-server --port 7390 --dir /tmp/dc1 --appendonly yes --appendfsync always
```

```text
> SET durable 1               → OK
```

Kill the server without letting it shut down cleanly:
`kill -9 $(pgrep -f distcache-server)`. Restart it with the same command;
`GET durable` should return `"1"`. With `--appendfsync everysec`, up to about one
second of writes can be lost on a crash. That trade-off is the same as in Redis.

## 10. Replication

```sh
mkdir -p /tmp/dc2
./bin/distcache-server --port 6380 --dir /tmp/dc2     # third terminal
```

```text
redis-cli -p 6380 REPLICAOF 127.0.0.1 7390   → OK
redis-cli -p 7390 SET r 42                   → OK
redis-cli -p 6380 GET r                      → "42"
redis-cli -p 6380 SET r 1                    → (error) READONLY ...
redis-cli -p 7390 INFO replication           → connected_slaves:1
```

## 11. Load test

```sh
./bin/distcache-bench -p 7390 -n 200000 -c 50 -t set,get           # one request at a time
./bin/distcache-bench -p 7390 -n 1000000 -c 50 -P 16 -t set,get    # pipelined
```

Each test prints requests per second and the p50/p95/p99 latency.
`make bench` runs the full matrix and writes a report to `bench/results/`.
If `redis-server` is on your PATH, the report also includes Redis numbers for comparison.

## 12. Automated suites

```sh
make test        # unit and integration tests, with the race detector
make test-e2e    # end-to-end: restart, SIGKILL recovery, replication, go-redis client
make cover       # coverage report (src/internal/server is gated at 80%)
REDIS_SERVER_ADDR=127.0.0.1:6391 go test ./src/internal/server -run Redis84   # compare replies against a real Redis 8.4
```

## Known differences from Redis 8.4

Replies are compared with a real Redis 8.4 in the test suite, so for the
commands DistCache has, differences are few. The ones you are most likely to
meet by hand:

- Commands from Redis's bundled modules other than Bloom filters
  (`JSON.*`, `FT.*`, `TS.*`, `CF.*`, vector sets) reply "unknown command".
- `MIGRATE` works only between DistCache servers: a Redis target refuses
  DistCache's `DUMP` payloads.
- `DEBUG` is refused unless you start the server with
  `--enable-debug-command yes` (the same default as Redis).
- `DUMP` payloads and the snapshot file are DistCache's own format.

The full list is in [redis-compatibility.md](../redis-compatibility.md).
