# Getting started with Node.js

This page connects a Node.js program (written in TypeScript) to DistCache with
[ioredis](https://github.com/redis/ioredis) and walks through the basic data
types. Read the [main getting-started page](README.md) first if you have no
server running yet.

## 1. Prerequisites

- Node.js 20 or newer (`node --version`).
- A running DistCache server on port 7390 ([start it](README.md#2-start-the-server)).
- The server password, if it has one ([passwords](README.md#5-passwords)).

## 2. Install the client library

```sh
mkdir distcache-node && cd distcache-node
npm init -y
npm pkg set type=module
npm install ioredis@5.4.1
npm install --save-dev tsx@4.19.2 typescript@5.7.2
```

`type=module` lets the program use `await` at the top level. `tsx` runs
TypeScript files directly. The versions are those in `examples/node`.

## 3. Connect

Three settings: the host, the port (7390) and the password. Read them from
environment variables so no password is written in code.

```ts
const r = new Redis({
  host: "localhost",
  port: 7390,
  password: process.env.DISTCACHE_PASSWORD, // undefined means no password
});
```

`DISTCACHE_ADDR` (default `localhost:7390`) and `DISTCACHE_PASSWORD` are the
names used by all the example projects.

## 4. The program

Save this as `main.ts`:

```ts
import Redis from "ioredis";

const [host, port] = (process.env.DISTCACHE_ADDR ?? "localhost:7390").split(":");
const options = {
  host,
  port: Number(port ?? 7390),
  password: process.env.DISTCACHE_PASSWORD,
};
const r = new Redis(options);

console.log("ping:", await r.ping());

// Start clean so the program can run again.
await r.del("gs:greeting", "gs:visits", "gs:user", "gs:jobs", "gs:scores", "gs:docs");

// 1. A string that expires after 30 seconds.
await r.set("gs:greeting", "hello", "EX", 30);
const ttl = await r.ttl("gs:greeting");
console.log(`greeting: ${await r.get("gs:greeting")} (expiry set: ${ttl > 0})`);

// 2. A counter.
let visits = 0;
for (let i = 0; i < 3; i++) visits = await r.incr("gs:visits");
console.log("visits:", visits);

// 3. A hash.
await r.hset("gs:user", { name: "ann", age: "30" });
console.log(`user: name=${await r.hget("gs:user", "name")} age=${await r.hget("gs:user", "age")}`);

// 4. A list used as a queue: push at the end, pop from the front.
await r.rpush("gs:jobs", "resize-image", "send-email", "build-report");
for (let job = await r.lpop("gs:jobs"); job !== null; job = await r.lpop("gs:jobs")) {
  console.log("job:", job);
}

// 5. A sorted set as a leaderboard.
await r.zadd("gs:scores", 120, "amy", 95, "bob", 150, "cai");
const top = await r.zrevrange("gs:scores", 0, 2, "WITHSCORES"); // [member, score, member, score, ...]
for (let i = 0; i < top.length; i += 2) {
  console.log(`${i / 2 + 1}. ${top[i]} ${Number(top[i + 1])}`);
}

// 6. Pub/sub: a subscribed connection can do nothing else, so use a second one.
const sub = new Redis(options);
const received = new Promise<string>((resolve, reject) => {
  sub.on("message", (_channel, message) => resolve(message));
  setTimeout(() => reject(new Error("no message received")), 3000);
});
await sub.subscribe("gs:news"); // resolves when the server confirms
await r.publish("gs:news", "hello subscribers");
console.log("received:", await received);

// 7. Vector search. ioredis has no vector-set methods, so send the commands
// directly with call().
const docs: Record<string, number[]> = {
  "reset-password": [0.9, 0.1, 0.0],
  "shipping-times": [0.1, 0.9, 0.2],
  "forgot-login": [0.8, 0.3, 0.1],
};
for (const [name, vec] of Object.entries(docs)) {
  await r.call("VADD", "gs:docs", "VALUES", "3", ...vec.map(String), name);
}
const near = (await r.call("VSIM", "gs:docs", "VALUES", "3", "0.85", "0.2", "0", "COUNT", "2")) as string[];
console.log("nearest:", near.join(", "));

sub.disconnect();
r.disconnect();
```

## 5. Run it

```sh
export DISTCACHE_PASSWORD='your password'   # skip if the server has none
npx tsx main.ts
```

You should see:

```text
ping: PONG
greeting: hello (expiry set: true)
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

1. **String with expiry.** `"EX", 30` makes the key expire after 30 seconds.
   `ttl` returns the seconds left.
2. **Counter.** `incr` adds 1 and returns the new value. It is atomic, so many
   programs can count into the same key.
3. **Hash.** `hset` with an object stores fields under one key. `hget` reads
   one field. `hgetall` returns an object.
4. **List as a queue.** `rpush` adds to the end, `lpop` removes from the
   front and returns `null` when the list is empty. To wait for work, use
   `blpop` with a timeout (on a connection of its own, because it blocks).
5. **Sorted set.** Each member has a score. `zrevrange 0 2 WITHSCORES` returns
   the top three, highest first, as one flat array of strings.
6. **Pub/sub.** A subscriber gets messages published while it is subscribed.
   Messages are not stored. Wait for `subscribe` to finish before you
   publish, as the program does.
7. **Vector search.** `VADD` adds a named vector to a vector set. `VSIM`
   returns the names closest to the query vector. Real embeddings have
   hundreds of dimensions; send them as binary with `FP32` instead of
   `VALUES`. See [the vector set notes](../internals/vector-sets.md).

## 7. Errors and connection pooling

**Errors.** Every command returns a promise. A refused command rejects it with
a `ReplyError` whose message starts with the server's code, for example
`NOAUTH Authentication required.` (no password sent) or `WRONGPASS ...`.
Connection problems do not reject at once: ioredis keeps retrying with a
growing delay and emits `error` events. Add a listener, or Node prints
`Unhandled error event`:

```ts
r.on("error", (err) => console.error("DistCache:", err.message));
```

To fail fast instead of retrying forever, set `maxRetriesPerRequest` (default
20) or `retryStrategy`, and `connectTimeout` (milliseconds).

**Pooling.** ioredis uses **one** connection per client and sends commands
down it in order, many at a time. Share one client across your whole program;
you do not need a pool. Use a separate client for `subscribe` and for blocking
commands such as `blpop`, because they hold the connection. Commands are
sent in order and several can be in flight, so `Promise.all([...])` over many
calls is fast. For a batch, `r.pipeline()` sends them in one write.

## 8. The matching example project

`examples/node` runs seven checks (ping, string with TTL, data types,
pipeline, MULTI/EXEC, Lua, pub/sub) with ioredis 5.4.1.

```sh
cd examples/node
npm install
npm start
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
against a server on the same machine without one, or add `password:
process.env.DISTCACHE_PASSWORD` to its `new Redis({...})` calls.
