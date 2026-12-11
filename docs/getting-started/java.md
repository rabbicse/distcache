# Getting started with Java

This page connects a Java program to DistCache with
[Jedis](https://github.com/redis/jedis) and walks through the basic data
types. Read the [main getting-started page](README.md) first if you have no
server running yet. For Spring Boot see [spring-boot.md](spring-boot.md).

## 1. Prerequisites

- JDK 17 or newer (`java -version`).
- Maven 3.9 or newer (`mvn -version`).
- A running DistCache server on port 7390 ([start it](README.md#2-start-the-server)).
- The server password, if it has one ([passwords](README.md#5-passwords)).

## 2. Install the client library

Make a project folder and put this `pom.xml` in it. It adds Jedis 5.2.0 (the
version `examples/java` uses) and a plugin that runs the program.

```sh
mkdir -p distcache-java/src/main/java/dev/distcache/started
cd distcache-java
```

```xml
<?xml version="1.0" encoding="UTF-8"?>
<project xmlns="http://maven.apache.org/POM/4.0.0"
         xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance"
         xsi:schemaLocation="http://maven.apache.org/POM/4.0.0 http://maven.apache.org/xsd/maven-4.0.0.xsd">
  <modelVersion>4.0.0</modelVersion>
  <groupId>dev.distcache</groupId>
  <artifactId>distcache-started</artifactId>
  <version>1.0</version>
  <properties>
    <maven.compiler.release>17</maven.compiler.release>
    <project.build.sourceEncoding>UTF-8</project.build.sourceEncoding>
    <exec.mainClass>dev.distcache.started.Main</exec.mainClass>
  </properties>
  <dependencies>
    <dependency>
      <groupId>redis.clients</groupId>
      <artifactId>jedis</artifactId>
      <version>5.2.0</version>
    </dependency>
  </dependencies>
  <build>
    <plugins>
      <plugin>
        <groupId>org.codehaus.mojo</groupId>
        <artifactId>exec-maven-plugin</artifactId>
        <version>3.5.0</version>
      </plugin>
    </plugins>
  </build>
</project>
```

## 3. Connect

Three settings: the host, the port (7390) and the password. Read them from
environment variables so no password is written in code. Use a pool, so each
thread borrows a connection:

```java
JedisPool pool = new JedisPool(new JedisPoolConfig(), host, port, 2000, password);
try (Jedis r = pool.getResource()) {
    r.ping();
}
```

The number is the timeout in milliseconds. `password` may be `null` for a
server without one. `DISTCACHE_ADDR` (default `localhost:7390`) and
`DISTCACHE_PASSWORD` are the names used by all the example projects.

## 4. The program

Save this as `src/main/java/dev/distcache/started/Main.java`:

```java
package dev.distcache.started;

import static java.nio.charset.StandardCharsets.UTF_8;

import java.util.List;
import java.util.Map;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicReference;
import java.util.stream.Collectors;
import redis.clients.jedis.Jedis;
import redis.clients.jedis.JedisPool;
import redis.clients.jedis.JedisPoolConfig;
import redis.clients.jedis.JedisPubSub;
import redis.clients.jedis.resps.Tuple;
import redis.clients.jedis.commands.ProtocolCommand;

public final class Main {
  /** Jedis 5 has no vector-set methods, so VADD and VSIM are sent by name. */
  private static ProtocolCommand command(String name) {
    byte[] raw = name.getBytes(UTF_8);
    return () -> raw;
  }

  public static void main(String[] args) throws Exception {
    String[] addr = System.getenv().getOrDefault("DISTCACHE_ADDR", "localhost:7390").split(":");
    String host = addr[0];
    int port = addr.length > 1 ? Integer.parseInt(addr[1]) : 7390;
    String password = System.getenv("DISTCACHE_PASSWORD"); // null means no password

    try (JedisPool pool = new JedisPool(new JedisPoolConfig(), host, port, 2000, password);
        Jedis r = pool.getResource()) {
      System.out.println("ping: " + r.ping());

      // Start clean so the program can run again.
      r.del("gs:greeting", "gs:visits", "gs:user", "gs:jobs", "gs:scores", "gs:docs");

      // 1. A string that expires after 30 seconds.
      r.setex("gs:greeting", 30, "hello");
      System.out.println("greeting: " + r.get("gs:greeting") + " (expiry set: " + (r.ttl("gs:greeting") > 0) + ")");

      // 2. A counter.
      long visits = 0;
      for (int i = 0; i < 3; i++) visits = r.incr("gs:visits");
      System.out.println("visits: " + visits);

      // 3. A hash.
      r.hset("gs:user", Map.of("name", "ann", "age", "30"));
      System.out.println("user: name=" + r.hget("gs:user", "name") + " age=" + r.hget("gs:user", "age"));

      // 4. A list used as a queue: push at the end, pop from the front.
      r.rpush("gs:jobs", "resize-image", "send-email", "build-report");
      for (String job = r.lpop("gs:jobs"); job != null; job = r.lpop("gs:jobs")) {
        System.out.println("job: " + job);
      }

      // 5. A sorted set as a leaderboard.
      r.zadd("gs:scores", Map.of("amy", 120.0, "bob", 95.0, "cai", 150.0));
      int rank = 1;
      for (Tuple t : r.zrevrangeWithScores("gs:scores", 0, 2)) {
        System.out.println(rank++ + ". " + t.getElement() + " " + (long) t.getScore());
      }

      // 6. Pub/sub: a subscribed connection can do nothing else, so it runs on its own thread.
      CountDownLatch ready = new CountDownLatch(1);
      CountDownLatch got = new CountDownLatch(1);
      AtomicReference<String> received = new AtomicReference<>();
      JedisPubSub listener = new JedisPubSub() {
        @Override public void onSubscribe(String channel, int count) { ready.countDown(); }
        @Override public void onMessage(String channel, String message) {
          received.set(message);
          got.countDown();
          unsubscribe();
        }
      };
      Thread subscriber = new Thread(() -> {
        try (Jedis s = pool.getResource()) {
          s.subscribe(listener, "gs:news");
        }
      });
      subscriber.start();
      if (!ready.await(3, TimeUnit.SECONDS)) throw new IllegalStateException("subscribe timed out");
      r.publish("gs:news", "hello subscribers");
      if (!got.await(3, TimeUnit.SECONDS)) throw new IllegalStateException("no message received");
      System.out.println("received: " + received.get());
      subscriber.join(3000);

      // 7. Vector search.
      String[][] docs = {
        {"reset-password", "0.9", "0.1", "0.0"},
        {"shipping-times", "0.1", "0.9", "0.2"},
        {"forgot-login", "0.8", "0.3", "0.1"},
      };
      for (String[] d : docs) {
        r.sendCommand(command("VADD"), "gs:docs", "VALUES", "3", d[1], d[2], d[3], d[0]);
      }
      List<?> near = (List<?>) r.sendCommand(command("VSIM"), "gs:docs", "VALUES", "3", "0.85", "0.2", "0.0", "COUNT", "2");
      System.out.println("nearest: " + near.stream().map(o -> new String((byte[]) o, UTF_8)).collect(Collectors.joining(", ")));
    }
  }
}
```

## 5. Run it

```sh
export DISTCACHE_PASSWORD='your password'   # skip if the server has none
mvn -q compile exec:java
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

## 6. What each step does

1. **String with expiry.** `setex` stores a value that expires after 30
   seconds. `ttl` returns the seconds left.
2. **Counter.** `incr` adds 1 and returns the new value. It is atomic, so many
   programs can count into the same key.
3. **Hash.** `hset` with a map stores fields under one key. `hget` reads one
   field. `hgetAll` returns a map.
4. **List as a queue.** `rpush` adds to the end, `lpop` removes from the
   front and returns `null` when the list is empty. To wait for work, use
   `blpop(timeoutSeconds, key)`.
5. **Sorted set.** Each member has a score. `zrevrangeWithScores(key, 0, 2)`
   returns the top three, highest first.
6. **Pub/sub.** A subscriber gets messages published while it is subscribed.
   Messages are not stored. The program waits for `onSubscribe` before it
   publishes.
7. **Vector search.** `VADD` adds a named vector to a vector set. `VSIM`
   returns the names closest to the query vector. Real embeddings have
   hundreds of dimensions; send them as binary with `FP32` instead of
   `VALUES`. See [the vector set notes](../internals/vector-sets.md).

## 7. Errors and connection pooling

**Errors.** Jedis throws unchecked exceptions from `redis.clients.jedis.exceptions`:

- `JedisConnectionException`: the server is not reachable, or the connection
  dropped.
- `JedisAccessControlException` (a `JedisDataException`): the password is wrong
  or missing (`NOAUTH` or `WRONGPASS`).
- `JedisDataException`: the server refused a command; the message is the
  server's reply.

**Pooling.** A single `Jedis` object is **not** thread safe. Use one `JedisPool`
for the whole program and borrow a connection with `try (Jedis r =
pool.getResource())`. Closing the `Jedis` returns it to the pool. Size the pool
with `JedisPoolConfig.setMaxTotal(...)` (default 8), and set the timeout in the
`JedisPool` constructor so a stuck network does not block forever. A
subscription keeps its connection until `unsubscribe`, so give it a thread
and count it in `maxTotal`. `JedisPooled` is a shorter way to use a pool for
single commands; this page uses `JedisPool` so the subscription is explicit.

## 8. The matching example project

`examples/java` runs seven checks (ping, string with TTL, data types,
pipeline, MULTI/EXEC, Lua, pub/sub) with Jedis 5.2.0.

```sh
cd examples/java
mvn -q compile exec:java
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
against a server on the same machine without one, or build the client with
`new Jedis(HostAndPort, DefaultJedisClientConfig.builder().password(...).build())`.
