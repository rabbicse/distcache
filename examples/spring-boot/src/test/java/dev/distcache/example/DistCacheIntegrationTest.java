package dev.distcache.example;

import static org.assertj.core.api.Assertions.assertThat;

import java.net.CookieManager;
import java.net.URI;
import java.net.http.HttpClient;
import java.net.http.HttpRequest;
import java.net.http.HttpResponse;
import java.time.Duration;
import java.util.List;
import java.util.Set;
import org.junit.jupiter.api.AfterEach;
import org.junit.jupiter.api.Test;
import org.springframework.beans.factory.annotation.Autowired;
import org.springframework.boot.test.context.SpringBootTest;
import org.springframework.boot.test.web.server.LocalServerPort;
import org.springframework.data.redis.core.StringRedisTemplate;

/**
 * Runs against a real DistCache server at DISTCACHE_ADDR (default localhost:7390),
 * authenticating with DISTCACHE_PASSWORD when it is set.
 * There is no skip: if the server is unreachable the tests fail.
 */
@SpringBootTest(webEnvironment = SpringBootTest.WebEnvironment.RANDOM_PORT)
class DistCacheIntegrationTest {
    @Autowired StringRedisTemplate redis;
    @Autowired SlowService slow;
    @Autowired Leaderboard leaderboard;
    @Autowired Events.Publisher publisher;
    @Autowired Events.Receiver receiver;
    @LocalServerPort int port;

    @AfterEach
    void cleanup() {
        Set<String> keys = redis.keys("ex:spring:*");
        if (keys != null && !keys.isEmpty()) redis.delete(keys);
    }

    private static void waitFor(java.util.function.Supplier<Boolean> cond, boolean expected) throws InterruptedException {
        long deadline = System.nanoTime() + Duration.ofSeconds(5).toNanos();
        while (cond.get() != expected && System.nanoTime() < deadline) Thread.sleep(20);
    }

    @Test
    void serverAnswersPing() {
        String pong = redis.execute((org.springframework.data.redis.core.RedisCallback<String>) c -> c.ping());
        assertThat(pong).isEqualTo("PONG");
    }

    @Test
    void cacheableHitsDistCacheOnSecondCall() throws Exception {
        int before = slow.calls();
        assertThat(slow.compute("a")).isEqualTo("value-for-a");
        // Spring Data Redis 4 writes the cache entry on a separate connection; wait until it lands.
        waitFor(() -> redis.hasKey("ex:spring:cache::slow::a"), true);
        assertThat(slow.compute("a")).isEqualTo("value-for-a");
        assertThat(slow.calls() - before).isEqualTo(1);
        // The entry is a real key with a TTL.
        assertThat(redis.hasKey("ex:spring:cache::slow::a")).isTrue();
        assertThat(redis.getExpire("ex:spring:cache::slow::a")).isBetween(1L, 60L);
        slow.evict("a");
        waitFor(() -> redis.hasKey("ex:spring:cache::slow::a"), false); // eviction (UNLINK) is also asynchronous
        assertThat(redis.hasKey("ex:spring:cache::slow::a")).isFalse();
    }

    @Test
    void sessionIsStoredInDistCacheAndSurvivesRequests() throws Exception {
        // Real HTTP, so Spring Session's filter runs and the JSESSION/SESSION cookie round-trips.
        HttpClient http = HttpClient.newBuilder().cookieHandler(new CookieManager()).build();
        URI uri = URI.create("http://localhost:" + port + "/session/hit");
        HttpRequest req = HttpRequest.newBuilder(uri).build();
        assertThat(http.send(req, HttpResponse.BodyHandlers.ofString()).body()).contains("\"hits\":1");
        assertThat(http.send(req, HttpResponse.BodyHandlers.ofString()).body()).contains("\"hits\":2");
        assertThat(redis.keys("ex:spring:session:sessions:*")).isNotEmpty();
    }

    @Test
    void leaderboardOrdersByScore() {
        leaderboard.add("ann", 10);
        leaderboard.add("bob", 30);
        leaderboard.add("cy", 20);
        leaderboard.add("ann", 25);
        List<Leaderboard.Entry> top = leaderboard.top(3);
        assertThat(top).extracting(Leaderboard.Entry::player).containsExactly("ann", "bob", "cy");
        assertThat(top.get(0).score()).isEqualTo(35.0);
        assertThat(leaderboard.rank("cy")).isEqualTo(2);
        assertThat(leaderboard.rank("nobody")).isEqualTo(-1);
    }

    @Test
    void pubSubDeliversToListenerContainer() throws Exception {
        long deadline = System.nanoTime() + Duration.ofSeconds(5).toNanos();
        long receivers = 0;
        // The container subscribes asynchronously; retry until PUBLISH reports a subscriber.
        while (receivers == 0 && System.nanoTime() < deadline) {
            receivers = publisher.publish("hello");
            if (receivers == 0) Thread.sleep(50);
        }
        assertThat(receivers).isEqualTo(1);
        while (!receiver.received().contains("hello") && System.nanoTime() < deadline) Thread.sleep(25);
        assertThat(receiver.received()).contains("hello");
    }
}
