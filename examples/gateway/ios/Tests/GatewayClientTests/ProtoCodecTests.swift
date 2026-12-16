import XCTest
@testable import GatewayClient

/// Byte-exact checks of the codec against gateway/proto/gateway.proto. The
/// expected bytes are written out by hand from the field numbers.
final class ProtoCodecTests: XCTestCase {
    private func bytes(_ b: [UInt8]) -> Data { Data(b) }

    func testVarintRoundTripAtTheEdges() throws {
        for v: Int64 in [0, 1, 127, 128, 300, Int64.max, -1, Int64.min] {
            var w = PBWriter()
            w.int(1, v)
            var r = PBReader(w.data)
            let (field, wire) = try XCTUnwrap(try r.next())
            XCTAssertEqual(field, 1)
            XCTAssertEqual(wire, 0)
            XCTAssertEqual(try r.int64(), v)
            XCTAssertNil(try r.next())
        }
    }

    func testEncodeGetBatch() {
        // BatchRequest{ops:[Op{get:GetOp{key:"a"}}]}
        XCTAssertEqual(BatchCodec.encodeProtobuf([.get("a")]), bytes([0x0A, 0x05, 0x0A, 0x03, 0x0A, 0x01, 0x61]))
    }

    func testEncodePutWithOptions() {
        // PutOp{key:"k", value:"v", ttl:60, nx:true}: 0a 01 6b | 12 01 76 | 18 3c | 20 01
        let put: [UInt8] = [0x0A, 0x01, 0x6B, 0x12, 0x01, 0x76, 0x18, 0x3C, 0x20, 0x01]
        let want = bytes([0x0A, 0x0C, 0x12, 0x0A] + put)
        XCTAssertEqual(BatchCodec.encodeProtobuf([.put("k", Data("v".utf8), ttl: 60, nx: true)]), want)
    }

    func testEncodeIncrOmitsTheDefaultStep() {
        // IncrOp{key:"n"} then IncrOp{key:"n", by:5}
        let want = bytes([0x0A, 0x05, 0x22, 0x03, 0x0A, 0x01, 0x6E,
                          0x0A, 0x07, 0x22, 0x05, 0x0A, 0x01, 0x6E, 0x10, 0x05])
        XCTAssertEqual(BatchCodec.encodeProtobuf([.incr("n"), .incr("n", by: 5)]), want)
    }

    func testEncodeMGetKeepsEmptyKeysAsElements() {
        // MGetOp{keys:["a",""]}: 0a 01 61 | 0a 00
        let want = bytes([0x0A, 0x07, 0x2A, 0x05, 0x0A, 0x01, 0x61, 0x0A, 0x00])
        XCTAssertEqual(BatchCodec.encodeProtobuf([.mget(["a", ""])]), want)
    }

    func testEncodeDeleteAndPublish() {
        let want = bytes([0x0A, 0x05, 0x1A, 0x03, 0x0A, 0x01, 0x6B,            // DeleteOp
                          0x0A, 0x0B, 0x32, 0x09, 0x0A, 0x04, 0x72, 0x6F, 0x6F, 0x6D, 0x12, 0x01, 0x68]) // PublishOp
        XCTAssertEqual(BatchCodec.encodeProtobuf([.delete("k"), .publish("room", Data("h".utf8))]), want)
    }

    func testDecodeCounterAndZeroDeleted() throws {
        // OpResult{status:200, counter:42}; OpResult{status:200, deleted:0}: the zero is still a member
        let body = bytes([0x0A, 0x05, 0x08, 0xC8, 0x01, 0x30, 0x2A,
                          0x0A, 0x05, 0x08, 0xC8, 0x01, 0x28, 0x00])
        let results = try BatchCodec.decodeProtobuf(body)
        XCTAssertEqual(results.map(\.status), [200, 200])
        guard case .counter(42) = results[0].outcome else { return XCTFail("\(results[0])") }
        guard case .deleted(0) = results[1].outcome else { return XCTFail("\(results[1])") }
    }

    func testDecodeErrorKeepsTheStatus() throws {
        // OpResult{status:412, error:{code:"x", message:"y"}}
        let body = bytes([0x0A, 0x0B, 0x08, 0x9C, 0x03, 0x12, 0x06, 0x0A, 0x01, 0x78, 0x12, 0x01, 0x79])
        let r = try XCTUnwrap(try BatchCodec.decodeProtobuf(body).first)
        guard case .failed(let e) = r.outcome else { return XCTFail("\(r)") }
        XCTAssertEqual(e.status, 412)
        XCTAssertEqual(e.code, "x")
        XCTAssertEqual(e.message, "y")
    }

    func testDecodeMGetMarksMissingKeys() throws {
        // MGetResponse{values:[Value{key:"a",value:"1",found:true}, Value{key:"b"}]}
        let mget: [UInt8] = [0x0A, 0x08, 0x0A, 0x01, 0x61, 0x12, 0x01, 0x31, 0x18, 0x01,
                             0x0A, 0x03, 0x0A, 0x01, 0x62]
        let body = bytes([0x0A, UInt8(mget.count + 2), 0x3A, UInt8(mget.count)] + mget)
        let r = try XCTUnwrap(try BatchCodec.decodeProtobuf(body).first)
        guard case .values(let values) = r.outcome else { return XCTFail("\(r)") }
        XCTAssertEqual(values.count, 2)
        XCTAssertEqual(values[0]?.key, "a")
        XCTAssertEqual(values[0]?.value, "1")
        XCTAssertNil(values[1])
    }

    func testBinaryValueBecomesBase64() throws {
        let v = GatewayValue(key: "k", data: Data([0xFF, 0x00, 0xFE]))
        XCTAssertEqual(v.encoding, "base64")
        XCTAssertEqual(v.data, Data([0xFF, 0x00, 0xFE]))
    }

    func testUnknownFieldsAreSkipped() throws {
        // a new varint field 15 and a new string field 16 around the status
        let result: [UInt8] = [0x78, 0x07, 0x08, 0xC8, 0x01, 0x30, 0x01, 0x82, 0x01, 0x01, 0x7A]
        let body = bytes([0x0A, UInt8(result.count)] + result)
        let r = try XCTUnwrap(try BatchCodec.decodeProtobuf(body).first)
        guard case .counter(1) = r.outcome else { return XCTFail("\(r)") }
    }

    func testMalformedBodiesThrowInsteadOfCrashing() {
        let bad: [[UInt8]] = [
            [0x0A],                         // a length with nothing after it
            [0x0A, 0x05, 0x08],             // a length past the end
            [0x0A, 0x02, 0x08, 0x80],       // a truncated varint
            [0x80],                         // a truncated key
            [0x0A, 0x00],                   // a result with no member
            [0x0B],                         // a group (wire type 3) at the top
            Array(repeating: 0xFF, count: 11) + [0x01], // an overlong varint
        ]
        for b in bad {
            XCTAssertThrowsError(try BatchCodec.decodeProtobuf(Data(b)), "\(b)")
        }
    }

    func testTruncatingEveryPrefixNeverCrashes() throws {
        let body = bytes([0x0A, 0x0B, 0x08, 0x9C, 0x03, 0x12, 0x06, 0x0A, 0x01, 0x78, 0x12, 0x01, 0x79])
        for n in 0..<body.count {
            _ = try? BatchCodec.decodeProtobuf(body.prefix(n))
        }
    }
}
