// POST /v1/batch: many operations in one request, as JSON or protobuf.
// See docs/guides/09-gateway.md, "Batches". Pure Kotlin plus org.json (part of
// Android); no Android classes, so the codec is unit-testable on a plain JVM.
package dev.distcache.gatewaydemo

import org.json.JSONArray
import org.json.JSONObject
import java.util.Base64

/** Body format of a batch. */
enum class GatewayFormat(val mediaType: String) {
    JSON("application/json"),
    PROTOBUF("application/x-protobuf"),
}

/** One operation of a batch. Keys and channels are the app's own names; the gateway adds the token's prefix. */
sealed class BatchOp {
    data class Get(val key: String) : BatchOp()
    /** [ttl] in seconds; [nx] stores only if the key is absent, [xx] only if it exists. */
    class Put(val key: String, val value: ByteArray, val ttl: Int? = null, val nx: Boolean = false, val xx: Boolean = false) : BatchOp()
    data class Delete(val key: String) : BatchOp()
    data class Incr(val key: String, val by: Long = 1) : BatchOp()
    data class MGet(val keys: List<String>) : BatchOp()
    class Publish(val channel: String, val message: ByteArray) : BatchOp()
}

/** A value read from the gateway: [data] is the raw bytes, whatever the body format. */
class GatewayValue(val key: String, val data: ByteArray) {
    /** The value as text (UTF-8). */
    val text: String get() = String(data, Charsets.UTF_8)
}

/** What one op of a batch answered. A failed op does not fail the batch: it is [Failed] and the others run. */
sealed class BatchOutcome {
    data class Value(val value: GatewayValue) : BatchOutcome()
    /** `put`; false is a refused nx or xx (status 412). */
    data class Stored(val stored: Boolean) : BatchOutcome()
    data class Deleted(val count: Int) : BatchOutcome()
    /** `incr`: the value after the increment. */
    data class Counter(val value: Long) : BatchOutcome()
    /** `mget`: null entries are missing keys. */
    data class Values(val values: List<GatewayValue?>) : BatchOutcome()
    data class Receivers(val count: Int) : BatchOutcome()
    data class Failed(val code: String, val message: String) : BatchOutcome()
}

/** [status] is the HTTP status the op's own route would have answered. */
data class BatchResult(val status: Int, val outcome: BatchOutcome)

object BatchCodec {
    // ---- protobuf

    fun encodeProtobuf(ops: List<BatchOp>): ByteArray {
        val batch = PBWriter()
        for (op in ops) {
            batch.message(1) {
                when (op) {
                    is BatchOp.Get -> message(1) { string(1, op.key) }
                    is BatchOp.Put -> message(2) {
                        string(1, op.key)
                        blob(2, op.value)
                        op.ttl?.let { int(3, it.toLong()) }
                        bool(4, op.nx)
                        bool(5, op.xx)
                    }
                    is BatchOp.Delete -> message(3) { string(1, op.key) }
                    is BatchOp.Incr -> message(4) {
                        string(1, op.key)
                        if (op.by != 1L) int(2, op.by)
                    }
                    is BatchOp.MGet -> message(5) { op.keys.forEach { always(1, it.toByteArray(Charsets.UTF_8)) } }
                    is BatchOp.Publish -> message(6) {
                        string(1, op.channel)
                        blob(2, op.message)
                    }
                }
            }
        }
        return batch.toByteArray()
    }

    fun decodeProtobuf(body: ByteArray): List<BatchResult> {
        val results = mutableListOf<BatchResult>()
        val r = PBReader(body)
        while (true) {
            val (field, wire) = r.next() ?: break
            if (field == 1 && wire == 2) results += decodeResult(r.lengthDelimited()) else r.skip(wire)
        }
        return results
    }

    private fun decodeResult(body: ByteArray): BatchResult {
        var status = 0
        var outcome: BatchOutcome? = null
        val r = PBReader(body)
        while (true) {
            val (field, wire) = r.next() ?: break
            outcome = when {
                field == 1 && wire == 0 -> { status = r.varint().toInt(); outcome }
                field == 2 && wire == 2 -> decodeError(r.lengthDelimited())
                field == 3 && wire == 2 -> BatchOutcome.Value(decodeValue(r.lengthDelimited()).first)
                field == 4 && wire == 0 -> BatchOutcome.Stored(r.bool())
                field == 5 && wire == 0 -> BatchOutcome.Deleted(r.varint().toInt())
                field == 6 && wire == 0 -> BatchOutcome.Counter(r.varint())
                field == 7 && wire == 2 -> BatchOutcome.Values(decodeValues(r.lengthDelimited()))
                field == 8 && wire == 0 -> BatchOutcome.Receivers(r.varint().toInt())
                else -> { r.skip(wire); outcome }
            }
        }
        return BatchResult(status, outcome ?: throw ProtoException("an op result has no member"))
    }

