using System.Net;
using System.Net.Http.Json;
using Microsoft.AspNetCore.Hosting;
using Microsoft.AspNetCore.Mvc.Testing;
using StackExchange.Redis;
using Xunit;

namespace AspNetExample.Tests;

/// <summary>
/// Runs the app in-process against a real DistCache at DISTCACHE_ADDR (default localhost:7390),
/// authenticating with DISTCACHE_PASSWORD when it is set.
/// If the server is unreachable the factory fails to start and every test fails; nothing is skipped.
/// </summary>
public class IntegrationTests : IAsyncLifetime
{
    private static string Addr => Environment.GetEnvironmentVariable("DISTCACHE_ADDR") ?? "localhost:7390";

    private static string? Password => Environment.GetEnvironmentVariable("DISTCACHE_PASSWORD");

    private static IWebHostBuilder Configure(IWebHostBuilder b) => b
        .UseSetting("DISTCACHE_ADDR", Addr)
        .UseSetting("DISTCACHE_PASSWORD", Password);

    private readonly WebApplicationFactory<Program> _factory = new WebApplicationFactory<Program>()
        .WithWebHostBuilder(b => Configure(b));
    private ConnectionMultiplexer _redis = default!;

    public async ValueTask InitializeAsync()
    {
        var options = ConfigurationOptions.Parse(Addr);
        if (!string.IsNullOrEmpty(Password)) options.Password = Password;
        _redis = await ConnectionMultiplexer.ConnectAsync(options);
        await DeleteAllAsync();
    }

    public async ValueTask DisposeAsync()
    {
        await DeleteAllAsync();
        _redis.Dispose();
        _factory.Dispose();
    }

    private async Task DeleteAllAsync()
    {
        var db = _redis.GetDatabase();
        foreach (var ep in _redis.GetEndPoints())
            foreach (var key in _redis.GetServer(ep).Keys(pattern: "ex:aspnet:*"))
                await db.KeyDeleteAsync(key);
    }

    [Fact]
    public async Task Ping()
    {
        Assert.Equal("PONG", await _factory.CreateClient().GetStringAsync("/ping"));
    }

    [Fact]
    public async Task DistributedCache_StoresAndReturnsValue()
    {
        var client = _factory.CreateClient();
        var first = await client.GetFromJsonAsync<CacheReply>("/cache/k1");
        var second = await client.GetFromJsonAsync<CacheReply>("/cache/k1");
        Assert.False(first!.Cached);
        Assert.True(second!.Cached);
        Assert.Equal(first.Value, second.Value);
        Assert.True(await _redis.GetDatabase().KeyExistsAsync("ex:aspnet:cache:k1"));
        Assert.NotNull(await _redis.GetDatabase().KeyTimeToLiveAsync("ex:aspnet:cache:k1"));
    }

    [Fact]
    public async Task OutputCache_ServesSameBodyUntilTagEvicted()
    {
        var client = _factory.CreateClient();
        var a = await client.GetStringAsync("/time");
        var b = await client.GetStringAsync("/time");
        Assert.Equal(a, b);
        Assert.Equal(HttpStatusCode.NoContent, (await client.PostAsync("/time/evict", null)).StatusCode);
        var c = await client.GetStringAsync("/time");
        Assert.NotEqual(a, c);
    }

    [Fact]
    public async Task RateLimiter_BlocksFourthRequest()
    {
        var client = _factory.CreateClient();
        for (var i = 0; i < 3; i++)
            Assert.Equal(HttpStatusCode.OK, (await client.GetAsync("/limited/t")).StatusCode);
        Assert.Equal(HttpStatusCode.TooManyRequests, (await client.GetAsync("/limited/t")).StatusCode);
    }

    [Fact]
    public async Task Lock_IsExclusiveUntilReleased()
    {
        var client = _factory.CreateClient();
        var held = await (await client.PostAsync("/lock/job", null)).Content.ReadFromJsonAsync<LockReply>();
        Assert.Equal(HttpStatusCode.Conflict, (await client.PostAsync("/lock/job", null)).StatusCode);
        Assert.Equal(HttpStatusCode.NotFound, (await client.DeleteAsync("/lock/job?token=wrong")).StatusCode);
        Assert.Equal(HttpStatusCode.NoContent, (await client.DeleteAsync($"/lock/job?token={held!.Token}")).StatusCode);
        Assert.Equal(HttpStatusCode.OK, (await client.PostAsync("/lock/job", null)).StatusCode);
    }

    [Fact]
    public async Task DataProtection_KeysArePersistedAndSharedAcrossInstances()
    {
        var one = _factory.CreateClient();
        var payload = await (await one.PostAsync("/protect?text=secret", null)).Content.ReadAsStringAsync();
        Assert.True(await _redis.GetDatabase().ListLengthAsync("ex:aspnet:dpkeys") >= 1);

        // A second, independent app instance must read the same keys from DistCache.
        using var second = new WebApplicationFactory<Program>().WithWebHostBuilder(b => Configure(b));
        var plain = await (await second.CreateClient().PostAsync($"/unprotect?payload={Uri.EscapeDataString(payload)}", null)).Content.ReadAsStringAsync();
        Assert.Equal("secret", plain);
    }

    private record CacheReply(string Value, bool Cached);
    private record LockReply(string Token);
}
