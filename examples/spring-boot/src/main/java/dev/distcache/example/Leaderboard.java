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
