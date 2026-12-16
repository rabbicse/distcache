# Kotlin (Lettuce with coroutines)

Runs the seven DistCache client checks (ping, string with TTL, data types,
pipeline, MULTI/EXEC, Lua, pub/sub) using Lettuce 7.9.0 and its Kotlin
coroutines API. The build is Gradle (Kotlin DSL) with the Kotlin 2.5.0 plugin,
for JVM 21.

How the client maps to each check:

- Most commands use `connection.coroutines()` (suspend functions and `Flow`).
- Pipeline: auto-flush off, queue 100 `incr` calls on the async API, flush once.
- MULTI/EXEC: the async API, because inside MULTI the replies only arrive at EXEC.
- Pub/Sub: a separate pub/sub connection, read through `observeChannels()` as a `Flow`.

## Prerequisites

- JDK 21
- A running DistCache server: `make build && ./bin/distcache-server`

The Gradle wrapper (9.9.3) is included.

## Run

```sh
cd examples/kotlin
./gradlew run
# another address:
DISTCACHE_ADDR=127.0.0.1:6401 ./gradlew run
```

Set `DISTCACHE_PASSWORD` if the server has a password.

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

The ping step also writes the server version to stderr. Lettuce may log an
SLF4J or Netty warning on macOS; it does not affect the result. A failure
prints `FAIL <step>: <error>` and exits with code 1. Keys are prefixed
`ex:kt:` and deleted at the end.
