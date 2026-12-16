# PHP example (Predis)

Runs a short tour of common Redis features against DistCache with
[Predis](https://github.com/predis/predis) 3.8.0 (pinned in `composer.lock`) on PHP 8.4.

The seven checks: ping and server info, string with TTL, hash/list/set/sorted set,
a pipeline of 100 INCRs in one round trip, MULTI/EXEC, a Lua EVAL, and a pub/sub round trip.
Keys use the `ex:php:` prefix and are deleted at the end.

## Prerequisites

A running DistCache server (default `localhost:7390`). Set `DISTCACHE_ADDR=host:port` to use another, and `DISTCACHE_PASSWORD` if the server has a password.

## Run with Docker (no local PHP)

```sh
cd examples/php
docker run --rm -v "$PWD":/app -w /app composer:2 install
docker run --rm -v "$PWD":/app -w /app -e DISTCACHE_ADDR=host.docker.internal:7390 \
  php:8.4-cli php main.php
```

`host.docker.internal` reaches a server on the host (Docker Desktop). The server must accept
non-loopback clients: set a password, or for a local test only start it with `--protected-mode no`.
On Linux add `--add-host=host.docker.internal:host-gateway` to the second command.

## Run natively

Needs PHP 8.4 and Composer.

```sh
cd examples/php
composer install
php main.php
```

## Expected output

```
OK ping
OK string+ttl
OK data types
OK pipeline
OK multi/exec
OK lua
OK pubsub
```

On a failure it prints `FAIL <step>: <error>` to stderr and exits 1.
