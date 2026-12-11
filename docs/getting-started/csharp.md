# Getting started with C#

This page connects a .NET program to DistCache with
[StackExchange.Redis](https://stackexchange.github.io/StackExchange.Redis/)
and walks through the basic data types. Read the
[main getting-started page](README.md) first if you have no server running
yet. For a web app see [aspnet-core.md](aspnet-core.md).

## 1. Prerequisites

- .NET 10 SDK (`dotnet --version` prints `10.0.x`).
- A running DistCache server on port 7390 ([start it](README.md#2-start-the-server)).
- The server password, if it has one ([passwords](README.md#5-passwords)).

## 2. Install the client library

```sh
mkdir DistCacheStarted && cd DistCacheStarted
dotnet new console --framework net10.0
dotnet add package StackExchange.Redis --version 3.5.0
```

`3.5.0` is the version `examples/csharp` uses.

## 3. Connect

Three settings: the host, the port (7390) and the password. Read them from
environment variables so no password is written in code.

```csharp
var options = new ConfigurationOptions
{
    EndPoints = { "localhost:7390" },
    Password = Environment.GetEnvironmentVariable("DISTCACHE_PASSWORD"), // null means no password
    AbortOnConnectFail = false,
};
using var mux = await ConnectionMultiplexer.ConnectAsync(options);
var db = mux.GetDatabase();
```

`DISTCACHE_ADDR` (default `localhost:7390`) and `DISTCACHE_PASSWORD` are the
names used by all the example projects.

## 4. The program

Replace `Program.cs` with:

```csharp
using StackExchange.Redis;

var addr = Environment.GetEnvironmentVariable("DISTCACHE_ADDR") is { Length: > 0 } a ? a : "localhost:7390";
var options = new ConfigurationOptions
{
    EndPoints = { addr },
    Password = Environment.GetEnvironmentVariable("DISTCACHE_PASSWORD"),
    AbortOnConnectFail = false,
    ConnectTimeout = 5000,
};

using var mux = await ConnectionMultiplexer.ConnectAsync(options);
var db = mux.GetDatabase();

await db.PingAsync(); // throws if the server cannot be reached
Console.WriteLine("ping: PONG");

// Start clean so the program can run again.
await db.KeyDeleteAsync(new RedisKey[] { "gs:greeting", "gs:visits", "gs:user", "gs:jobs", "gs:scores", "gs:docs" });

// 1. A string that expires after 30 seconds.
await db.StringSetAsync("gs:greeting", "hello", TimeSpan.FromSeconds(30));
var ttl = await db.KeyTimeToLiveAsync("gs:greeting");
Console.WriteLine($"greeting: {await db.StringGetAsync("gs:greeting")} (expiry set: {(ttl > TimeSpan.Zero ? "true" : "false")})");

// 2. A counter.
long visits = 0;
for (var i = 0; i < 3; i++) visits = await db.StringIncrementAsync("gs:visits");
Console.WriteLine($"visits: {visits}");

// 3. A hash.
await db.HashSetAsync("gs:user", [new HashEntry("name", "ann"), new HashEntry("age", "30")]);
Console.WriteLine($"user: name={await db.HashGetAsync("gs:user", "name")} age={await db.HashGetAsync("gs:user", "age")}");

// 4. A list used as a queue: push at the end, pop from the front.
await db.ListRightPushAsync("gs:jobs", ["resize-image", "send-email", "build-report"]);
while (true)
{
    var job = await db.ListLeftPopAsync("gs:jobs");
    if (job.IsNull) break;
    Console.WriteLine($"job: {job}");
}

// 5. A sorted set as a leaderboard.
await db.SortedSetAddAsync("gs:scores",
    [new SortedSetEntry("amy", 120), new SortedSetEntry("bob", 95), new SortedSetEntry("cai", 150)]);
var top = await db.SortedSetRangeByRankWithScoresAsync("gs:scores", 0, 2, Order.Descending);
for (var i = 0; i < top.Length; i++)
    Console.WriteLine($"{i + 1}. {top[i].Element} {(long)top[i].Score}");

// 6. Pub/sub: subscribe, then publish.
var sub = mux.GetSubscriber();
var received = new TaskCompletionSource<string>(TaskCreationOptions.RunContinuationsAsynchronously);
// SubscribeAsync completes once the server has confirmed the subscription.
await sub.SubscribeAsync(RedisChannel.Literal("gs:news"), (_, message) => received.TrySetResult(message.ToString()));
await sub.PublishAsync(RedisChannel.Literal("gs:news"), "hello subscribers");
var done = await Task.WhenAny(received.Task, Task.Delay(TimeSpan.FromSeconds(5)));
if (done != received.Task) throw new TimeoutException("no message within 5 seconds");
Console.WriteLine($"received: {await received.Task}");
await sub.UnsubscribeAsync(RedisChannel.Literal("gs:news"));

// 7. Vector search. StackExchange.Redis has no vector-set methods, so send
// the commands directly with ExecuteAsync.
var docs = new Dictionary<string, string[]>
{
    ["reset-password"] = ["0.9", "0.1", "0.0"],
    ["shipping-times"] = ["0.1", "0.9", "0.2"],
    ["forgot-login"] = ["0.8", "0.3", "0.1"],
};
foreach (var (name, vec) in docs)
{
    await db.ExecuteAsync("VADD", "gs:docs", "VALUES", "3", vec[0], vec[1], vec[2], name);
}
var near = (string[])(await db.ExecuteAsync("VSIM", "gs:docs", "VALUES", "3", "0.85", "0.2", "0.0", "COUNT", "2"))!;
Console.WriteLine($"nearest: {string.Join(", ", near)}");
```

## 5. Run it

```sh
export DISTCACHE_PASSWORD='your password'   # skip if the server has none
dotnet run
```

On Windows PowerShell, set it with `$env:DISTCACHE_PASSWORD = 'your password'`.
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

1. **String with expiry.** The `TimeSpan` argument of `StringSetAsync` makes the
   key expire. `KeyTimeToLiveAsync` returns the time left, or `null` if there
   is none.
2. **Counter.** `StringIncrementAsync` adds 1 and returns the new value. It is
   atomic, so many programs can count into the same key.
3. **Hash.** `HashSetAsync` stores fields under one key. `HashGetAsync` reads
   one field. `HashGetAllAsync` returns all of them.
4. **List as a queue.** `ListRightPushAsync` adds to the end,
   `ListLeftPopAsync` removes from the front. An empty list gives a null
   `RedisValue` (`IsNull`).
5. **Sorted set.** Each member has a score. Ranks 0 to 2 in descending order
   are the top three.
6. **Pub/sub.** A subscriber gets messages published while it is subscribed.
   Messages are not stored. `SubscribeAsync` returns after the server confirms,
   so it is safe to publish after it.
7. **Vector search.** `VADD` adds a named vector to a vector set. `VSIM`
   returns the names closest to the query vector. Real embeddings have
   hundreds of dimensions; send them as binary with `FP32` instead of
   `VALUES`. See [the vector set notes](../internals/vector-sets.md).

## 7. Errors and connection pooling

**Errors.** StackExchange.Redis throws:

- `RedisConnectionException`: the server is not reachable, or the password was
  refused. With `AbortOnConnectFail = false` (set above) the connect call
  returns and the multiplexer keeps retrying, so the first command fails with
  this exception instead. Set it to `true` to fail at startup.
- `RedisServerException`: the server refused a command; the message is the
  server's reply (for example `NOAUTH Authentication required.`).
- `RedisTimeoutException`: no reply in time (`SyncTimeout` and `AsyncTimeout`,
  5000 ms by default).

**Pooling.** `ConnectionMultiplexer` is the pool. It holds one connection and
sends many commands at once. Create **one** for the whole program, share it
(in ASP.NET Core, register it as a singleton), and never create one per
request. `GetDatabase()` is cheap and can be called as often as you like.
Subscriptions and everything else share the same multiplexer. It reconnects
by itself. Do not wrap it in `using` for every call; dispose it once at exit.
Blocking commands such as `BLPOP` are not supported on a shared multiplexer;
poll with `ListLeftPopAsync` instead.

## 8. The matching example project

`examples/csharp` runs seven checks (ping, string with TTL, data types,
pipeline, MULTI/EXEC, Lua, pub/sub) with StackExchange.Redis 3.5.0.

```sh
cd examples/csharp
dotnet run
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

The ping step also writes the round-trip time and server version to standard
error. It exits with code 1 on the first failure. Use another server with
`DISTCACHE_ADDR=host:port`. This example does not send a password; use it
against a server on the same machine without one, or set `options.Password`.
