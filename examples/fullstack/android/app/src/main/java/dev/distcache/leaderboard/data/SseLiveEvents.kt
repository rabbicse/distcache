// SseLiveEvents.kt: GET /api/events over okhttp-sse. A browser's EventSource
// reconnects by itself; OkHttp's does not, so this loop reopens the stream
// with backoff whenever it drops.
package dev.distcache.leaderboard.data

import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.channels.awaitClose
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.buffer
import kotlinx.coroutines.flow.callbackFlow
import kotlinx.coroutines.flow.flow
import okhttp3.HttpUrl
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.Response
import okhttp3.sse.EventSource
import okhttp3.sse.EventSourceListener
import okhttp3.sse.EventSources
import java.io.IOException

/**
 * [client] should have a read timeout a few times longer than backend-go's
 * 15 s keep-alive comment, so a dead connection is noticed and replaced.
 */
class SseLiveEvents(
    private val client: OkHttpClient,
    baseUrl: HttpUrl,
    private val backoff: Backoff = Backoff(),
) : LiveEvents {
    private val url = baseUrl.resolve("api/events") ?: error("bad base URL $baseUrl")

    override fun stream(): Flow<StreamSignal> = flow {
        var failures = 0
        while (true) {
            try {
                connectOnce().collect { signal ->
                    if (signal == StreamSignal.Connected) failures = 0
                    emit(signal)
                }
            } catch (e: IOException) {
                // Dropped or refused: fall through to the retry below.
            }
            failures++
            val wait = backoff.delayFor(failures)
            emit(StreamSignal.Disconnected(wait))
            delay(wait)
        }
    }

    /** One connection: completes when the server closes the stream, throws IOException when it fails. */
    private fun connectOnce(): Flow<StreamSignal> = callbackFlow {
        val listener = object : EventSourceListener() {
            override fun onEvent(eventSource: EventSource, id: String?, type: String?, data: String) {
                parseStreamEvent(type, data)?.let { trySend(it) }
            }

            override fun onClosed(eventSource: EventSource) {
                close()
            }

            override fun onFailure(eventSource: EventSource, t: Throwable?, response: Response?) {
                val reason = t?.message ?: response?.let { "HTTP ${it.code}" } ?: "stream failed"
                close(IOException(reason, t))
            }
        }
        val source = EventSources.createFactory(client).newEventSource(Request.Builder().url(url).build(), listener)
        awaitClose { source.cancel() }
    }.buffer(Channel.UNLIMITED) // never drop an event while the collector is busy
}
