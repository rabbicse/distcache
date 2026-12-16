# Spring Boot with DistCache

A small Spring Boot 4.2 app (Java 21, Maven) that uses DistCache through Spring Data Redis (Lettuce) the way a normal Redis app would:

| Feature | Spring piece | Keys in DistCache |
|---|---|---|
| Method caching | `@Cacheable` / `@CacheEvict` on `SlowService` (60 s TTL) | `ex:spring:cache::slow::<id>` |
| HTTP sessions | Spring Session Redis (`/session/hit` counts in the session) | `ex:spring:session:*` |
| Leaderboard | `StringRedisTemplate` sorted set (`ZINCRBY`, `ZREVRANGE WITHSCORES`, `ZREVRANK`) | `ex:spring:leaderboard` |
| Pub/sub | `RedisMessageListenerContainer` + `MessageListenerAdapter` | channel `ex:spring:events` |

## Prerequisites

Java 21, Maven 3.9+, and a DistCache server (`make build && ./bin/distcache-server`).

## Run

```sh
export DISTCACHE_ADDR=localhost:7390   # default
export DISTCACHE_PASSWORD=...          # only if the server has a password
mvn spring-boot:run
curl localhost:8080/slow/a             # about 300 ms, then fast
curl -c jar -b jar localhost:8080/session/hit
curl -X POST 'localhost:8080/scores/ann?points=10'
curl localhost:8080/leaderboard
curl -X POST -d hello localhost:8080/publish; curl localhost:8080/events
```

## Test

```sh
DISTCACHE_ADDR=localhost:7390 mvn test
```

`DistCacheIntegrationTest` starts the app on a random port and checks each feature against the live server: cache hit and eviction (with TTL), a session that survives two real HTTP requests and is stored in DistCache, leaderboard order and rank, and a pub/sub message reaching the listener. If the server is unreachable the test fails; it is never skipped. The test deletes the `ex:spring:*` keys it created.

## Known gaps

None that break a feature. Lettuce 7.8 sends `CLIENT MAINT_NOTIFICATIONS on moving-endpoint-type internal-ip` after `HELLO 3`; DistCache answers `ERR unknown subcommand 'MAINT_NOTIFICATIONS'. Try CLIENT HELP.` (real Redis 8.4.8 gives the identical reply) and Lettuce carries on. Spring Data Redis 4 writes and evicts cache entries (`SET`, `UNLINK`) on a separate connection, so a read right after a `@Cacheable` miss or `@CacheEvict` can briefly still see the old state (client behavior, not specific to DistCache); the test waits for each.
