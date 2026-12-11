# Getting started with Kotlin

This page connects a Kotlin program to DistCache with
[Lettuce](https://lettuce.io) and its coroutines API, and walks through the
basic data types. Read the [main getting-started page](README.md) first if you
have no server running yet.

## 1. Prerequisites

- JDK 21 (`java -version`).
- Gradle 9 (`gradle --version`), or the Gradle wrapper files from
  `examples/kotlin` (copy `gradlew`, `gradlew.bat` and the `gradle` folder into
  your project and use `./gradlew` instead of `gradle`).
- A running DistCache server on port 7390 ([start it](README.md#2-start-the-server)).
- The server password, if it has one ([passwords](README.md#5-passwords)).

## 2. Install the client library

Make a project folder with these files. The versions are those of
`examples/kotlin`: Lettuce 7.9.0, kotlinx-coroutines 1.11.0 and Kotlin 2.5.0.

```sh
mkdir -p distcache-kotlin/src/main/kotlin
cd distcache-kotlin
```

`settings.gradle.kts`:

```kotlin
rootProject.name = "distcache-kotlin-started"
```

`build.gradle.kts`:

```kotlin
plugins {
    kotlin("jvm") version "2.5.0"
    application
}

repositories {
    mavenCentral()
}

dependencies {
    implementation("io.lettuce:lettuce-core:7.9.0.RELEASE")
    implementation("org.jetbrains.kotlinx:kotlinx-coroutines-core:1.11.0")
    implementation("org.jetbrains.kotlinx:kotlinx-coroutines-reactive:1.11.0")
}

kotlin {
    jvmToolchain(21)
}

application {
    mainClass.set("MainKt")
}
```

## 3. Connect

Three settings: the host, the port (7390) and the password. Read them from
environment variables so no password is written in code.

```kotlin
val uri = RedisURI.builder()
    .withHost("localhost")
    .withPort(7390)
    .apply { if (!password.isNullOrEmpty()) withPassword(password) }
    .build()
val client = RedisClient.create(uri)
val connection = client.connect()
val redis = connection.coroutines()   // suspend functions
```

`DISTCACHE_ADDR` (default `localhost:7390`) and `DISTCACHE_PASSWORD` are the
names used by all the example projects.

## 4. The program

Save this as `src/main/kotlin/Main.kt`:

```kotlin
import io.lettuce.core.ExperimentalLettuceCoroutinesApi
import io.lettuce.core.RedisClient
import io.lettuce.core.RedisURI
import io.lettuce.core.SetArgs
import io.lettuce.core.api.coroutines
import io.lettuce.core.codec.StringCodec
import io.lettuce.core.output.ArrayOutput
import io.lettuce.core.output.IntegerOutput
import io.lettuce.core.protocol.CommandArgs
import io.lettuce.core.protocol.ProtocolKeyword
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.async
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.toList
import kotlinx.coroutines.reactive.asFlow
import kotlinx.coroutines.reactive.awaitFirstOrNull
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout

/** Lettuce has no vector-set methods here, so VADD and VSIM are sent by name. */
private fun keyword(name: String) = object : ProtocolKeyword {
    override fun getBytes(): ByteArray = name.toByteArray()
    override fun name(): String = name
}

@OptIn(ExperimentalLettuceCoroutinesApi::class)
fun main() = runBlocking {
    val addr = System.getenv("DISTCACHE_ADDR")?.takeIf { it.isNotEmpty() } ?: "localhost:7390"
    val password = System.getenv("DISTCACHE_PASSWORD")
    val host = addr.substringBefore(':')
    val port = addr.substringAfter(':', "7390").toInt()

    val uri = RedisURI.builder()
        .withHost(host)
        .withPort(port)
        .apply { if (!password.isNullOrEmpty()) withPassword(password) }
        .build()
    val client = RedisClient.create(uri)
    val connection = client.connect()
    val redis = connection.coroutines()

    try {
        println("ping: ${redis.ping()}")

        // Start clean so the program can run again.
        redis.del("gs:greeting", "gs:visits", "gs:user", "gs:jobs", "gs:scores", "gs:docs")

        // 1. A string that expires after 30 seconds.
        redis.set("gs:greeting", "hello", SetArgs.Builder.ex(30))
        println("greeting: ${redis.get("gs:greeting")} (expiry set: ${(redis.ttl("gs:greeting") ?: -1) > 0})")

        // 2. A counter.
        var visits = 0L
        repeat(3) { visits = redis.incr("gs:visits") ?: 0L }
        println("visits: $visits")

        // 3. A hash.
        redis.hset("gs:user", mapOf("name" to "ann", "age" to "30"))
        println("user: name=${redis.hget("gs:user", "name")} age=${redis.hget("gs:user", "age")}")

        // 4. A list used as a queue: push at the end, pop from the front.
        redis.rpush("gs:jobs", "resize-image", "send-email", "build-report")
        while (true) {
            val job = redis.lpop("gs:jobs") ?: break
            println("job: $job")
        }

        // 5. A sorted set as a leaderboard.
        redis.zadd("gs:scores", 120.0, "amy")
        redis.zadd("gs:scores", 95.0, "bob")
        redis.zadd("gs:scores", 150.0, "cai")
        redis.zrevrangeWithScores("gs:scores", 0, 2).toList().forEachIndexed { i, entry ->
            println("${i + 1}. ${entry.value} ${entry.score.toLong()}")
        }

        // 6. Pub/sub: a subscribed connection is dedicated to it, so use a second one.
        val subConnection = client.connectPubSub()
        try {
            val reactive = subConnection.reactive()
            reactive.subscribe("gs:news").awaitFirstOrNull()
            // The message stream is hot: start collecting before publishing.
            val message = withTimeout(5_000) {
                val received = async(start = CoroutineStart.UNDISPATCHED) {
                    reactive.observeChannels().asFlow().first()
                }
                redis.publish("gs:news", "hello subscribers")
                received.await()
            }
            println("received: ${message.message}")
        } finally {
            subConnection.close()
        }

        // 7. Vector search.
        val docs = mapOf(
            "reset-password" to listOf("0.9", "0.1", "0.0"),
            "shipping-times" to listOf("0.1", "0.9", "0.2"),
            "forgot-login" to listOf("0.8", "0.3", "0.1"),
        )
        for ((name, vec) in docs) {
            val args = CommandArgs(StringCodec.UTF8).addKey("gs:docs").add("VALUES").add("3")
            vec.forEach { args.add(it) }
            args.add(name)
            redis.dispatch(keyword("VADD"), IntegerOutput(StringCodec.UTF8), args)
        }
        val simArgs = CommandArgs(StringCodec.UTF8).addKey("gs:docs").add("VALUES").add("3")
            .add("0.85").add("0.2").add("0.0").add("COUNT").add("2")
        val near = redis.dispatch(keyword("VSIM"), ArrayOutput(StringCodec.UTF8), simArgs)
        println("nearest: ${near?.joinToString(", ")}")
    } finally {
        connection.close()
        client.shutdown()
    }
}
```

## 5. Run it

```sh
export DISTCACHE_PASSWORD='your password'   # skip if the server has none
gradle run --quiet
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

Lettuce may print an SLF4J or Netty warning first. It does not matter.

## 6. What each step does

1. **String with expiry.** `SetArgs.Builder.ex(30)` makes the key expire after
   30 seconds. `ttl` returns the seconds left.
2. **Counter.** `incr` adds 1 and returns the new value. It is atomic, so many
   programs can count into the same key.
3. **Hash.** `hset` with a map stores fields under one key. `hget` reads one
   field.
4. **List as a queue.** `rpush` adds to the end, `lpop` removes from the
   front and returns `null` when the list is empty.
5. **Sorted set.** Each member has a score. `zrevrangeWithScores(key, 0, 2)`
   returns the top three, highest first, as a `Flow`.
6. **Pub/sub.** A subscriber gets messages published while it is subscribed.
   Messages are not stored. The program starts listening before it publishes.
7. **Vector search.** `VADD` adds a named vector to a vector set. `VSIM`
   returns the names closest to the query vector. Real embeddings have
   hundreds of dimensions; send them as binary with `FP32` instead of
   `VALUES`. See [the vector set notes](../internals/vector-sets.md). The
   program sends the two commands with `dispatch`, because it builds the
   command by name.

## 7. Errors and connection pooling

**Errors.** Lettuce throws:

- `RedisConnectionException`: the server is not reachable (the message names
  the address). With a wrong or missing password the connection fails at
  `connect()`, with a message that contains `NOAUTH` or `WRONGPASS`.
- `RedisCommandExecutionException`: the server refused a command; the message is
  the server's reply.
- `RedisCommandTimeoutException`: no reply in time (default 60 seconds; set
  `RedisURI.Builder.withTimeout(Duration)`).

Use ordinary `try`/`catch` around suspend calls.

**Pooling.** A Lettuce connection is thread safe and sends many commands at
once, so one connection serves a whole program. You do not need a pool for
normal commands. Share one `RedisClient` and one connection. Use a separate
connection for pub/sub (as the program does) and for blocking commands such
as `blpop`. Lettuce reconnects by itself when the connection drops.
For many transactions or other connection-bound work, add a pool with
`ConnectionPoolSupport` from Lettuce and Apache Commons Pool.

## 8. The matching example project

`examples/kotlin` runs seven checks (ping, string with TTL, data types,
pipeline, MULTI/EXEC, Lua, pub/sub) with Lettuce 7.9.0.

```sh
cd examples/kotlin
./gradlew run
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

It exits with a non-zero code on the first failure. Use another server with
`DISTCACHE_ADDR=host:port`. This example does not send a password; use it
against a server on the same machine without one, or use a `RedisURI` with
`withPassword` as shown above.
