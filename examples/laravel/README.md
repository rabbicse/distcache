# Laravel on DistCache

A small Laravel 13 app (PHP 8.4) whose cache, sessions, queue, rate limiting and broadcasting all run
on DistCache. There is no database: everything stateful goes through the Redis protocol.

| Laravel feature | Config | What the test checks |
|---|---|---|
| Cache store (`Cache::remember`, atomic `increment`, `add`, tags, locks) | `CACHE_STORE=redis` | values come back from the server, TTL is set, tags flush, a lock blocks a second holder |
| Sessions | `SESSION_DRIVER=redis` | a counter survives across two requests via the session cookie |
| Queue | `QUEUE_CONNECTION=redis` | a job is dispatched, then `php artisan queue:work --once` runs it (the queue uses Lua scripts); a delayed job moves from the sorted set to the ready list |
| Rate limiting | `RateLimiter::attempt`, `Redis::throttle`, `Redis::funnel` | the 4th request in a window gets 429; throttle and concurrency limiter (both Lua) allow and refuse correctly |
| Pub/sub and broadcasting | `BROADCAST_CONNECTION=redis` | `Redis::publish` and `broadcast(new Ping)` reach a second subscribed connection |

The client is predis (pure PHP), so no PHP extension is needed. `DISTCACHE_ADDR=host:port` (default
`localhost:7390`) is mapped to every Redis connection in `config/database.php`. All keys start with
`ex:laravel:` and the tests delete them. Set `DISTCACHE_PASSWORD` if the server has a password.

## Run

Start a server: `make build && ./bin/distcache-server`. Then:

```sh
cd examples/laravel
composer install
cp .env.example .env && php artisan key:generate
php artisan test
```

Without PHP on the host, use Docker (on macOS the server is reached as `host.docker.internal`):

```sh
docker run --rm -v $PWD:/app -w /app composer:2 composer install
docker run --rm -v $PWD:/app -w /app -e DISTCACHE_ADDR=host.docker.internal:7390 php:8.4-cli php artisan test
```

A server on the host is only reachable from a container if it accepts non-loopback clients, so start it
with `--protected-mode no` for that local test only.

To try the app by hand: `php artisan serve`, then `php artisan queue:work` in another terminal, and open
`/cache`, `/visit`, `/enqueue/home`, `/limited`.

## Expected output

```
PASS  Tests\Feature\DistCacheTest
✓ cache store
✓ cache tags and locks
✓ session driver
✓ queue job runs through the worker
✓ delayed job moves to the ready list
✓ rate limiter and redis throttle
✓ pub sub and broadcasting
Tests: 7 passed
```

## Known gaps

None found. All seven tests pass against DistCache and against Redis 8.4.
