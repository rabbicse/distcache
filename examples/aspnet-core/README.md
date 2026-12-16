# ASP.NET Core with DistCache

A minimal API on .NET 10 that uses DistCache through StackExchange.Redis and the Microsoft Redis packages:

| Feature | Package / API | Endpoint | Keys |
|---|---|---|---|
| Distributed cache | `Microsoft.Extensions.Caching.StackExchangeRedis`, `IDistributedCache` | `GET /cache/{key}` | `ex:aspnet:cache:*` |
| Output caching | `Microsoft.AspNetCore.OutputCaching.StackExchangeRedis` (tag eviction) | `GET /time`, `POST /time/evict` | `ex:aspnet:out:*` |
| Rate limiter | Lua script (`INCR` + `PEXPIRE`) via StackExchange.Redis, 3 requests per 10 s | `GET /limited/{client}` | `ex:aspnet:rl:*` |
| Distributed lock | `LockTake` / `LockRelease` (`SET NX PX`, compare-and-delete) | `POST` and `DELETE /lock/{name}` | `ex:aspnet:lock:*` |
| Data protection | `Microsoft.AspNetCore.DataProtection.StackExchangeRedis` (key ring in a list) | `POST /protect`, `POST /unprotect` | `ex:aspnet:dpkeys` |

## Prerequisites

.NET 10 SDK and a DistCache server (`make build && ./bin/distcache-server`).

## Run

```sh
export DISTCACHE_ADDR=localhost:7390   # default
export DISTCACHE_PASSWORD=...          # only if the server has a password
dotnet run --project src/AspNetExample
```

## Test

```sh
DISTCACHE_ADDR=localhost:7390 dotnet test
```

The xUnit v3 tests use `WebApplicationFactory<Program>` against the live server and check each feature: a cache miss then hit with a TTL on the key, an output-cached body that stays the same until its tag is evicted, the fourth request in a window getting 429, a lock that is exclusive until released with the right token, and a payload protected by one app instance and unprotected by a second independent instance (proving the key ring is shared through DistCache). If the server is unreachable the tests fail; they are never skipped. They delete the `ex:aspnet:*` keys they create. Expected output ends with `Test run summary: Passed! total: 6`.

No .NET 10 SDK on the host? Run it in a container (a server reached from Docker is not loopback, so start it with `--protected-mode no`):

```sh
docker run --rm -v "$PWD":/w -w /w -e DISTCACHE_ADDR=host.docker.internal:7390 mcr.microsoft.com/dotnet/sdk:10.0 dotnet test
```

## Known gaps

None that break a feature. StackExchange.Redis 2.7.27 (the version the Microsoft packages depend on) sends `CLIENT SETNAME` and `CLIENT SETINFO lib-name`, and all of them work. Package versions are pinned with `packages.lock.json`.
