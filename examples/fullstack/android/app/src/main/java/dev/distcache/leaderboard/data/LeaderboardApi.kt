// LeaderboardApi.kt: the backend-go JSON API as a Kotlin interface, so the
// ViewModel can be tested with a fake. HttpLeaderboardApi is the real one.
package dev.distcache.leaderboard.data

/**
 * A non-2xx answer from the API. [status] tells 401 (log in again), 429 (rate
 * limited, with [retryAfterSeconds] from the Retry-After header) and the rest
 * apart; [message] is the server's own "error" text.
 */
class ApiException(
    val status: Int,
    message: String,
    val retryAfterSeconds: Long? = null,
) : Exception(message)

/** The routes of backend-go/api.go. Every call throws [ApiException] or an IOException. */
interface LeaderboardApi {
    /** GET /api/me: the session's player name; 401 when not logged in. */
    suspend fun me(): String

    /** POST /api/login {"name"}: starts a session (the sid cookie) and returns the name. */
    suspend fun login(name: String): String

    /** POST /api/logout: ends the session and clears the cookie. */
    suspend fun logout()

    /** GET /api/leaderboard: top 10 and the viewer's row. */
    suspend fun leaderboard(): Leaderboard

    /** POST /api/score {"score"}: only the best score counts. */
    suspend fun submitScore(score: Long): ScoreResult

    /** GET /api/chat: the newest 50 messages, newest first. */
    suspend fun chat(): List<ChatMessage>

    /** POST /api/chat {"text"}: the stored message. */
    suspend fun sendChat(text: String): ChatMessage

    /** GET /api/status: what the footer shows. */
    suspend fun status(): ServerStatus
}
