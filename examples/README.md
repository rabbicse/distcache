# DistCache client examples

DistCache speaks the Redis protocol, so standard Redis clients work unchanged.
Each folder holds one small program that runs the same checks against a server
on `localhost:7390` (override with `DISTCACHE_ADDR=host:port`; set `DISTCACHE_PASSWORD` if the server has a password):

1. PING and server info
2. Strings with TTL
3. Hash, list, set, sorted set
4. Pipeline (100 INCRs in one round trip)
5. MULTI/EXEC transaction
6. Lua script (EVAL)
7. Pub/Sub round trip

Each prints `OK <step>` per check and exits non-zero on the first failure.

| Language | Client | Run |
|---|---|---|
| Go | go-redis v9 | `cd go && go run .` |
| Java | Jedis 5 | `cd java && mvn -q compile exec:java` |
| Python | redis-py 5 | `cd python && python3 -m venv .venv && .venv/bin/pip install -r requirements.txt && .venv/bin/python main.py` |
| Node/TypeScript | ioredis 5 | `cd node && npm install && npm start` |
| C#/.NET 10 | StackExchange.Redis 3.5 | see [csharp/README.md](csharp/README.md) |
| Kotlin | Lettuce 7.9 (coroutines) | see [kotlin/README.md](kotlin/README.md) |
| Ruby | redis-rb 6.1 | `cd ruby && bundle install && bundle exec ruby main.rb` |
| PHP 8.4 | Predis 3.8 | see [php/README.md](php/README.md) |
| Rust | redis-rs 1.8 (tokio) | see [rust/README.md](rust/README.md) |

For DistCache's protobuf port (typed Set/Get/... requests with the official
protobuf libraries of Go, Java, Python, Node.js, Rust, C#, PHP, Ruby and Kotlin), see [protobuf/README.md](protobuf/README.md).

## HTTP gateway examples

Browsers and mobile apps cannot open a RESP connection; they use
[distcache-gateway](../docs/guides/09-gateway.md) over HTTPS instead. See
[gateway/README.md](gateway/README.md): a browser page (`fetch` and
`EventSource`), an iOS Swift package (`URLSession`) and an Android app
(OkHttp with Cronet for HTTP/3).

## Framework examples

Small apps that use DistCache the way a normal Redis app would (cache, sessions, queues, rate limits, pub/sub).

| Framework | What it uses | Guide |
|---|---|---|
| Spring Boot 4.2 | Spring Data Redis: `@Cacheable`, Spring Session, leaderboard, pub/sub | [spring-boot/README.md](spring-boot/README.md) |
| ASP.NET Core (.NET 10) | `IDistributedCache`, output caching, rate limiter, lock, data protection | [aspnet-core/README.md](aspnet-core/README.md) |
| Rails 8.1 + Sidekiq 8 | `Rails.cache`, sessions, `rate_limit`, Sidekiq jobs, Action Cable | [rails/README.md](rails/README.md) |
| Laravel 13 | cache, sessions, queue, rate limiting, broadcasting | [laravel/README.md](laravel/README.md) |
| Fullstack demo | live leaderboard with chat, built as React + Go and as Go + htmx | [fullstack/README.md](fullstack/README.md) |

Start a server first: `make build && ./bin/distcache-server`.

To run every example in Docker against a server built from this checkout, with a
password and without one, use `make test-examples` and `make test-fullstack`
(Linux with Docker). CI runs both on every change to the examples; see
[docs/testing.md](../docs/testing.md#example-tests).

Step-by-step guides for each language and framework, with install steps, a
walk-through of the basics and the expected output, are in
[docs/getting-started](../docs/getting-started/README.md).
