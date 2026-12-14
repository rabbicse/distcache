// LiveEvents.kt: what the /api/events Server-Sent Events stream delivers, and
// the parser that turns one SSE event into it. backend-go sends "ready" once
// the DistCache SUBSCRIBE is live, then "score" and "chat" events whose data
// is the pub/sub payload as is.
package dev.distcache.leaderboard.data

import kotlinx.coroutines.flow.Flow
import kotlinx.serialization.Serializable

/** One update pushed by the server. */
sealed interface LiveEvent {
    /** Someone's best score changed; the board is refetched to get the order and our own rank. */
    data class Score(val name: String, val score: Long) : LiveEvent

    /** A new chat line. */
    data class Chat(val message: ChatMessage) : LiveEvent
}

/** What the stream reports to the app: connection changes and events. */
sealed interface StreamSignal {
    /** The server confirmed the subscription ("ready"); updates flow from here on. */
    data object Connected : StreamSignal

    /** The stream dropped or could not open; the next attempt starts in [retryInMillis]. */
    data class Disconnected(val retryInMillis: Long) : StreamSignal

    /** A live update. */
    data class Update(val event: LiveEvent) : StreamSignal
}

/** A source of [StreamSignal]s that reconnects by itself; collect to listen, cancel to stop. */
fun interface LiveEvents {
    fun stream(): Flow<StreamSignal>
}

/** The pub/sub payload (backend-go store.go Event): {"type", "name", "score", "message"}. */
@Serializable
private data class EventPayload(
    val type: String,
    val name: String? = null,
    val score: Long = 0,
    val message: ChatMessage? = null,
)

/**
 * Turns one SSE event into a signal: "ready" is [StreamSignal.Connected],
 * "score" and "chat" are updates. Unknown types, keep-alives and payloads that
 * do not parse give null, so a newer server cannot break an older app.
 */
fun parseStreamEvent(type: String?, data: String): StreamSignal? {
    if (type == "ready") return StreamSignal.Connected
    if (type != "score" && type != "chat") return null
    val payload = runCatching { ApiJson.decodeFromString(EventPayload.serializer(), data) }.getOrNull() ?: return null
    val event = when (payload.type) {
        "score" -> payload.name?.let { LiveEvent.Score(it, payload.score) }
        "chat" -> payload.message?.let { LiveEvent.Chat(it) }
        else -> null
    }
    return event?.let { StreamSignal.Update(it) }
}
