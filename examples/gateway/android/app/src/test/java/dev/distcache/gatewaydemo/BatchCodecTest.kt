package dev.distcache.gatewaydemo

import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Test

private fun bytes(vararg v: Int) = ByteArray(v.size) { v[it].toByte() }

class BatchCodecTest {
    @Test fun varintEdgesRoundTrip() {
        for (n in longArrayOf(0, 1, 127, 128, 300, 16383, 16384, Int.MAX_VALUE.toLong(), Long.MAX_VALUE, -1L)) {
            val w = PBWriter().apply { int(1, n) }.toByteArray()
            val r = PBReader(w)
            assertEquals(1 to 0, r.next())
            assertEquals(n, r.varint())
        }
    }

    @Test fun encodeGetBatch() {
        // BatchRequest{ops:[Op{get:GetOp{key:"a"}}]}
        assertArrayEquals(bytes(0x0A, 0x05, 0x0A, 0x03, 0x0A, 0x01, 0x61), BatchCodec.encodeProtobuf(listOf(BatchOp.Get("a"))))
    }

    @Test fun encodeIncrOmitsTheDefaultStep() {
        assertArrayEquals(bytes(0x0A, 0x06, 0x22, 0x04, 0x0A, 0x02, 0x6E, 0x6E), BatchCodec.encodeProtobuf(listOf(BatchOp.Incr("nn"))))
        // by:2 adds field 2 (0x10 0x02)
        assertArrayEquals(
            bytes(0x0A, 0x0C, 0x22, 0x0A, 0x0A, 0x06, 0x76, 0x69, 0x73, 0x69, 0x74, 0x73, 0x10, 0x02),
            BatchCodec.encodeProtobuf(listOf(BatchOp.Incr("visits", by = 2))),
        )
    }

    @Test fun encodePutWithOptions() {
        // PutOp{key:"k", value:"v", ttl:30, nx:true}
        val got = BatchCodec.encodeProtobuf(listOf(BatchOp.Put("k", "v".toByteArray(), ttl = 30, nx = true)))
        assertArrayEquals(bytes(0x0A, 0x0C, 0x12, 0x0A, 0x0A, 0x01, 0x6B, 0x12, 0x01, 0x76, 0x18, 0x1E, 0x20, 0x01), got)
    }

    @Test fun encodeMGetKeepsEmptyKeysAsElements() {
        assertArrayEquals(
            bytes(0x0A, 0x07, 0x2A, 0x05, 0x0A, 0x01, 0x61, 0x0A, 0x00),
            BatchCodec.encodeProtobuf(listOf(BatchOp.MGet(listOf("a", "")))),
        )
    }

    @Test fun decodeResults() {
        // counter 43 (status 200), deleted 0 (status 200, field written), failed 404
        val counter = bytes(0x08, 0xC8, 0x01, 0x30, 0x2B)
        val failed = bytes(0x08, 0x94, 0x03, 0x12, 0x0E, 0x0A, 0x09, 0x6E, 0x6F, 0x74, 0x5F, 0x66, 0x6F, 0x75, 0x6E, 0x64, 0x12, 0x01, 0x78)
        fun wrap(r: ByteArray) = bytes(0x0A, r.size) + r
        val results = BatchCodec.decodeProtobuf(wrap(counter) + wrap(failed))
        assertEquals(BatchResult(200, BatchOutcome.Counter(43)), results[0])
        assertEquals(404, results[1].status)
        assertEquals(BatchOutcome.Failed("not_found", "x"), results[1].outcome)
    }

    @Test fun decodeMGetMarksMissingKeys() {
        val values = bytes(0x0A, 0x08, 0x0A, 0x01, 0x61, 0x12, 0x01, 0x31, 0x18, 0x01, 0x0A, 0x05, 0x0A, 0x01, 0x62, 0x18, 0x00)
        val result = bytes(0x08, 0xC8, 0x01, 0x3A, values.size) + values
        val out = BatchCodec.decodeProtobuf(bytes(0x0A, result.size) + result)
        val v = (out[0].outcome as BatchOutcome.Values).values
        assertEquals("1", v[0]?.text)
        assertNull(v[1])
    }

    @Test fun unknownFieldsAreSkipped() {
        val result = bytes(0x08, 0xC8, 0x01, 0x30, 0x07, 0x78, 0x01, 0x82, 0x01, 0x01, 0x00)
        val out = BatchCodec.decodeProtobuf(bytes(0x0A, result.size) + result)
        assertEquals(BatchOutcome.Counter(7), out[0].outcome)
    }

    @Test fun malformedBodiesThrowAndTruncationNeverCrashes() {
        val good = bytes(0x0A, 0x09, 0x08, 0xC8, 0x01, 0x12, 0x04, 0x0A, 0x02, 0x6E, 0x6F)
        for (n in 0 until good.size) {
            try { BatchCodec.decodeProtobuf(good.copyOf(n)) } catch (e: ProtoException) { /* fine */ }
        }
        try { BatchCodec.decodeProtobuf(bytes(0x0A, 0x7F, 0x01)); fail("length past the end") } catch (e: ProtoException) {}
        try { BatchCodec.decodeProtobuf(bytes(0x0A, 0x80)); fail("truncated varint") } catch (e: ProtoException) {}
        try { PBReader(ByteArray(11) { 0xFF.toByte() }).varint(); fail("overflow") } catch (e: ProtoException) {}
    }

    @Test fun jsonEncodesTextAndBase64() {
        val text = BatchCodec.encodeJSON(listOf(BatchOp.Put("k", "hi".toByteArray(), ttl = 5)))
        assertTrue(text, text.contains("\"value\":\"hi\"") && text.contains("\"ttl\":5") && !text.contains("encoding"))
        val bin = BatchCodec.encodeJSON(listOf(BatchOp.Put("k", bytes(0xFF, 0x00))))
        assertTrue(bin, bin.contains("\"value\":\"/wA=\"") && bin.contains("\"encoding\":\"base64\""))
    }

    @Test fun jsonRoundTrip() {
        val ops = listOf(BatchOp.Incr("n"), BatchOp.MGet(listOf("a", "b")), BatchOp.Get("zz"))
        val body = """{"results":[{"status":200,"value":9},
            {"status":200,"values":[{"key":"a","value":"1"},null]},
            {"status":404,"error":{"code":"not_found","message":"no"}}]}"""
        val out = BatchCodec.decodeJSON(body, ops)
        assertEquals(BatchOutcome.Counter(9), out[0].outcome)
        val v = (out[1].outcome as BatchOutcome.Values).values
        assertEquals("1", v[0]?.text)
        assertNull(v[1])
        assertEquals(BatchOutcome.Failed("not_found", "no"), out[2].outcome)
    }

    @Test fun jsonAnswerOfTheWrongLengthIsRefused() {
        try { BatchCodec.decodeJSON("""{"results":[]}""", listOf(BatchOp.Get("a"))); fail() } catch (e: ProtoException) {}
    }
}
