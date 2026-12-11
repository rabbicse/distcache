# Getting started with PHP

This page connects a PHP program to DistCache with
[Predis](https://github.com/predis/predis), a client written in plain PHP, and
walks through the basic data types. Read the
[main getting-started page](README.md) first if you have no server running
yet. For a Laravel app see [laravel.md](laravel.md).

## 1. Prerequisites

- PHP 8.4 and [Composer](https://getcomposer.org) (`php --version`,
  `composer --version`). No PHP extension is needed.
- A running DistCache server on port 7390 ([start it](README.md#2-start-the-server)).
- The server password, if it has one ([passwords](README.md#5-passwords)).

## 2. Install the client library

```sh
mkdir distcache-php && cd distcache-php
composer require predis/predis:3.8.0
```

`3.8.0` is the version `examples/php` uses. Composer writes `composer.json`
and a `vendor/` folder.

## 3. Connect

Three settings: the host, the port (7390) and the password. Read them from
environment variables so no password is written in code.

```php
$redis = new Predis\Client([
    'scheme'   => 'tcp',
    'host'     => 'localhost',
    'port'     => 7390,
    'password' => getenv('DISTCACHE_PASSWORD') ?: null,
]);
```

`DISTCACHE_ADDR` (default `localhost:7390`) and `DISTCACHE_PASSWORD` are the
names used by all the example projects. Predis connects on the first command.

## 4. The program

Save this as `main.php`:

```php
<?php

declare(strict_types=1);

require __DIR__ . '/vendor/autoload.php';

use Predis\Client;

$addr = getenv('DISTCACHE_ADDR') ?: 'localhost:7390';
[$host, $port] = explode(':', $addr, 2) + [1 => '7390'];
$params = [
    'scheme' => 'tcp',
    'host' => $host,
    'port' => (int) $port,
    'read_write_timeout' => 5,
];
if (getenv('DISTCACHE_PASSWORD')) {
    $params['password'] = getenv('DISTCACHE_PASSWORD');
}
$redis = new Client($params);

echo 'ping: ' . $redis->ping() . "\n";

// Start clean so the program can run again.
$redis->del(['gs:greeting', 'gs:visits', 'gs:user', 'gs:jobs', 'gs:scores', 'gs:docs']);

// 1. A string that expires after 30 seconds.
$redis->setex('gs:greeting', 30, 'hello');
printf("greeting: %s (expiry set: %s)\n", $redis->get('gs:greeting'), $redis->ttl('gs:greeting') > 0 ? 'true' : 'false');

// 2. A counter.
for ($i = 0; $i < 3; $i++) {
    $visits = $redis->incr('gs:visits');
}
echo "visits: $visits\n";

// 3. A hash.
$redis->hset('gs:user', 'name', 'ann');
$redis->hset('gs:user', 'age', '30');
printf("user: name=%s age=%s\n", $redis->hget('gs:user', 'name'), $redis->hget('gs:user', 'age'));

// 4. A list used as a queue: push at the end, pop from the front.
$redis->rpush('gs:jobs', ['resize-image', 'send-email', 'build-report']);
while (($job = $redis->lpop('gs:jobs')) !== null) {
    echo "job: $job\n";
}

// 5. A sorted set as a leaderboard.
$redis->zadd('gs:scores', ['amy' => 120, 'bob' => 95, 'cai' => 150]);
$rank = 1;
foreach ($redis->zrevrange('gs:scores', 0, 2, ['withscores' => true]) as $member => $score) {
    printf("%d. %s %d\n", $rank++, $member, (int) $score);
}

// 6. Pub/sub: a subscribed connection can do nothing else, so the loop gets its own client.
$loop = (new Client($params))->pubSubLoop();
$loop->subscribe('gs:news');
$loop->current(); // the subscribe confirmation
$redis->publish('gs:news', 'hello subscribers');
$loop->next();
$message = $loop->current();
if ($message === false || $message->kind !== 'message') {
    fwrite(STDERR, "no message received\n");
    exit(1);
}
echo "received: {$message->payload}\n";
$loop->stop();

// 7. Vector search. Predis has no vector-set methods, so send the commands
// directly with executeRaw.
$docs = [
    'reset-password' => ['0.9', '0.1', '0.0'],
    'shipping-times' => ['0.1', '0.9', '0.2'],
    'forgot-login' => ['0.8', '0.3', '0.1'],
];
foreach ($docs as $name => $vec) {
    $redis->executeRaw(['VADD', 'gs:docs', 'VALUES', '3', ...$vec, $name]);
}
$near = $redis->executeRaw(['VSIM', 'gs:docs', 'VALUES', '3', '0.85', '0.2', '0.0', 'COUNT', '2']);
echo 'nearest: ' . implode(', ', $near) . "\n";
```

## 5. Run it

```sh
export DISTCACHE_PASSWORD='your password'   # skip if the server has none
php main.php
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

No PHP on the machine? Run it with Docker (a server on the host is reached
as `host.docker.internal` from Docker Desktop, and a container is not a local
client, so the server needs a password; see
[passwords](README.md#5-passwords)):

```sh
docker run --rm -v "$PWD":/app -w /app composer:2 install
docker run --rm -v "$PWD":/app -w /app \
  -e DISTCACHE_ADDR=host.docker.internal:7390 -e DISTCACHE_PASSWORD \
  php:8.4-cli php main.php
```

## 6. What each step does

1. **String with expiry.** `setex` stores a value that expires after 30
   seconds. `ttl` returns the seconds left.
2. **Counter.** `incr` adds 1 and returns the new value. It is atomic, so many
   requests can count into the same key.
3. **Hash.** `hset` stores one field under a key. `hget` reads one field.
   `hgetall` returns an array.
4. **List as a queue.** `rpush` adds to the end, `lpop` removes from the
   front and returns `null` when the list is empty. To wait for work, use
   `blpop` with a timeout.
5. **Sorted set.** Each member has a score. `zrevrange 0 2` with
   `withscores` returns the top three, highest first, as `member => score`.
6. **Pub/sub.** A subscriber gets messages published while it is subscribed.
   Messages are not stored. The program reads the confirmation before it
   publishes.
7. **Vector search.** `VADD` adds a named vector to a vector set. `VSIM`
   returns the names closest to the query vector. Real embeddings have
   hundreds of dimensions; send them as binary with `FP32` instead of
   `VALUES`. See [the vector set notes](../internals/vector-sets.md).

## 7. Errors and connection pooling

**Errors.** Predis throws exceptions:

- `Predis\Connection\ConnectionException`: the server is not reachable.
- `Predis\Response\ServerException`: the server refused a command; the
  message is the server's reply, for example `NOAUTH Authentication required.`
  or `WRONGPASS ...`.

```php
try {
    $redis->ping();
} catch (Predis\Connection\ConnectionException $e) {
    fwrite(STDERR, "cannot reach DistCache: {$e->getMessage()}\n");
    exit(1);
}
```

**Pooling.** PHP starts fresh for each web request, so there is no shared
pool: each request opens its own connection and closes it at the end. Opening
one connection per request is cheap on the same network. To keep a connection
open between requests in PHP-FPM, pass `'persistent' => true` in the
parameters. A long-running PHP process (a worker or Swoole) should create one
`Client` and reuse it. Set `read_write_timeout` and `timeout` (seconds) so a
stuck network does not block forever. A Predis `Client` is not meant to be
shared between threads.

## 8. The matching example project

`examples/php` runs seven checks (ping, string with TTL, data types,
pipeline, MULTI/EXEC, Lua, pub/sub) with Predis 3.8.0 on PHP 8.4.

```sh
cd examples/php
composer install
php main.php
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

It exits with code 1 on the first failure. Use another server with
`DISTCACHE_ADDR=host:port`. This example does not send a password; use it
against a server on the same machine without one, or add a `'password'` entry
to its `$params`. Its README shows how to run it with Docker.
