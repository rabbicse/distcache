// StreamEventParsingTest.kt: SSE events from /api/events become the right
// signals, and anything unexpected is dropped instead of crashing.
package dev.distcache.leaderboard.data

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test

class StreamEventParsingTest {
    @Test
    fun readyMeansConnected() {
        assertEquals(StreamSignal.Connected, parseStreamEvent("ready", "{}"))
    }

    @Test
    fun scoreEvent() {
        val s = parseStreamEvent("score", """{"type":"score","name":"ada","score":42}""")
        assertEquals(StreamSignal.Update(LiveEvent.Score("ada", 42)), s)
    }

    @Test
    fun chatEvent() {
        val data = """{"type":"chat","message":{"id":"1700000000000-0","name":"ada","text":"hi","ts":1700000000000}}"""
        val s = parseStreamEvent("chat", data)
        assertEquals(StreamSignal.Update(LiveEvent.Chat(ChatMessage("1700000000000-0", "ada", "hi", 1700000000000))), s)
    }

    @Test
    fun unknownTypesAndBadPayloadsAreIgnored() {
        assertNull(parseStreamEvent(null, "{}"))
        assertNull(parseStreamEvent("presence", """{"type":"presence"}"""))
        assertNull(parseStreamEvent("score", "not json"))
        assertNull(parseStreamEvent("chat", """{"type":"chat"}""")) // no message
        assertNull(parseStreamEvent("score", """{"type":"score"}""")) // no name
    }

    @Test
    fun backoffDoublesUpToTheCap() {
        val b = Backoff(initialMillis = 3_000, maxMillis = 30_000, jitter = 0.0)
        assertEquals(listOf(3_000L, 6_000L, 12_000L, 24_000L, 30_000L, 30_000L), (1..6).map(b::delayFor))
        assertEquals(30_000L, b.delayFor(1_000))
    }

    @Test
    fun backoffJitterStaysInRange() {
        val b = Backoff(initialMillis = 1_000, maxMillis = 1_000, jitter = 0.2)
        repeat(100) { assertEquals(true, b.delayFor(1) in 800L..1_200L) }
    }
}
