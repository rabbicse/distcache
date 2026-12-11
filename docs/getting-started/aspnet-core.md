# Getting started with ASP.NET Core

This page shows how a minimal ASP.NET Core app (.NET 10) uses DistCache for
`IDistributedCache`, output caching, a rate limiter, a lock and data
protection keys, through StackExchange.Redis and the Microsoft Redis
packages. Read the [main getting-started page](README.md) first if you have no
server running yet. For a plain console program, see [csharp.md](csharp.md).

## 1. Prerequisites

- .NET 10 SDK (`dotnet --version` prints `10.0.x`).
- A running DistCache server on port 7390 ([start it](README.md#2-start-the-server)).
- The server password, if it has one ([passwords](README.md#5-passwords)).

## 2. What the app does

| Feature | Package / API | Endpoint | Keys |
|---|---|---|---|
| Distributed cache | `IDistributedCache` | `GET /cache/{key}` | `ex:aspnet:cache:*` |
| Output caching | `Microsoft.AspNetCore.OutputCaching.StackExchangeRedis` | `GET /time`, `POST /time/evict` | `ex:aspnet:out:*` |
| Rate limiter | Lua script (`INCR` + `PEXPIRE`), 3 requests per 10 s | `GET /limited/{client}` | `ex:aspnet:rl:*` |
| Distributed lock | `LockTake` / `LockRelease` | `POST` and `DELETE /lock/{name}` | `ex:aspnet:lock:*` |
| Data protection | key ring stored in a list | `POST /protect`, `POST /unprotect` | `ex:aspnet:dpkeys` |

## 3. Install the client library

```sh
dotnet new web --framework net10.0 -o AspNetStarted
cd AspNetStarted
dotnet add package Microsoft.Extensions.Caching.StackExchangeRedis --version 10.0.15
dotnet add package Microsoft.AspNetCore.OutputCaching.StackExchangeRedis --version 10.0.15
dotnet add package Microsoft.AspNetCore.DataProtection.StackExchangeRedis --version 10.0.15
```

These pull in StackExchange.Redis as a dependency. The versions are those in
`examples/aspnet-core`.

## 4. Connect

The program below reads `DISTCACHE_ADDR` (default `localhost:7390`) and
`DISTCACHE_PASSWORD` from the environment. It creates **one**
`ConnectionMultiplexer` and gives that same object to the cache, the output
cache, data protection and your own code.

## 5. The program

Replace `Program.cs` with:

```csharp
using System.Text;
using Microsoft.AspNetCore.DataProtection;
using Microsoft.AspNetCore.OutputCaching;
using Microsoft.Extensions.Caching.Distributed;
using StackExchange.Redis;

// DISTCACHE_ADDR=host:port, same variable as the other examples.
var builder = WebApplication.CreateBuilder(args);
var addr = builder.Configuration["DISTCACHE_ADDR"] ?? "localhost:7390";

// One multiplexer shared by everything below. The password comes from the
// environment (null means no password).
var options = new ConfigurationOptions
{
    EndPoints = { addr },
    Password = builder.Configuration["DISTCACHE_PASSWORD"],
};
var mux = await ConnectionMultiplexer.ConnectAsync(options);
builder.Services.AddSingleton<IConnectionMultiplexer>(mux);

// 1. IDistributedCache -> keys "ex:aspnet:<key>" (SETEX-style hash with absexp/sldexp fields).
builder.Services.AddStackExchangeRedisCache(o =>
{
    o.ConnectionMultiplexerFactory = () => Task.FromResult<IConnectionMultiplexer>(mux);
    o.InstanceName = "ex:aspnet:cache:";
});

// 2. Output caching with the Redis store -> keys "ex:aspnet:out:*".
builder.Services.AddStackExchangeRedisOutputCache(o =>
{
    o.ConnectionMultiplexerFactory = () => Task.FromResult<IConnectionMultiplexer>(mux);
    o.InstanceName = "ex:aspnet:out:";
});
builder.Services.AddOutputCache(o =>
    o.AddPolicy("short", p => p.Expire(TimeSpan.FromSeconds(30)).Tag("time")));

// 3. Data protection keys persisted to a Redis list, so every instance shares them.
builder.Services.AddDataProtection()
    .SetApplicationName("distcache-example")
    .PersistKeysToStackExchangeRedis(mux, "ex:aspnet:dpkeys");

builder.Services.AddSingleton<RedisRateLimiter>();
builder.Services.AddSingleton<RedisLock>();

var app = builder.Build();
app.UseOutputCache();

app.MapGet("/ping", async (IConnectionMultiplexer m) => (await m.GetDatabase().PingAsync()).TotalMilliseconds >= 0 ? "PONG" : "?");

// IDistributedCache: get-or-compute with an absolute expiry.
app.MapGet("/cache/{key}", async (string key, IDistributedCache cache) =>
{
    var hit = await cache.GetStringAsync(key);
    if (hit is not null) return Results.Ok(new { value = hit, cached = true });
    var value = $"computed-{key}-{Guid.NewGuid():N}";
    await cache.SetStringAsync(key, value, new DistributedCacheEntryOptions { AbsoluteExpirationRelativeToNow = TimeSpan.FromMinutes(1) });
    return Results.Ok(new { value, cached = false });
});

// Output cache: the body is generated once per 30 seconds, until the "time" tag is evicted.
app.MapGet("/time", () => Results.Text(Guid.NewGuid().ToString("N"))).CacheOutput("short");
app.MapPost("/time/evict", async (IOutputCacheStore store) =>
{
    await store.EvictByTagAsync("time", default);
    return Results.NoContent();
});

// Rate limiter: 3 requests per 10 seconds per client name, counted in DistCache.
app.MapGet("/limited/{client}", async (string client, RedisRateLimiter limiter) =>
{
    var (allowed, count) = await limiter.TryAcquireAsync(client, limit: 3, window: TimeSpan.FromSeconds(10));
    return allowed ? Results.Ok(new { count }) : Results.StatusCode(StatusCodes.Status429TooManyRequests);
});

// Distributed lock: only one holder at a time per resource.
app.MapPost("/lock/{name}", async (string name, RedisLock locks) =>
{
    var token = await locks.TryAcquireAsync(name, TimeSpan.FromSeconds(10));
    return token is null ? Results.Conflict() : Results.Ok(new { token });
});
app.MapDelete("/lock/{name}", async (string name, string token, RedisLock locks) =>
    await locks.ReleaseAsync(name, token) ? Results.NoContent() : Results.NotFound());

// Data protection round trip.
app.MapPost("/protect", (string text, IDataProtectionProvider dp) =>
    Results.Text(dp.CreateProtector("example").Protect(text)));
app.MapPost("/unprotect", (string payload, IDataProtectionProvider dp) =>
    Results.Text(dp.CreateProtector("example").Unprotect(payload)));

app.Run();

/// <summary>Fixed-window limiter: INCR and EXPIRE run in one Lua script so they cannot be split.</summary>
public sealed class RedisRateLimiter(IConnectionMultiplexer mux)
{
    private static readonly LuaScript Script = LuaScript.Prepare("""
        local n = redis.call('INCR', @key)
        if n == 1 then redis.call('PEXPIRE', @key, @ms) end
        return n
        """);

    public async Task<(bool Allowed, long Count)> TryAcquireAsync(string client, int limit, TimeSpan window)
    {
        var n = (long)await mux.GetDatabase().ScriptEvaluateAsync(Script,
            new { key = (RedisKey)$"ex:aspnet:rl:{client}", ms = (long)window.TotalMilliseconds });
        return (n <= limit, n);
    }
}

/// <summary>SET NX PX to take the lock, compare-and-delete to release it (StackExchange.Redis LockTake/LockRelease).</summary>
public sealed class RedisLock(IConnectionMultiplexer mux)
{
    public async Task<string?> TryAcquireAsync(string name, TimeSpan ttl)
    {
        var token = Guid.NewGuid().ToString("N");
        return await mux.GetDatabase().LockTakeAsync($"ex:aspnet:lock:{name}", token, ttl) ? token : null;
    }

    public Task<bool> ReleaseAsync(string name, string token) =>
        mux.GetDatabase().LockReleaseAsync($"ex:aspnet:lock:{name}", token);
}

public partial class Program;
```

## 6. Run it

```sh
export DISTCACHE_PASSWORD='your password'   # skip if the server has none
dotnet run
```

The app prints a line such as `Now listening on: http://localhost:5123`. Your
port will differ. Set `URL` to it in a second terminal:

```sh
URL=http://localhost:5123
```

1. **Ping.** `curl $URL/ping` prints `PONG`.
2. **Distributed cache.** The first call computes, the second reads the cache
   (the value expires after one minute):

   ```sh
   curl $URL/cache/greeting
   curl $URL/cache/greeting
   ```

   ```json
   {"value":"computed-greeting-3f2a...","cached":false}
   {"value":"computed-greeting-3f2a...","cached":true}
   ```
3. **Output cache.** The same body comes back for 30 seconds, until the tag is
   evicted:

   ```sh
   curl $URL/time
   curl $URL/time
   curl -X POST $URL/time/evict
   curl $URL/time
   ```

   The first two lines are the same 32-character text; the last one is new.
4. **Rate limiter.** Three requests pass, the fourth is refused:

   ```sh
   for i in 1 2 3 4; do curl -s -o /dev/null -w "%{http_code}\n" $URL/limited/ann; done
   ```

   ```text
   200
   200
   200
   429
   ```
5. **Lock.** Only one holder at a time:

   ```sh
   curl -X POST $URL/lock/job
   curl -s -o /dev/null -w "%{http_code}\n" -X POST $URL/lock/job
   ```

   The first prints `{"token":"..."}`, the second `409`. Release it with
   `curl -X DELETE "$URL/lock/job?token=<token>"` (status 204).
6. **Data protection.**

   ```sh
   P=$(curl -s -X POST "$URL/protect?text=hello")
   curl -s -X POST "$URL/unprotect?payload=$P"
   ```

   The last command prints `hello`. The key ring is in the list
   `ex:aspnet:dpkeys`, so a second copy of the app can unprotect it too.

## 7. What each step does

1. `AddStackExchangeRedisCache` makes `IDistributedCache` store entries as
   hashes under `ex:aspnet:cache:<key>`, with an expiry.
2. `AddStackExchangeRedisOutputCache` keeps cached responses in DistCache and
   tracks tags, so `EvictByTagAsync` removes every entry with a tag.
3. The rate limiter is a Lua script (`INCR`, then `PEXPIRE` on the first hit)
   so the two steps cannot be split. DistCache runs Lua scripts like Redis.
4. `LockTakeAsync` is `SET key token NX PX ttl`; `LockReleaseAsync` deletes
   the key only if the token still matches.
5. `PersistKeysToStackExchangeRedis` stores the data protection key ring in a
   list.
6. **Vector search.** StackExchange.Redis has no vector-set methods. Send the
   commands with `ExecuteAsync`, for example in an endpoint:

   ```csharp
   app.MapGet("/similar", async (IConnectionMultiplexer m) =>
   {
       var db = m.GetDatabase();
       await db.ExecuteAsync("VADD", "ex:aspnet:docs", "VALUES", "3", "0.9", "0.1", "0.0", "reset-password");
       await db.ExecuteAsync("VADD", "ex:aspnet:docs", "VALUES", "3", "0.8", "0.3", "0.1", "forgot-login");
       return (string[])(await db.ExecuteAsync("VSIM", "ex:aspnet:docs", "VALUES", "3", "0.85", "0.2", "0.0", "COUNT", "2"))!;
   });
   ```

   See [csharp.md](csharp.md) for the full vector search steps.

## 8. Errors and connection pooling

**Errors.** `RedisConnectionException` means the server cannot be reached or
refused the password. The program connects at startup, so a wrong password or
address stops `dotnet run` with that exception. `RedisServerException` carries
the server's reply (`NOAUTH Authentication required.`). `RedisTimeoutException`
means no reply in time. A cache outage makes `IDistributedCache` calls throw,
so catch them where a miss is acceptable.

**Pooling.** `ConnectionMultiplexer` is the pool: one connection that carries
many commands. The program registers it as a singleton, which is the right
pattern. Never create one per request.

## 9. The matching example project

`examples/aspnet-core` is this app with tests. It reads only `DISTCACHE_ADDR`
and does not send a password (use a server on the same machine without one, or
add the `options` code above).

```sh
cd examples/aspnet-core
export DISTCACHE_ADDR=localhost:7390   # the default
dotnet run --project src/AspNetExample
```

Run its tests with `DISTCACHE_ADDR=localhost:7390 dotnet test`. The README says
they end with `Test run summary: Passed! total: 6`. They fail, and do not skip,
when the server is unreachable.
