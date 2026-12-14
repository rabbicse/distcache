// Backoff.kt: how long to wait before reopening the event stream.
package dev.distcache.leaderboard.data

import kotlin.random.Random

/**
 * Exponential backoff with jitter. The first retry waits [initialMillis]
 * (3 s, the "retry: 3000" backend-go sends to browsers), each further failure
 * doubles it up to [maxMillis], and every delay is spread by +-[jitter] so
 * many phones do not reconnect in step after a server restart.
 */
class Backoff(
    private val initialMillis: Long = 3_000,
    private val maxMillis: Long = 30_000,
    private val jitter: Double = 0.2,
    private val random: Random = Random.Default,
) {
    /** The delay before retry number [attempt] (1 for the first retry). */
    fun delayFor(attempt: Int): Long {
        val shift = (attempt - 1).coerceIn(0, 20)
        val base = (initialMillis shl shift).coerceAtMost(maxMillis)
        val spread = 1 + jitter * (random.nextDouble() * 2 - 1)
        return (base * spread).toLong().coerceAtLeast(0)
    }
}
