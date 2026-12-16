// GatewayClient: the distcache-gateway API on OkHttp, with Cronet underneath
// for HTTP/3 when Google Play services provides it.
package dev.distcache.gatewaydemo

import android.content.Context
import com.google.android.gms.net.CronetProviderInstaller
import com.google.net.cronet.okhttptransport.CronetInterceptor
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.channels.awaitClose
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.callbackFlow
import kotlinx.coroutines.tasks.await
import kotlinx.coroutines.withContext
import okhttp3.HttpUrl
import okhttp3.HttpUrl.Companion.toHttpUrl
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.Response
import okhttp3.sse.EventSource
import okhttp3.sse.EventSourceListener
import okhttp3.sse.EventSources
import org.chromium.net.CronetEngine
import org.json.JSONArray
import org.json.JSONObject
import java.util.concurrent.TimeUnit

/** An error answer: {"error":{"code","message"}} with its HTTP status. */
class GatewayException(val status: Int, val code: String, message: String, val retryAfter: Int? = null) :
    Exception("$status $code: $message")

/** A message from a subscription. */
data class GatewayMessage(val channel: String, val data: String, val encoding: String)

class GatewayClient private constructor(
    private val base: HttpUrl,
    private val token: String,
    private val http: OkHttpClient,
    /** Plain OkHttp (HTTP/2) for the never-ending event stream; see README.md. */
    private val streaming: OkHttpClient,
) {
    companion object {
        /**
         * Builds a client. With Cronet available (Google Play services), API
         * calls go over HTTP/3 when the gateway offers it (Alt-Svc, or the
         * QUIC hint below) and HTTP/2 otherwise; without it, OkHttp's HTTP/2.
         */
        suspend fun create(context: Context, baseUrl: String, token: String): GatewayClient {
            val base = baseUrl.toHttpUrl()
            val plain = OkHttpClient.Builder()
                .readTimeout(0, TimeUnit.MILLISECONDS) // event streams stay open; keep-alives every 15 s
                .build()
            val withCronet = try {
                CronetProviderInstaller.installProvider(context).await()
                val engine = CronetEngine.Builder(context)
                    .enableQuic(true)
                    .enableHttp2(true)
                    .addQuicHint(base.host, base.port, base.port)
                    .build()
                plain.newBuilder()
                    .readTimeout(15, TimeUnit.SECONDS)
                    .addInterceptor(CronetInterceptor.newBuilder(engine).build())
                    .build()
            } catch (e: Exception) {
                plain.newBuilder().readTimeout(15, TimeUnit.SECONDS).build() // no Play services: HTTP/2
            }
            return GatewayClient(base, token, withCronet, plain)
        }
    }

    private fun url(vararg segments: String, query: Map<String, String> = emptyMap()): HttpUrl {
        // addPathSegment escapes "/" inside a key as %2F.
        val b = base.newBuilder()
        segments.forEach { b.addPathSegment(it) }
        query.forEach { (k, v) -> b.addQueryParameter(k, v) }
        return b.build()
    }

    private fun request(url: HttpUrl) = Request.Builder().url(url).header("Authorization", "Bearer $token")

    private suspend fun call(req: Request, allow404: Boolean = false): JSONObject? = withContext(Dispatchers.IO) {
        http.newCall(req).execute().use { res -> parse(res, allow404) }
    }

    private fun parse(res: Response, allow404: Boolean): JSONObject? {
        val body = res.body?.string().orEmpty()
        if (res.isSuccessful) return JSONObject(body)
        if (allow404 && res.code == 404) return null
        val err = runCatching { JSONObject(body).getJSONObject("error") }.getOrNull()
        throw GatewayException(
            res.code,
            err?.optString("code") ?: "http_${res.code}",
            err?.optString("message") ?: res.message,
            res.header("Retry-After")?.toIntOrNull(),
        )
    }

    /** GET /v1/kv/{key}: the value as text (base64 for binary), or null. */
    suspend fun get(key: String): String? =
        call(request(url("v1", "kv", key)).get().build(), allow404 = true)?.getString("value")

    /** PUT /v1/kv/{key}; false when onlyIfAbsent and the key exists. */
    suspend fun put(key: String, value: ByteArray, ttlSeconds: Int? = null, onlyIfAbsent: Boolean = false): Boolean {
        val q = buildMap {
            ttlSeconds?.let { put("ttl", it.toString()) }
            if (onlyIfAbsent) put("nx", "true")
        }
        val body = value.toRequestBody("application/octet-stream".toMediaType())
        return try {
            call(request(url("v1", "kv", key, query = q)).put(body).build()); true
        } catch (e: GatewayException) {
            if (e.status == 412) false else throw e
        }
    }

    /** DELETE /v1/kv/{key}: how many keys were removed. */
    suspend fun delete(key: String): Int = call(request(url("v1", "kv", key)).delete().build())!!.getInt("deleted")

    /** POST /v1/kv/{key}/incr?by=N: the new value. */
    suspend fun incr(key: String, by: Long = 1): Long =
        call(request(url("v1", "kv", key, "incr", query = mapOf("by" to by.toString()))).post(ByteArray(0).toRequestBody()).build())!!
            .getLong("value")

    /** POST /v1/mget: values in order, null for missing keys. */
    suspend fun mget(keys: List<String>): List<String?> {
        val body = JSONObject().put("keys", JSONArray(keys)).toString().toRequestBody("application/json".toMediaType())
        val values = call(request(url("v1", "mget")).post(body).build())!!.getJSONArray("values")
        return List(values.length()) { i -> values.optJSONObject(i)?.getString("value") }
    }

    /** POST /v1/publish/{channel}: how many subscribers received it. */
    suspend fun publish(channel: String, message: ByteArray): Int =
        call(request(url("v1", "publish", channel)).post(message.toRequestBody("application/octet-stream".toMediaType())).build())!!
            .getInt("receivers")

    /**
     * POST /v1/batch: many operations in one request, answered in order. One
     * rate-limit token per op; the ops run pipelined, not atomically, and a
     * failed op is a [BatchOutcome.Failed] result without failing the others.
     * A malformed or oversized batch (max-batch, default 100) is refused whole
     * with a [GatewayException]. [GatewayFormat.PROTOBUF] sends and reads
     * `application/x-protobuf` and keeps binary values exact; JSON sends text
     * as UTF-8 and binary as base64.
     */
    suspend fun batch(ops: List<BatchOp>, format: GatewayFormat = GatewayFormat.JSON): List<BatchResult> = withContext(Dispatchers.IO) {
        val media = format.mediaType.toMediaType()
        val body = when (format) {
            GatewayFormat.PROTOBUF -> BatchCodec.encodeProtobuf(ops).toRequestBody(media)
            GatewayFormat.JSON -> BatchCodec.encodeJSON(ops).toRequestBody(media)
        }
        val req = request(url("v1", "batch")).header("Accept", format.mediaType).post(body).build()
        http.newCall(req).execute().use { res ->
            val bytes = res.body?.bytes() ?: ByteArray(0)
            if (!res.isSuccessful) throw refusal(res, bytes)
            when (format) {
                GatewayFormat.PROTOBUF -> BatchCodec.decodeProtobuf(bytes)
                GatewayFormat.JSON -> BatchCodec.decodeJSON(String(bytes, Charsets.UTF_8), ops)
            }
        }
    }

    /** A refused request as an exception; the error body is protobuf or JSON, by Content-Type. */
    private fun refusal(res: Response, bytes: ByteArray): GatewayException {
        val failed = runCatching {
            if (res.header("Content-Type")?.startsWith("application/x-protobuf") == true) BatchCodec.decodeError(bytes)
            else JSONObject(String(bytes, Charsets.UTF_8)).getJSONObject("error").let { BatchOutcome.Failed(it.optString("code"), it.optString("message")) }
        }.getOrNull()
        return GatewayException(res.code, failed?.code ?: "http_${res.code}", failed?.message ?: res.message, res.header("Retry-After")?.toIntOrNull())
    }

    /** GET /v1/subscribe/{channel} as Server-Sent Events; collect to listen, cancel to stop. */
    fun subscribe(channel: String): Flow<GatewayMessage> = callbackFlow {
        val listener = object : EventSourceListener() {
            override fun onEvent(eventSource: EventSource, id: String?, type: String?, data: String) {
                when (type) {
                    "message" -> JSONObject(data).let {
                        trySend(GatewayMessage(it.getString("channel"), it.getString("data"), it.getString("encoding")))
                    }
                    "error" -> close(GatewayException(200, "stream_closed", data))
                }
            }
            override fun onClosed(eventSource: EventSource) { close() }
            override fun onFailure(eventSource: EventSource, t: Throwable?, response: Response?) {
                close(t ?: GatewayException(response?.code ?: 0, "subscribe_failed", response?.message ?: "stream failed"))
            }
        }
        val source = EventSources.createFactory(streaming).newEventSource(request(url("v1", "subscribe", channel)).build(), listener)
        awaitClose { source.cancel() }
    }
}
