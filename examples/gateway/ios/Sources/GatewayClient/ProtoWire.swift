// A small protobuf wire-format reader and writer, enough for gateway.proto
// (gateway/proto/gateway.proto): varints and length-delimited fields. It is
// hand-written so the package has no dependency, like the gateway's own
// codec; swap in swift-protobuf if your app already uses it.

import Foundation

/// A body that is not well-formed protobuf.
struct ProtoError: Error, CustomStringConvertible {
    let description: String
    init(_ description: String) { self.description = description }
}

/// Builds one message. Fields are written in the order they are added.
struct PBWriter {
    private var buffer: [UInt8] = []

    var data: Data { Data(buffer) }

    private mutating func varint(_ value: UInt64) {
        var v = value
        while v >= 0x80 {
            buffer.append(UInt8(v & 0x7F) | 0x80)
            v >>= 7
        }
        buffer.append(UInt8(v))
    }

    private mutating func tag(_ field: Int, wire: Int) { varint(UInt64(field << 3 | wire)) }

    /// An int64 (or bool) field, written even when zero: use it for oneof
    /// members and optional fields.
    mutating func int(_ field: Int, _ value: Int64) {
        tag(field, wire: 0)
        varint(UInt64(bitPattern: value))
    }

    /// A bool field; proto3 leaves false out.
    mutating func bool(_ field: Int, _ value: Bool) {
        if value { int(field, 1) }
    }

    /// A bytes field; proto3 leaves empty out.
    mutating func blob(_ field: Int, _ value: Data) {
        if value.isEmpty { return }
        always(field, value)
    }

    /// A string field; proto3 leaves empty out.
    mutating func string(_ field: Int, _ value: String) {
        blob(field, Data(value.utf8))
    }

    /// A length-delimited field written even when empty: a repeated
    /// element or a oneof member.
    mutating func always(_ field: Int, _ value: Data) {
        tag(field, wire: 2)
        varint(UInt64(value.count))
        buffer.append(contentsOf: value)
    }

    /// A nested message, written even when empty.
    mutating func message(_ field: Int, _ build: (inout PBWriter) -> Void) {
        var inner = PBWriter()
        build(&inner)
        always(field, inner.data)
    }
}

/// Reads one message field by field. Unknown fields are skipped by the
/// caller with `skip`.
struct PBReader {
    private let bytes: [UInt8]
    private var pos = 0

    init(_ data: Data) { bytes = [UInt8](data) }

    /// The next field's number and wire type, or nil at the end.
    mutating func next() throws -> (field: Int, wire: Int)? {
        if pos >= bytes.count { return nil }
        let key = try varint()
        let field = Int(truncatingIfNeeded: key >> 3)
        if field <= 0 { throw ProtoError("invalid field number") }
        return (field, Int(key & 7))
    }

    mutating func varint() throws -> UInt64 {
        var result: UInt64 = 0
        var shift: UInt64 = 0
        while true {
            guard pos < bytes.count else { throw ProtoError("truncated varint") }
            let b = bytes[pos]
            pos += 1
            if shift == 63 && b > 1 { throw ProtoError("varint overflow") }
            result |= UInt64(b & 0x7F) << shift
            if b < 0x80 { return result }
            shift += 7
            if shift > 63 { throw ProtoError("varint overflow") }
        }
    }

    mutating func int64() throws -> Int64 { Int64(bitPattern: try varint()) }

    mutating func bool() throws -> Bool { try varint() != 0 }

    /// The payload of a length-delimited field.
    mutating func lengthDelimited() throws -> Data {
        let n = try varint()
        guard n <= UInt64(bytes.count - pos) else { throw ProtoError("length past the end of the message") }
        let out = Data(bytes[pos..<pos + Int(n)])
        pos += Int(n)
        return out
    }

    mutating func string() throws -> String { String(decoding: try lengthDelimited(), as: UTF8.self) }

    /// Skips a field this client does not know.
    mutating func skip(wire: Int) throws {
        switch wire {
        case 0: _ = try varint()
        case 1: try advance(8)
        case 2: _ = try lengthDelimited()
        case 5: try advance(4)
        default: throw ProtoError("unsupported wire type \(wire)")
        }
    }

    private mutating func advance(_ n: Int) throws {
        guard n <= bytes.count - pos else { throw ProtoError("truncated field") }
        pos += n
    }
}
