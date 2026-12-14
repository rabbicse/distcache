// JsonParsingTest.kt: the API models read the exact JSON backend-go writes
// (encoding/json of the structs in store.go and api.go).
package dev.distcache.leaderboard.data

import kotlinx.serialization.builtins.ListSerializer
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test

class JsonParsingTest {
    @Test
    fun leaderboardWithOwnRow() {
        val json = """{"top":[{"rank":1,"name":"bob","score":80},{"rank":2,"name":"ann","score":50}],"me":{"rank":2,"name":"ann","score":50}}"""
        val board = ApiJson.decodeFromString(Leaderboard.serializer(), json)
        assertEquals(listOf(Entry(1, "bob", 80), Entry(2, "ann", 50)), board.top)
        assertEquals(Entry(2, "ann", 50), board.me)
    }

    @Test
    fun leaderboardLoggedOutHasNullMe() {
        val board = ApiJson.decodeFromString(Leaderboard.serializer(), """{"top":[],"me":null}""")
        assertEquals(emptyList<Entry>(), board.top)
        assertNull(board.me)
    }

    @Test
    fun chatHistory() {
        val json = """[{"id":"1700000000001-0","name":"bob","text":"second","ts":1700000000001},""" +
            """{"id":"1700000000000-0","name":"ann","text":"first","ts":1700000000000}]"""
        val msgs = ApiJson.decodeFromString(ListSerializer(ChatMessage.serializer()), json)
        assertEquals(2, msgs.size)
        assertEquals(ChatMessage("1700000000001-0", "bob", "second", 1700000000001), msgs[0])
    }

    @Test
    fun statusFromDistCacheAndFromRedis() {
        val dc = ApiJson.decodeFromString(
            ServerStatus.serializer(),
            """{"server":"DistCache","redisVersion":"8.4.0","distcacheVersion":"2.1.0","pingMs":0.12}""",
        )
        assertEquals(ServerStatus("DistCache", "8.4.0", "2.1.0", 0.12), dc)
        // A real Redis has no distcache_version, and Go omits the empty field.
        val redis = ApiJson.decodeFromString(ServerStatus.serializer(), """{"server":"Redis","redisVersion":"8.4.0","pingMs":1}""")
        assertNull(redis.distcacheVersion)
        assertEquals(1.0, redis.pingMs, 0.0)
    }

    @Test
    fun unknownFieldsAreIgnored() {
        val r = ApiJson.decodeFromString(ScoreResult.serializer(), """{"best":120,"rank":3,"extra":true}""")
        assertEquals(ScoreResult(120, 3), r)
    }

    @Test
    fun errorBodyGivesTheServerMessage() {
        val e = HttpLeaderboardApi.errorFrom(429, """{"error":"slow down: try again in 7s"}""", "7", "Too Many Requests")
        assertEquals(429, e.status)
        assertEquals("slow down: try again in 7s", e.message)
        assertEquals(7L, e.retryAfterSeconds)
    }

    @Test
    fun errorWithoutJsonFallsBackToTheReason() {
        val e = HttpLeaderboardApi.errorFrom(502, "<html>bad gateway</html>", null, "Bad Gateway")
        assertEquals("Bad Gateway", e.message)
        assertNull(e.retryAfterSeconds)
        assertEquals("HTTP 503", HttpLeaderboardApi.errorFrom(503, "", null, "").message)
    }
}
