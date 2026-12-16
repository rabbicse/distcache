# Getting started with Laravel

This page shows how a Laravel 13 app (PHP 8.4) uses DistCache as its cache,
session store, queue, rate limiter and pub/sub channel. Laravel talks to Redis
through the Predis client, so DistCache works with the settings Laravel
already has for Redis. Read the [main getting-started page](README.md) first
if you have no server running yet. For plain PHP, see [php.md](php.md).

## 1. Prerequisites

- PHP 8.4 and [Composer](https://getcomposer.org) (`php --version`,
  `composer --version`).
- A running DistCache server on port 7390 ([start it](README.md#2-start-the-server)).
- The server password, if it has one ([passwords](README.md#5-passwords)).

## 2. What the app does

| Laravel feature | Setting | Route |
|---|---|---|
| Cache (`Cache::remember`) | `CACHE_STORE=redis` | `/cache` |
| Sessions | `SESSION_DRIVER=redis` | `/visit` |
| Queue | `QUEUE_CONNECTION=redis` | `/enqueue/{page}` |
| Rate limiting (`RateLimiter::attempt`) | uses the cache store | `/limited` |
| Pub/sub and broadcasting | `BROADCAST_CONNECTION=redis` | not in the routes below |

## 3. Install the client library

```sh
composer create-project laravel/laravel distcache-laravel
cd distcache-laravel
composer require predis/predis
```

`examples/laravel` requires `laravel/framework` `^13.17` and `predis/predis`
`^3.0`. Predis is plain PHP, so no PHP extension is needed.

## 4. Connect

Open `.env`. Laravel already reads the Redis host, port and password from
these names. Set them and switch the drivers to Redis:

```ini
REDIS_CLIENT=predis
REDIS_HOST=127.0.0.1
REDIS_PORT=7390
REDIS_PASSWORD=your-password-here

CACHE_STORE=redis
SESSION_DRIVER=redis
QUEUE_CONNECTION=redis
BROADCAST_CONNECTION=redis
```

Use `REDIS_PASSWORD=null` if the server has no password. Keep `.env` out of
git (Laravel's `.gitignore` already does). In production, set these as real
environment variables instead of a file.

`examples/laravel` differs in one way: it has a single `DISTCACHE_ADDR=host:port`
setting, which its `config/database.php` splits into host and port.

## 5. The code

Add these routes to `routes/web.php`:

```php
<?php

use App\Jobs\RecordVisit;
use Illuminate\Support\Facades\Cache;
use Illuminate\Support\Facades\RateLimiter;
use Illuminate\Support\Facades\Route;

// Cache: the closure runs once, then the value comes from the Redis cache store for 60s.
Route::get('/cache', fn () => Cache::remember('greeting', 60, fn () => 'hello from '.gethostname()));

// Session: stored in Redis (SESSION_DRIVER=redis).
Route::get('/visit', function () {
    $count = session('count', 0) + 1;
    session(['count' => $count]);

    return ['count' => $count];
});

// Queue: enqueue a job on the Redis queue; `php artisan queue:work` runs it.
Route::get('/enqueue/{page}', function (string $page) {
    RecordVisit::dispatch($page);

    return ['queued' => $page];
});

// Rate limiting: 3 hits per minute per client, counted in Redis.
Route::get('/limited', function () {
    $allowed = RateLimiter::attempt('limited:'.request()->ip(), 3, fn () => true, 60);

    return response()->json(['allowed' => $allowed], $allowed ? 200 : 429);
});
```

Create the job with `php artisan make:job RecordVisit` and make
`app/Jobs/RecordVisit.php` look like this:

```php
<?php

namespace App\Jobs;

use Illuminate\Contracts\Queue\ShouldQueue;
use Illuminate\Foundation\Queue\Queueable;
use Illuminate\Support\Facades\Cache;

/** A queued job: the web request only enqueues it, a worker runs it later. */
class RecordVisit implements ShouldQueue
{
    use Queueable;

    public function __construct(public string $page) {}

    public function handle(): void
    {
        Cache::increment("visits:{$this->page}");
    }
}
```

## 6. Run it

Open two terminals in the project folder.

1. Terminal 1, the web server:

   ```sh
   php artisan serve
   ```

   It prints `Server running on [http://127.0.0.1:8000].`
2. Terminal 2, the queue worker:

   ```sh
   php artisan queue:work
   ```

   It waits for jobs.
3. Terminal 3, try the routes:

   ```sh
   curl localhost:8000/cache
   curl localhost:8000/cache
   ```

   Both print `hello from <your host name>`. The second one comes from
   DistCache: `distcache-cli -n 1 KEYS '*'` shows the cache key (the cache
   uses database 1).
4. Sessions need the cookie file:

   ```sh
   curl -c jar -b jar localhost:8000/visit
   curl -c jar -b jar localhost:8000/visit
   ```

   ```json
   {"count":1}
   {"count":2}
   ```
5. Queue:

   ```sh
   curl localhost:8000/enqueue/home
   ```

   ```json
   {"queued":"home"}
   ```

   The worker terminal then shows the job running and finishing, like
   `App\Jobs\RecordVisit ........ RUNNING` and `... DONE`.
6. Rate limit: the first three calls print `{"allowed":true}`, the fourth
   gives status 429 and `{"allowed":false}`:

   ```sh
   for i in 1 2 3 4; do curl -s -w " %{http_code}\n" localhost:8000/limited; done
   ```

## 7. What each step does

1. `Cache::remember` is `GET`, then `SET` with an expiry when the key is
   missing.
2. The session driver keeps each session as a key with an expiry.
3. `RecordVisit::dispatch` pushes the job onto a Redis list. The worker takes
   it from the list. Laravel's queue uses Lua scripts, which DistCache runs.
   Delayed jobs wait in a sorted set until they are due.
4. `RateLimiter::attempt` counts hits in the cache store with an expiry.
5. **Pub/sub.** `Redis::publish('channel', 'message')` publishes. Broadcasting
   with `BROADCAST_CONNECTION=redis` publishes events the same way.
6. **Vector search.** Laravel has no vector-set API. Send the commands through
   the Predis client:

   ```php
   use Illuminate\Support\Facades\Redis;

   $client = Redis::connection()->client(); // the Predis client
   $client->executeRaw(['VADD', 'docs', 'VALUES', '3', '0.9', '0.1', '0.0', 'reset-password']);
   $client->executeRaw(['VADD', 'docs', 'VALUES', '3', '0.8', '0.3', '0.1', 'forgot-login']);
   $nearest = $client->executeRaw(['VSIM', 'docs', 'VALUES', '3', '0.85', '0.2', '0.0', 'COUNT', '2']);
   // ['reset-password', 'forgot-login']
   ```

   `executeRaw` does not add Laravel's key prefix. See [php.md](php.md) for the
   full vector search steps.

## 8. Errors and connection pooling

**Errors.** Predis throws `Predis\Connection\ConnectionException` when the
server cannot be reached, and `Predis\Response\ServerException` for refused
commands, with the server's text, for example `NOAUTH Authentication
required.` (no password in `.env`) or `WRONGPASS ...`. Laravel shows them as
error pages in debug mode. After you change `.env`, run
`php artisan config:clear`, and restart `queue:work` (it keeps the old config
in memory).

**Pooling.** PHP opens a connection per request and closes it at the end, so
there is no pool. `queue:work` is a long-running process that keeps one
connection and reconnects when it drops. The `max_retries` and `backoff_*`
settings in `config/database.php` control how Laravel retries a failed
connection.

## 9. The matching example project

`examples/laravel` is this app plus a test suite. It takes the address from
`DISTCACHE_ADDR` (default `localhost:7390`) in `.env`, and the password from
`DISTCACHE_PASSWORD` when it is not empty.

```sh
cd examples/laravel
composer install
cp .env.example .env && php artisan key:generate
php artisan test
```

It prints:

```text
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

To try it by hand: `php artisan serve`, `php artisan queue:work` in another
terminal, and open `/cache`, `/visit`, `/enqueue/home`, `/limited`. Its README
also shows how to run it in Docker without PHP.
