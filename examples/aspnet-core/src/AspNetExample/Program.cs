using System.Text;
using Microsoft.AspNetCore.DataProtection;
using Microsoft.AspNetCore.OutputCaching;
using Microsoft.Extensions.Caching.Distributed;
using StackExchange.Redis;

// DISTCACHE_ADDR=host:port and DISTCACHE_PASSWORD (optional), same variables as the other examples.
var builder = WebApplication.CreateBuilder(args);
var addr = builder.Configuration["DISTCACHE_ADDR"] ?? "localhost:7390";

// One multiplexer shared by everything below.
var options = ConfigurationOptions.Parse(addr);
if (builder.Configuration["DISTCACHE_PASSWORD"] is { Length: > 0 } password)
{
    options.Password = password;
}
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
