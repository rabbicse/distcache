# Getting started with Python

This page connects a Python program to DistCache with
[redis-py](https://github.com/redis/redis-py) and walks through the basic data
types. Read the [main getting-started page](README.md) first if you have no
server running yet.

## 1. Prerequisites

- Python 3.9 or newer (`python3 --version`).
- A running DistCache server on port 7390 ([start it](README.md#2-start-the-server)).
- The server password, if it has one ([passwords](README.md#5-passwords)).

## 2. Install the client library

Use a virtual environment so the library stays inside your project:

```sh
mkdir distcache-python && cd distcache-python
python3 -m venv .venv
.venv/bin/pip install redis==5.2.1
```

On Windows the second command's path is `.venv\Scripts\pip`. `5.2.1` is the
version in `examples/python/requirements.txt`.

## 3. Connect

Three settings: the host, the port (7390) and the password. Read them from
environment variables so no password is written in code.

```python
r = redis.Redis(
    host="localhost",
    port=7390,
    password=os.environ.get("DISTCACHE_PASSWORD"),  # None means no password
    decode_responses=True,  # return str instead of bytes
)
```

`DISTCACHE_ADDR` (default `localhost:7390`) and `DISTCACHE_PASSWORD` are the
names used by all the example projects.

## 4. The program

Save this as `main.py`:

```python
import os

import redis

host, _, port = os.environ.get("DISTCACHE_ADDR", "localhost:7390").partition(":")
r = redis.Redis(
    host=host,
    port=int(port or 7390),
    password=os.environ.get("DISTCACHE_PASSWORD"),
    decode_responses=True,
)

print("ping:", "PONG" if r.ping() else "no reply")

# Start clean so the program can run again.
r.delete("gs:greeting", "gs:visits", "gs:user", "gs:jobs", "gs:scores", "gs:docs")

# 1. A string that expires after 30 seconds.
r.set("gs:greeting", "hello", ex=30)
print(f"greeting: {r.get('gs:greeting')} (expiry set: {r.ttl('gs:greeting') > 0})")

# 2. A counter.
for _ in range(3):
    visits = r.incr("gs:visits")
print("visits:", visits)

# 3. A hash.
r.hset("gs:user", mapping={"name": "ann", "age": "30"})
print(f"user: name={r.hget('gs:user', 'name')} age={r.hget('gs:user', 'age')}")

# 4. A list used as a queue: push at the end, pop from the front.
r.rpush("gs:jobs", "resize-image", "send-email", "build-report")
while (job := r.lpop("gs:jobs")) is not None:
    print("job:", job)

# 5. A sorted set as a leaderboard.
r.zadd("gs:scores", {"amy": 120, "bob": 95, "cai": 150})
for rank, (member, score) in enumerate(r.zrevrange("gs:scores", 0, 2, withscores=True), start=1):
    print(f"{rank}. {member} {int(score)}")

# 6. Pub/sub: subscribe, then publish.
ps = r.pubsub(ignore_subscribe_messages=True)
ps.subscribe("gs:news")
ps.get_message(timeout=1)  # waits for the subscribe confirmation
r.publish("gs:news", "hello subscribers")
msg = None
while msg is None:
    msg = ps.get_message(timeout=2)
    if msg is None:
        raise SystemExit("no message received")
print("received:", msg["data"])
ps.close()

# 7. Vector search. redis-py 5.2 has no vector-set methods, so send the
# commands directly with execute_command.
docs = {
    "reset-password": [0.9, 0.1, 0.0],
    "shipping-times": [0.1, 0.9, 0.2],
    "forgot-login": [0.8, 0.3, 0.1],
}
for name, vec in docs.items():
    r.execute_command("VADD", "gs:docs", "VALUES", 3, *vec, name)
near = r.execute_command("VSIM", "gs:docs", "VALUES", 3, 0.85, 0.2, 0.0, "COUNT", 2)
print("nearest:", ", ".join(near))
```

## 5. Run it

```sh
export DISTCACHE_PASSWORD='your password'   # skip if the server has none
.venv/bin/python main.py
```

You should see:

```text
ping: PONG
greeting: hello (expiry set: True)
visits: 3
user: name=ann age=30
job: resize-image
job: send-email
job: build-report
1. cai 150
2. amy 120
3. bob 95
received: hello subscribers
nearest: reset-password, forgot-login
```

## 6. What each step does

1. **String with expiry.** `ex=30` makes the key expire after 30 seconds.
   `ttl` returns the seconds left.
2. **Counter.** `incr` adds 1 and returns the new value. It is atomic, so many
   programs can count into the same key.
3. **Hash.** `hset` with `mapping` stores fields under one key. `hget` reads
   one field. `hgetall` returns them all as a dict.
4. **List as a queue.** `rpush` adds to the end, `lpop` removes from the
   front and returns `None` when the list is empty. To wait for work, use
   `blpop` with a timeout.
5. **Sorted set.** Each member has a score. `zrevrange 0 2` returns the top
   three, highest first; `withscores=True` adds the scores as floats.
6. **Pub/sub.** A subscriber gets messages published while it is subscribed.
   Messages are not stored. Wait for the subscribe confirmation before you
   publish, as the program does.
7. **Vector search.** `VADD` adds a named vector to a vector set. `VSIM`
   returns the names closest to the query vector. Real embeddings have
   hundreds of dimensions; send them as binary with `FP32` instead of
   `VALUES`. See [the vector set notes](../internals/vector-sets.md).

## 7. Errors and connection pooling

**Errors.** redis-py raises exceptions, all under `redis.exceptions.RedisError`:

- `redis.exceptions.ConnectionError`: the server is not reachable.
- `redis.exceptions.AuthenticationError`: the password is wrong. A missing
  password shows up as `redis.exceptions.AuthenticationError: Authentication required.`
  (the server's `NOAUTH` reply).
- `redis.exceptions.ResponseError`: the server refused the command, for
  example a wrong argument.

```python
try:
    r.ping()
except redis.exceptions.AuthenticationError:
    raise SystemExit("set DISTCACHE_PASSWORD")
except redis.exceptions.ConnectionError as e:
    raise SystemExit(f"cannot reach DistCache: {e}")
```

**Pooling.** A `redis.Redis` object owns a connection pool and is safe to use
from several threads. Create one at startup and share it. To set the size,
pass `redis.ConnectionPool(host=..., max_connections=20)` to
`redis.Redis(connection_pool=pool)`. Set `socket_timeout` and
`socket_connect_timeout` (seconds) so a stuck network does not block forever.
A `pubsub()` object holds one connection of its own until you close it. For
asyncio, use `redis.asyncio.Redis`, the same API with `await`.

## 8. The matching example project

`examples/python` runs seven checks (ping, string with TTL, data types,
pipeline, MULTI/EXEC, Lua, pub/sub) with redis-py 5.2.1.

```sh
cd examples/python
python3 -m venv .venv
.venv/bin/pip install -r requirements.txt
.venv/bin/python main.py
```

It prints:

```text
OK ping
OK string+ttl
OK data types
OK pipeline
OK multi/exec
OK lua
OK pubsub
```

It exits with a non-zero code on the first failure. Use another server with
`DISTCACHE_ADDR=host:port`. This example does not send a password; use it
against a server on the same machine without one, or add
`password=os.environ.get("DISTCACHE_PASSWORD")` to its `redis.Redis(...)` call.
