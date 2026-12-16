// Models.kt: the JSON shapes of backend-go's API (api.go, store.go), the same
// ones the React app declares in frontend-react/src/api.ts.
package dev.distcache.leaderboard.data

import kotlinx.serialization.Serializable
import kotlinx.serialization.json.Json

/** One leaderboard row. [rank] is 1-based. */
@Serializable
data class Entry(val rank: Long, val name: String, val score: Long)

/** GET /api/leaderboard: the top 10 and the viewer's own row (null when unranked or logged out). */
@Serializable
data class Leaderboard(val top: List<Entry> = emptyList(), val me: Entry? = null)

/** One chat line. [ts] is Unix milliseconds, taken from the stream ID. */
@Serializable
data class ChatMessage(val id: String, val name: String, val text: String, val ts: Long)

/** GET /api/status: one PING round trip and the versions from INFO server. */
@Serializable
data class ServerStatus(
    val server: String,
    val redisVersion: String = "",
    val distcacheVersion: String? = null,
    val pingMs: Double,
)

/** POST /api/score: the player's best score and rank after the submit. */
@Serializable
data class ScoreResult(val best: Long, val rank: Long)

/** The body of POST /api/login and the answer of login and GET /api/me. */
@Serializable
data class NameBody(val name: String)

/** The body of POST /api/score. */
@Serializable
data class ScoreBody(val score: Long)

/** The body of POST /api/chat. */
@Serializable
data class TextBody(val text: String)

/** Every non-2xx answer: {"error": "..."}. */
@Serializable
data class ErrorBody(val error: String = "")

/** The JSON settings every parser in the app uses: unknown fields are ignored. */
val ApiJson = Json { ignoreUnknownKeys = true }
