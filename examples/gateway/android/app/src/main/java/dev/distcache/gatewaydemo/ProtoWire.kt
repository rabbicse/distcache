// A small protobuf wire-format reader and writer, enough for gateway.proto
// (gateway/proto/gateway.proto): varints and length-delimited fields. It is
// hand-written so the app needs no protobuf library; swap in protobuf-javalite
// if your app already uses it. Pure Kotlin, no Android classes.
package dev.distcache.gatewaydemo

import java.io.ByteArrayOutputStream

/** A body that is not well-formed protobuf. */
class ProtoException(message: String) : Exception(message)

/** Builds one message. Fields are written in the order they are added. */
class PBWriter {
    private val out = ByteArrayOutputStream()

    fun toByteArray(): ByteArray = out.toByteArray()

    private fun varint(value: Long) {
        var v = value
        while (v and 0x7FL.inv() != 0L) { // more than 7 bits left (unsigned shift below)
            out.write(((v and 0x7F) or 0x80).toInt())
            v = v ushr 7
        }
        out.write(v.toInt())
    }

    private fun tag(field: Int, wire: Int) = varint(((field shl 3) or wire).toLong())

    /** An int64 field, written even when zero: for oneof members and optional fields. */
    fun int(field: Int, value: Long) { tag(field, 0); varint(value) }

    /** A bool field; proto3 leaves false out. */
    fun bool(field: Int, value: Boolean) { if (value) int(field, 1) }

    /** A bytes field; proto3 leaves empty out. */
    fun blob(field: Int, value: ByteArray) { if (value.isNotEmpty()) always(field, value) }

    /** A string field; proto3 leaves empty out. */
    fun string(field: Int, value: String) = blob(field, value.toByteArray(Charsets.UTF_8))

    /** A length-delimited field written even when empty: a repeated element or a oneof member. */
    fun always(field: Int, value: ByteArray) {
        tag(field, 2)
        varint(value.size.toLong())
        out.write(value)
    }

    /** A nested message, written even when empty. */
    fun message(field: Int, build: PBWriter.() -> Unit) = always(field, PBWriter().apply(build).toByteArray())
}

/** Reads one message field by field; skip fields you do not know with [skip]. */
class PBReader(private val bytes: ByteArray) {
    private var pos = 0

    /** The next field as (number, wire type), or null at the end. */
    fun next(): Pair<Int, Int>? {
        if (pos >= bytes.size) return null
        val key = varint()
        val field = (key ushr 3)
        if (field <= 0 || field > Int.MAX_VALUE) throw ProtoException("invalid field number")
        return Pair(field.toInt(), (key and 7).toInt())
    }

    fun varint(): Long {
        var result = 0L
        var shift = 0
        while (true) {
            if (pos >= bytes.size) throw ProtoException("truncated varint")
            val b = bytes[pos++].toInt() and 0xFF
            if (shift == 63 && b > 1) throw ProtoException("varint overflow")
            result = result or ((b and 0x7F).toLong() shl shift)
            if (b < 0x80) return result
            shift += 7
            if (shift > 63) throw ProtoException("varint overflow")
        }
    }

    fun bool(): Boolean = varint() != 0L

    /** The payload of a length-delimited field. */
    fun lengthDelimited(): ByteArray {
        val n = varint()
        if (n < 0 || n > bytes.size - pos) throw ProtoException("length past the end of the message")
        val out = bytes.copyOfRange(pos, pos + n.toInt())
        pos += n.toInt()
        return out
    }

    fun string(): String = String(lengthDelimited(), Charsets.UTF_8)

    /** Skips a field this client does not know. */
    fun skip(wire: Int) {
        when (wire) {
            0 -> varint()
            1 -> advance(8)
            2 -> lengthDelimited()
            5 -> advance(4)
            else -> throw ProtoException("unsupported wire type $wire")
        }
    }

    private fun advance(n: Int) {
        if (n > bytes.size - pos) throw ProtoException("truncated field")
        pos += n
    }
}
