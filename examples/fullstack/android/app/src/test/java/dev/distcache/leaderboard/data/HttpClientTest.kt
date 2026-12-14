// HttpClientTest.kt: HttpLeaderboardApi and SseLiveEvents against a local
// MockWebServer that answers like backend-go: the routes and bodies sent, the
// sid cookie kept and deleted, 429 with Retry-After, and the event stream
// reopened after it drops.
package dev.distcache.leaderboard.data

import kotlinx.coroutines.flow.take
import kotlinx.coroutines.flow.toList
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import mockwebserver3.MockResponse
import mockwebserver3.MockWebServer
import okhttp3.OkHttpClient
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Before
import org.junit.Test

class HttpClientTest {
    private val server = MockWebServer()
    private lateinit var client: OkHttpClient
    private lateinit var api: HttpLeaderboardApi

    @Before
    fun setUp() {
        server.start()
        val base = server.url("/")
        client = OkHttpClient.Builder().cookieJar(SessionCookieJar(base)).build()
        api = HttpLeaderboardApi(client, base)
    }

    @After
    fun tearDown() {
        server.close()
    }

    private fun json(body: String, code: Int = 200, vararg headers: Pair<String, String>): MockResponse {
        val b = MockResponse.Builder().code(code).addHeader("Content-Type", "application/json").body(body)
        headers.forEach { (k, v) -> b.addHeader(k, v) }
        return b.build()
    }

    @Test
    fun loginKeepsTheSessionCookieAndLogoutDeletesIt() = runBlocking {
        server.enqueue(json("""{"name":"ada"}""", 200, "Set-Cookie" to "sid=abc123; Path=/; Max-Age=86400; HttpOnly; SameSite=Lax"))
        server.enqueue(json("""{"name":"ada"}"""))
        server.enqueue(MockResponse.Builder().code(204).addHeader("Set-Cookie", "sid=; Path=/; Max-Age=0; HttpOnly; SameSite=Lax").build())
        server.enqueue(json("""{"error":"log in first"}""", 401))

        assertEquals("ada", api.login("ada"))
        val login = server.takeRequest()
        assertEquals("POST", login.method)
        assertEquals("/api/login", login.url.encodedPath)
        assertEquals("""{"name":"ada"}""", login.body?.utf8())
        assertTrue(login.headers["Content-Type"]!!.startsWith("application/json"))

        assertEquals("ada", api.me())
        assertEquals("sid=abc123", server.takeRequest().headers["Cookie"])

        api.logout()
        val logout = server.takeRequest()
        assertEquals("POST", logout.method)
        assertEquals("/api/logout", logout.url.encodedPath)

        try {
            api.me()
            fail("expected 401")
        } catch (e: ApiException) {
            assertEquals(401, e.status)
            assertEquals("log in first", e.message)
        }
        assertNull(server.takeRequest().headers["Cookie"])
    }

    @Test
    fun scoreAndChatSendTheReactAppsBodies() = runBlocking {
        server.enqueue(json("""{"best":120,"rank":2}"""))
        server.enqueue(json("""{"id":"1-0","name":"ada","text":"hi","ts":1}"""))

        assertEquals(ScoreResult(120, 2), api.submitScore(120))
        val score = server.takeRequest()
        assertEquals("/api/score", score.url.encodedPath)
        assertEquals("""{"score":120}""", score.body?.utf8())

        assertEquals(ChatMessage("1-0", "ada", "hi", 1), api.sendChat("hi"))
        val chat = server.takeRequest()
        assertEquals("/api/chat", chat.url.encodedPath)
        assertEquals("""{"text":"hi"}""", chat.body?.utf8())
    }

    @Test
    fun rateLimitedAnswerCarriesRetryAfter() = runBlocking {
        server.enqueue(json("""{"error":"slow down: try again in 7s"}""", 429, "Retry-After" to "7"))
        try {
            api.sendChat("spam")
            fail("expected 429")
        } catch (e: ApiException) {
            assertEquals(429, e.status)
            assertEquals(7L, e.retryAfterSeconds)
        }
    }

    @Test
    fun eventStreamDeliversEventsAndReconnects() = runBlocking {
        val first = "retry: 3000\nevent: ready\ndata: {}\n\n" +
            ": ping\n\n" +
            "event: score\ndata: {\"type\":\"score\",\"name\":\"ada\",\"score\":42}\n\n" +
            "event: chat\ndata: {\"type\":\"chat\",\"message\":{\"id\":\"1-0\",\"name\":\"ada\",\"text\":\"hi\",\"ts\":1}}\n\n"
        server.enqueue(MockResponse.Builder().addHeader("Content-Type", "text/event-stream").body(first).build())
        server.enqueue(MockResponse.Builder().code(503).build())
        server.enqueue(MockResponse.Builder().addHeader("Content-Type", "text/event-stream").body("event: ready\ndata: {}\n\n").build())

        val events = SseLiveEvents(client, server.url("/"), Backoff(initialMillis = 10, maxMillis = 40, jitter = 0.0))
        val signals = withTimeout(10_000) { events.stream().take(7).toList() }

        assertEquals(
            listOf(
                StreamSignal.Connected,
                StreamSignal.Update(LiveEvent.Score("ada", 42)),
                StreamSignal.Update(LiveEvent.Chat(ChatMessage("1-0", "ada", "hi", 1))),
                StreamSignal.Disconnected(10), // the server ended the stream
                StreamSignal.Disconnected(20), // 503: the backoff doubles
                StreamSignal.Connected, // back, so the next drop starts again at 10 ms
                StreamSignal.Disconnected(10),
            ),
            signals,
        )
        assertEquals("/api/events", server.takeRequest().url.encodedPath)
        assertEquals("text/event-stream", server.takeRequest().headers["Accept"])
    }
}
