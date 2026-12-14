// HttpLeaderboardApi.kt: LeaderboardApi over OkHttp. It sends the same
// requests as frontend-react/src/api.ts; the client's CookieJar carries the
// sid session cookie the way a browser does.
package dev.distcache.leaderboard.data

import kotlinx.coroutines.suspendCancellableCoroutine
import kotlinx.serialization.KSerializer
import kotlinx.serialization.builtins.ListSerializer
import okhttp3.Call
import okhttp3.Callback
import okhttp3.HttpUrl
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.Response
import java.io.IOException
import kotlin.coroutines.resume
import kotlin.coroutines.resumeWithException

class HttpLeaderboardApi(
    private val client: OkHttpClient,
    private val baseUrl: HttpUrl,
) : LeaderboardApi {

    override suspend fun me(): String = get("api/me", NameBody.serializer()).name

    override suspend fun login(name: String): String =
        post("api/login", NameBody.serializer(), ApiJson.encodeToString(NameBody.serializer(), NameBody(name))).name

    override suspend fun logout() {
        // No body, like the React app; OkHttp still needs an (empty) one for POST.
        send(request("api/logout").post(ByteArray(0).toRequestBody()).build())
    }

    override suspend fun leaderboard(): Leaderboard = get("api/leaderboard", Leaderboard.serializer())

    override suspend fun submitScore(score: Long): ScoreResult =
        post("api/score", ScoreResult.serializer(), ApiJson.encodeToString(ScoreBody.serializer(), ScoreBody(score)))

    override suspend fun chat(): List<ChatMessage> = get("api/chat", ListSerializer(ChatMessage.serializer()))

    override suspend fun sendChat(text: String): ChatMessage =
        post("api/chat", ChatMessage.serializer(), ApiJson.encodeToString(TextBody.serializer(), TextBody(text)))

    override suspend fun status(): ServerStatus = get("api/status", ServerStatus.serializer())

    private fun request(path: String): Request.Builder =
        Request.Builder().url(baseUrl.resolve(path) ?: error("bad path $path"))

    private suspend fun <T> get(path: String, serializer: KSerializer<T>): T =
        ApiJson.decodeFromString(serializer, send(request(path).get().build()))

    private suspend fun <T> post(path: String, serializer: KSerializer<T>, json: String): T =
        ApiJson.decodeFromString(serializer, send(request(path).post(json.toRequestBody(JSON)).build()))

    /** Runs the call and returns the body of a 2xx answer, or throws [ApiException]. */
    private suspend fun send(request: Request): String {
        client.newCall(request).await().use { res ->
            val body = res.body.string()
            if (res.isSuccessful) return body
            throw errorFrom(res.code, body, res.header("Retry-After"), res.message)
        }
    }

    companion object {
        private val JSON = "application/json".toMediaType()

        /** Builds the [ApiException] for a failed answer: the server's {"error"} text when there is one. */
        internal fun errorFrom(code: Int, body: String, retryAfter: String?, reason: String): ApiException {
            val serverMessage = runCatching { ApiJson.decodeFromString(ErrorBody.serializer(), body).error }
                .getOrNull()
                ?.takeIf { it.isNotBlank() }
            val message = serverMessage ?: reason.ifBlank { "HTTP $code" }
            return ApiException(code, message, retryAfter?.trim()?.toLongOrNull())
        }
    }
}

/** Enqueues the call and suspends until the answer; cancelling the coroutine cancels the call. */
private suspend fun Call.await(): Response = suspendCancellableCoroutine { cont ->
    cont.invokeOnCancellation { cancel() }
    enqueue(object : Callback {
        override fun onResponse(call: Call, response: Response) {
            cont.resume(response) { _, value, _ -> value.close() }
        }

        override fun onFailure(call: Call, e: IOException) {
            if (!cont.isCancelled) cont.resumeWithException(e)
        }
    })
}
