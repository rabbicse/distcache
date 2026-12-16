// Runs a short tour of common Redis features against a DistCache server using
// StackExchange.Redis. Prints "OK <step>" per check and exits 1 on the first failure.
using StackExchange.Redis;

var addr = Environment.GetEnvironmentVariable("DISTCACHE_ADDR") is { Length: > 0 } a ? a : "localhost:7390";
var options = ConfigurationOptions.Parse(addr);
options.AbortOnConnectFail = false;
options.ConnectTimeout = 5000;
// StackExchange.Redis refuses INFO unless admin mode is on.
options.AllowAdmin = true;
options.ClientName = "distcache-example";
if (Environment.GetEnvironmentVariable("DISTCACHE_PASSWORD") is { Length: > 0 } password)
{
    options.Password = password;
}

using var mux = await ConnectionMultiplexer.ConnectAsync(options);
var db = mux.GetDatabase();

var keys = new RedisKey[] { "ex:cs:str", "ex:cs:hash", "ex:cs:list", "ex:cs:set", "ex:cs:zset", "ex:cs:counter" };

try
{
    await Run();
}
finally
{
    // Best-effort cleanup; ignore errors so the original failure stays visible.
    try { await db.KeyDeleteAsync(keys); } catch { }
}

async Task Run()
{
    await Step("ping", async () =>
    {
        var rtt = await db.PingAsync();
        var info = await mux.GetServer(mux.GetEndPoints()[0]).InfoAsync("server");
        var version = info.SelectMany(g => g).FirstOrDefault(kv => kv.Key == "redis_version").Value;
        Console.Error.WriteLine($"  ping {rtt.TotalMilliseconds:F2} ms, redis_version {version}");
    });

    await db.KeyDeleteAsync(keys);

    await Step("string+ttl", async () =>
    {
        await db.StringSetAsync("ex:cs:str", "hello", TimeSpan.FromSeconds(10));
        Expect((string?)await db.StringGetAsync("ex:cs:str"), "hello");
        var ttl = await db.KeyTimeToLiveAsync("ex:cs:str");
        if (ttl is null || ttl <= TimeSpan.Zero) throw new Exception("missing TTL");
    });

    await Step("data types", async () =>
    {
        await db.HashSetAsync("ex:cs:hash", [new HashEntry("name", "ann"), new HashEntry("age", "30")]);
        await db.ListRightPushAsync("ex:cs:list", ["a", "b", "c"]);
        await db.SetAddAsync("ex:cs:set", ["x", "y", "x"]);
        await db.SortedSetAddAsync("ex:cs:zset", [new SortedSetEntry("bob", 2), new SortedSetEntry("amy", 1)]);

        Expect((string?)await db.HashGetAsync("ex:cs:hash", "name"), "ann");
        Expect(string.Join(",", await db.ListRangeAsync("ex:cs:list", 0, -1)), "a,b,c");
        Expect(await db.SetLengthAsync("ex:cs:set"), 2L);
        Expect(string.Join(",", await db.SortedSetRangeByRankAsync("ex:cs:zset", 0, -1)), "amy,bob");
    });

    await Step("pipeline", async () =>
    {
        // A batch buffers commands and sends them together; awaiting the tasks
        // after Execute() collects the replies from that single round trip.
        var batch = db.CreateBatch();
        var tasks = new List<Task<long>>();
        for (var i = 0; i < 100; i++) tasks.Add(batch.StringIncrementAsync("ex:cs:counter"));
        batch.Execute();
        await Task.WhenAll(tasks);
        Expect((string?)await db.StringGetAsync("ex:cs:counter"), "100");
    });

    await Step("multi/exec", async () =>
    {
        var tx = db.CreateTransaction();
        _ = tx.StringIncrementAsync("ex:cs:counter");
        var second = tx.StringIncrementAsync("ex:cs:counter");
        if (!await tx.ExecuteAsync()) throw new Exception("transaction aborted");
        Expect(await second, 102L);
    });

    await Step("lua", async () =>
    {
        var v = await db.ScriptEvaluateAsync(
            "return redis.call('INCRBY', KEYS[1], ARGV[1])",
            [(RedisKey)"ex:cs:counter"], [(RedisValue)8]);
        Expect((long)v, 110L);
    });

    await Step("pubsub", async () =>
    {
        var sub = mux.GetSubscriber();
        var received = new TaskCompletionSource<string>(TaskCreationOptions.RunContinuationsAsynchronously);
        // SubscribeAsync completes once the server has confirmed the subscription.
        await sub.SubscribeAsync(RedisChannel.Literal("ex:cs:news"), (_, msg) => received.TrySetResult(msg.ToString()));
        await sub.PublishAsync(RedisChannel.Literal("ex:cs:news"), "hi");
        var done = await Task.WhenAny(received.Task, Task.Delay(TimeSpan.FromSeconds(5)));
        if (done != received.Task) throw new TimeoutException("no message within 5s");
        Expect(await received.Task, "hi");
        await sub.UnsubscribeAsync(RedisChannel.Literal("ex:cs:news"));
    });
}

async Task Step(string name, Func<Task> body)
{
    try
    {
        await body();
        Console.WriteLine($"OK {name}");
    }
    catch (Exception e)
    {
        Console.Error.WriteLine($"FAIL {name}: {e.Message}");
        try { await db.KeyDeleteAsync(keys); } catch { }
        Environment.Exit(1);
    }
}

static void Expect<T>(T got, T want)
{
    if (!EqualityComparer<T>.Default.Equals(got, want))
        throw new Exception($"got {got}, want {want}");
}