    /** Error { string code = 1; string message = 2 } */
    internal fun decodeError(body: ByteArray): BatchOutcome.Failed {
        var code = ""
        var message = ""
        val r = PBReader(body)
        while (true) {
            val (field, wire) = r.next() ?: break
            when {
                field == 1 && wire == 2 -> code = r.string()
                field == 2 && wire == 2 -> message = r.string()
                else -> r.skip(wire)
            }
        }
        return BatchOutcome.Failed(code, message)
    }

    /** Value { string key = 1; bytes value = 2; bool found = 3 } */
    private fun decodeValue(body: ByteArray): Pair<GatewayValue, Boolean> {
        var key = ""
        var data = ByteArray(0)
        var found = false
        val r = PBReader(body)
        while (true) {
            val (field, wire) = r.next() ?: break
            when {
                field == 1 && wire == 2 -> key = r.string()
                field == 2 && wire == 2 -> data = r.lengthDelimited()
                field == 3 && wire == 0 -> found = r.bool()
                else -> r.skip(wire)
            }
        }
        return Pair(GatewayValue(key, data), found)
    }

    /** MGetResponse { repeated Value values = 1 }: a missing key is null. */
    private fun decodeValues(body: ByteArray): List<GatewayValue?> {
        val out = mutableListOf<GatewayValue?>()
        val r = PBReader(body)
        while (true) {
            val (field, wire) = r.next() ?: break
            if (field == 1 && wire == 2) {
                val (v, found) = decodeValue(r.lengthDelimited())
                out += if (found) v else null
            } else r.skip(wire)
        }
        return out
    }

    // ---- JSON

    fun encodeJSON(ops: List<BatchOp>): String {
        val list = JSONArray()
        for (op in ops) {
            val d = JSONObject()
            when (op) {
                is BatchOp.Get -> d.put("op", "get").put("key", op.key)
                is BatchOp.Put -> {
                    d.put("op", "put").put("key", op.key)
                    addValue(d, "value", op.value)
                    op.ttl?.let { d.put("ttl", it) }
                    if (op.nx) d.put("nx", true)
                    if (op.xx) d.put("xx", true)
                }
                is BatchOp.Delete -> d.put("op", "delete").put("key", op.key)
                is BatchOp.Incr -> {
                    d.put("op", "incr").put("key", op.key)
                    if (op.by != 1L) d.put("by", op.by)
                }
                is BatchOp.MGet -> d.put("op", "mget").put("keys", JSONArray(op.keys))
                is BatchOp.Publish -> {
                    d.put("op", "publish").put("channel", op.channel)
                    addValue(d, "message", op.message)
                }
            }
            list.put(d)
        }
        return JSONObject().put("ops", list).toString()
    }

    /** Text goes as UTF-8, anything else as base64. */
    private fun addValue(d: JSONObject, name: String, data: ByteArray) {
        val text = decodeUtf8OrNull(data)
        if (text != null) {
            d.put(name, text)
        } else {
            d.put(name, Base64.getEncoder().encodeToString(data)).put("encoding", "base64")
        }
    }

    private fun decodeUtf8OrNull(data: ByteArray): String? = try {
        Charsets.UTF_8.newDecoder().decode(java.nio.ByteBuffer.wrap(data)).toString()
    } catch (e: java.nio.charset.CharacterCodingException) {
        null
    }

    /** The answer's shape depends on the op, so each result is read as that op's. */
    fun decodeJSON(body: String, ops: List<BatchOp>): List<BatchResult> {
        val list = JSONObject(body).getJSONArray("results")
        if (list.length() != ops.size) throw ProtoException("the batch answer does not match the request")
        return ops.mapIndexed { i, op ->
            val item = list.getJSONObject(i)
            val status = item.optInt("status", 0)
            val err = item.optJSONObject("error")
            if (err != null) return@mapIndexed BatchResult(status, BatchOutcome.Failed(err.optString("code"), err.optString("message")))
            val outcome = when (op) {
                is BatchOp.Get -> BatchOutcome.Value(jsonValue(item))
                is BatchOp.Put -> BatchOutcome.Stored(item.optBoolean("stored", false))
                is BatchOp.Delete -> BatchOutcome.Deleted(item.optInt("deleted", 0))
                is BatchOp.Incr -> BatchOutcome.Counter(item.optLong("value", 0))
                is BatchOp.MGet -> {
                    val values = item.optJSONArray("values") ?: JSONArray()
                    BatchOutcome.Values(List(values.length()) { j -> values.optJSONObject(j)?.let { jsonValue(it) } })
                }
                is BatchOp.Publish -> BatchOutcome.Receivers(item.optInt("receivers", 0))
            }
            BatchResult(status, outcome)
        }
    }

    private fun jsonValue(m: JSONObject): GatewayValue {
        if (!m.has("key") || !m.has("value")) throw ProtoException("a value is missing its key or value")
        val value = m.getString("value")
        val data = if (m.optString("encoding", "utf8") == "base64") Base64.getDecoder().decode(value) else value.toByteArray(Charsets.UTF_8)
        return GatewayValue(m.getString("key"), data)
    }
}
