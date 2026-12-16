# Getting started with Spring Boot

This page shows how a Spring Boot 4.2 app uses DistCache as its method cache,
its HTTP session store, a leaderboard and a pub/sub channel, through Spring
Data Redis (which uses the Lettuce client). Read the
[main getting-started page](README.md) first if you have no server running
yet. For plain Java, see [java.md](java.md).

## 1. Prerequisites

- JDK 21 (`java -version`).
- Maven 3.9 or newer (`mvn -version`).
- A running DistCache server on port 7390 ([start it](README.md#2-start-the-server)).
- The server password, if it has one ([passwords](README.md#5-passwords)).

## 2. What the app does

| Feature | Spring piece | Keys in DistCache |
|---|---|---|
| Method caching | `@Cacheable` / `@CacheEvict` on `SlowService` (60 s expiry) | `ex:spring:cache::slow::<id>` |
| HTTP sessions | Spring Session Redis (`/session/hit` counts in the session) | `ex:spring:session:*` |
| Leaderboard | `StringRedisTemplate` sorted set | `ex:spring:leaderboard` |
| Pub/sub | `RedisMessageListenerContainer` | channel `ex:spring:events` |

## 3. Install the client library

Spring Boot brings Lettuce in through its Redis starter. Make a folder with
this `pom.xml`:

```xml
<project xmlns="http://maven.apache.org/POM/4.0.0" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance"
         xsi:schemaLocation="http://maven.apache.org/POM/4.0.0 https://maven.apache.org/xsd/maven-4.0.0.xsd">
  <modelVersion>4.0.0</modelVersion>
  <parent>
    <groupId>org.springframework.boot</groupId>
    <artifactId>spring-boot-starter-parent</artifactId>
    <version>4.2.0</version>
    <relativePath/>
  </parent>

  <groupId>dev.distcache.example</groupId>
  <artifactId>spring-boot-example</artifactId>
  <version>1.0.0</version>
  <name>distcache-spring-boot-example</name>

  <properties>
    <java.version>21</java.version>
  </properties>

  <dependencies>
    <dependency>
      <groupId>org.springframework.boot</groupId>
      <artifactId>spring-boot-starter-webmvc</artifactId>
    </dependency>
    <!-- Lettuce-backed RedisTemplate, StringRedisTemplate, RedisCacheManager -->
    <dependency>
      <groupId>org.springframework.boot</groupId>
      <artifactId>spring-boot-starter-data-redis</artifactId>
    </dependency>
    <dependency>
      <groupId>org.springframework.boot</groupId>
      <artifactId>spring-boot-starter-cache</artifactId>
    </dependency>
    <dependency>
      <groupId>org.springframework.boot</groupId>
      <artifactId>spring-boot-starter-session-data-redis</artifactId>
    </dependency>

  </dependencies>

  <build>
    <plugins>
      <plugin>
        <groupId>org.springframework.boot</groupId>
        <artifactId>spring-boot-maven-plugin</artifactId>
      </plugin>
    </plugins>
  </build>
</project>
```

The four starters are the web server, Redis (`RedisTemplate` and Lettuce), the
cache abstraction and Spring Session on Redis.

## 4. Connect

Put this in `src/main/resources/application.properties`. The password is
read from an environment variable, so it is not written in a file:

```properties
spring.data.redis.host=${DISTCACHE_HOST:localhost}
spring.data.redis.port=${DISTCACHE_PORT:7390}
spring.data.redis.password=${DISTCACHE_PASSWORD:}

spring.cache.type=redis
spring.cache.redis.key-prefix=ex:spring:cache::
spring.cache.redis.use-key-prefix=true
spring.cache.redis.time-to-live=60s

spring.session.data.redis.namespace=ex:spring:session
spring.session.timeout=10m
```

An empty password means none. (The example project instead sets
`spring.data.redis.url=redis://${DISTCACHE_ADDR:localhost:7390}`, which has
no room for a password; use host, port and password as above when the server
has one.)

## 5. The code

All files go in `src/main/java/dev/distcache/example/`.

`Application.java` turns caching on:

```java
package dev.distcache.example;

import org.springframework.boot.SpringApplication;
import org.springframework.boot.autoconfigure.SpringBootApplication;
import org.springframework.cache.annotation.EnableCaching;

/** Spring Boot app that uses DistCache for caching, sessions, a leaderboard and pub/sub. */
@SpringBootApplication
@EnableCaching
public class Application {
    public static void main(String[] args) {
        SpringApplication.run(Application.class, args);
    }
}
```

`SlowService.java` is a method that takes 300 ms. `@Cacheable` stores its
result in DistCache, so the second call is fast:

```java
package dev.distcache.example;

import java.util.concurrent.atomic.AtomicInteger;
import org.springframework.cache.annotation.CacheEvict;
import org.springframework.cache.annotation.Cacheable;
import org.springframework.stereotype.Service;

/** A deliberately slow lookup. @Cacheable stores the result in DistCache. */
@Service
public class SlowService {
    private final AtomicInteger calls = new AtomicInteger();

    @Cacheable("slow")
    public String compute(String id) {
        calls.incrementAndGet();
        try {
            Thread.sleep(300); // pretend to hit a database
        } catch (InterruptedException e) {
            Thread.currentThread().interrupt();
        }
        return "value-for-" + id;
    }

    @CacheEvict("slow")
    public void evict(String id) {}

    /** How many times the real method body ran (cache misses). */
    public int calls() {
        return calls.get();
    }
}
```

`Leaderboard.java` is a sorted set:

```java
package dev.distcache.example;

import java.util.List;
import org.springframework.data.redis.core.StringRedisTemplate;
import org.springframework.stereotype.Component;

/** Sorted-set leaderboard on top of RedisTemplate (ZINCRBY, ZREVRANGE WITHSCORES, ZREVRANK). */
@Component
public class Leaderboard {
    public static final String KEY = "ex:spring:leaderboard";

    public record Entry(String player, double score) {}

    private final StringRedisTemplate redis;

    public Leaderboard(StringRedisTemplate redis) {
        this.redis = redis;
    }

    public double add(String player, double points) {
        Double score = redis.opsForZSet().incrementScore(KEY, player, points);
        return score == null ? 0 : score;
    }

    public List<Entry> top(int n) {
        var tuples = redis.opsForZSet().reverseRangeWithScores(KEY, 0, n - 1);
        if (tuples == null) return List.of();
        return tuples.stream()
                .map(t -> new Entry(t.getValue(), t.getScore() == null ? 0 : t.getScore()))
                .toList();
    }

    /** Zero-based rank from the top, or -1 when the player is unknown. */
    public long rank(String player) {
        Long r = redis.opsForZSet().reverseRank(KEY, player);
        return r == null ? -1 : r;
    }
}
```

`Events.java` is pub/sub: a listener container subscribes to a channel and a
publisher sends to it:

```java
package dev.distcache.example;

import java.util.List;
import java.util.concurrent.CopyOnWriteArrayList;
import org.springframework.context.annotation.Bean;
import org.springframework.context.annotation.Configuration;
import org.springframework.data.redis.connection.RedisConnectionFactory;
import org.springframework.data.redis.core.StringRedisTemplate;
import org.springframework.data.redis.listener.ChannelTopic;
import org.springframework.data.redis.listener.RedisMessageListenerContainer;
import org.springframework.data.redis.listener.adapter.MessageListenerAdapter;
import org.springframework.data.redis.serializer.StringRedisSerializer;
import org.springframework.stereotype.Component;

/** Pub/sub: a RedisMessageListenerContainer delivers messages to Receiver. */
@Configuration
public class Events {
    public static final String CHANNEL = "ex:spring:events";

    @Bean
    RedisMessageListenerContainer listenerContainer(RedisConnectionFactory cf, Receiver receiver) {
        var container = new RedisMessageListenerContainer();
        container.setConnectionFactory(cf);
        var adapter = new MessageListenerAdapter(receiver, "onMessage");
        adapter.setSerializer(new StringRedisSerializer()); // payloads are plain strings, not JDK-serialized
        adapter.afterPropertiesSet();
        container.addMessageListener(adapter, new ChannelTopic(CHANNEL));
        return container;
    }

    @Component
    public static class Receiver {
        private final List<String> received = new CopyOnWriteArrayList<>();

        public void onMessage(String message) {
            received.add(message);
        }

        public List<String> received() {
            return received;
        }
    }

    @Component
    public static class Publisher {
        private final StringRedisTemplate redis;

        public Publisher(StringRedisTemplate redis) {
            this.redis = redis;
        }

        /** Returns the number of subscribers that got the message. */
        public long publish(String message) {
            Long n = redis.convertAndSend(CHANNEL, message);
            return n == null ? 0 : n;
        }
    }
}
```

`ApiController.java` exposes it all over HTTP:

```java
package dev.distcache.example;

import jakarta.servlet.http.HttpSession;
import java.util.List;
import java.util.Map;
import org.springframework.web.bind.annotation.*;

@RestController
public class ApiController {
    private final SlowService slow;
    private final Leaderboard leaderboard;
    private final Events.Publisher publisher;
    private final Events.Receiver receiver;

    public ApiController(SlowService slow, Leaderboard leaderboard, Events.Publisher publisher, Events.Receiver receiver) {
        this.slow = slow;
        this.leaderboard = leaderboard;
        this.publisher = publisher;
        this.receiver = receiver;
    }

    @GetMapping("/slow/{id}")
    public Map<String, Object> slow(@PathVariable String id) {
        long start = System.nanoTime();
        String value = slow.compute(id);
        return Map.of("value", value, "ms", (System.nanoTime() - start) / 1_000_000, "calls", slow.calls());
    }

    /** The counter lives in the HTTP session, which Spring Session stores in DistCache. */
    @GetMapping("/session/hit")
    public Map<String, Object> hit(HttpSession session) {
        Object old = session.getAttribute("hits");
        int n = (old == null ? 0 : (int) old) + 1;
        session.setAttribute("hits", n);
        return Map.of("hits", n, "sessionId", session.getId());
    }

    @PostMapping("/scores/{player}")
    public Map<String, Object> score(@PathVariable String player, @RequestParam double points) {
        return Map.of("player", player, "score", leaderboard.add(player, points));
    }

    @GetMapping("/leaderboard")
    public List<Leaderboard.Entry> top(@RequestParam(defaultValue = "10") int n) {
        return leaderboard.top(n);
    }

    @PostMapping("/publish")
    public Map<String, Object> publish(@RequestBody String message) {
        return Map.of("receivers", publisher.publish(message));
    }

    @GetMapping("/events")
    public List<String> events() {
        return receiver.received();
    }
}
```

## 6. Run it

```sh
export DISTCACHE_PASSWORD='your password'   # skip if the server has none
mvn spring-boot:run
```

Maven downloads dependencies, then Spring prints its banner and a line like
`Started Application in 3.1 seconds`. Leave it running. In another terminal:

1. **Method cache.** The first call takes about 300 ms, the second is fast and
   the `calls` counter stays at 1:

   ```sh
   curl localhost:8080/slow/a
   curl localhost:8080/slow/a
   ```

   ```json
   {"value":"value-for-a","ms":305,"calls":1}
   {"value":"value-for-a","ms":4,"calls":1}
   ```

   (The order of the JSON fields can differ, and so do the milliseconds.) The
   entry is in DistCache: `distcache-cli GET "ex:spring:cache::slow::a"`
   shows a binary value, and `TTL` on that key counts down from 60.
2. **Session.** Use a cookie file so the second request is the same session:

   ```sh
   curl -c jar -b jar localhost:8080/session/hit
   curl -c jar -b jar localhost:8080/session/hit
   ```

   ```json
   {"hits":1,"sessionId":"..."}
   {"hits":2,"sessionId":"..."}
   ```
3. **Leaderboard.**

   ```sh
   curl -X POST 'localhost:8080/scores/ann?points=10'
   curl -X POST 'localhost:8080/scores/bob?points=25'
   curl localhost:8080/leaderboard
   ```

   ```json
   {"player":"ann","score":10.0}
   {"player":"bob","score":25.0}
   [{"player":"bob","score":25.0},{"player":"ann","score":10.0}]
   ```
4. **Pub/sub.**

   ```sh
   curl -X POST -d hello localhost:8080/publish
   curl localhost:8080/events
   ```

   ```json
   {"receivers":1}
   ["hello"]
   ```

## 7. What each step does

1. `@Cacheable("slow")` wraps the method. Spring builds the key
   `ex:spring:cache::slow::<id>` and asks DistCache with `GET`. On a miss it
   runs the method and stores the result with `SET` and an expiry of 60 s.
   `@CacheEvict` removes the entry.
2. Spring Session replaces the servlet's session store. The session is a hash
   under `ex:spring:session:*`, so any instance of your app can read it.
3. `incrementScore` is `ZINCRBY`; `reverseRangeWithScores` is
   `ZREVRANGE ... WITHSCORES`. Scores add up per player.
4. `convertAndSend` is `PUBLISH`. The listener container holds one connection
   subscribed to the channel and calls `Receiver.onMessage`.
5. **Vector search.** Spring Data Redis has no vector-set API. Send the
   commands with `StringRedisTemplate.execute`:

   ```java
   Object added = redis.execute((RedisCallback<Object>) c ->
       c.execute("VADD", "gs:docs".getBytes(), "VALUES".getBytes(), "3".getBytes(),
           "0.9".getBytes(), "0.1".getBytes(), "0.0".getBytes(), "reset-password".getBytes()));
   Object nearest = redis.execute((RedisCallback<Object>) c ->
       c.execute("VSIM", "gs:docs".getBytes(), "VALUES".getBytes(), "3".getBytes(),
           "0.85".getBytes(), "0.2".getBytes(), "0.0".getBytes(), "COUNT".getBytes(), "2".getBytes()));
   ```

   `VSIM` returns a list of byte arrays holding the names. See
   [java.md](java.md) for the full vector search steps with Jedis and
   [the vector set notes](../internals/vector-sets.md).

## 8. Errors and connection pooling

**Errors.** Spring translates client errors into its own exceptions:
`RedisConnectionFailureException` when the server is not reachable (also at
startup, when the app first uses Redis) and `RedisSystemException` or
`InvalidDataAccessApiUsageException` for refused commands. A missing or wrong
password shows as `NOAUTH Authentication required.` or `WRONGPASS ...` in
the message, usually at the first request. For caching, add a
`CacheErrorHandler` if a cache outage should not fail requests.

**Pooling.** Lettuce shares one connection among all threads, so you need no
pool for normal use. Spring Session and `@Cacheable` use that connection.
Pub/sub uses its own. To use a pool (for transactions or blocking commands),
add `org.apache.commons:commons-pool2` and set
`spring.data.redis.lettuce.pool.enabled=true`.
Set `spring.data.redis.timeout=2s` so a stuck network fails quickly.

## 9. The matching example project

`examples/spring-boot` is this app with a test. It reads
`DISTCACHE_ADDR` and, when the server has a password, `DISTCACHE_PASSWORD`.

```sh
cd examples/spring-boot
export DISTCACHE_ADDR=localhost:7390   # the default
mvn spring-boot:run
```

Run the checks with `mvn test`. `DistCacheIntegrationTest` starts the app on a
random port and checks each feature against the live server. It fails, and
does not skip, when the server is unreachable. Expect Maven to end with
`BUILD SUCCESS`. Its README notes that Lettuce sends one `CLIENT
MAINT_NOTIFICATIONS` command after `HELLO 3` that the server refuses with an
error, which Lettuce ignores, as it does with Redis 8.4.
