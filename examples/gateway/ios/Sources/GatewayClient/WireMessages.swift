// The single-route messages of gateway.proto, for GatewayFormat.protobuf.

import Foundation

enum WireMessages {
    /// Payload { bytes data = 1 }: the body of a PUT and of a publish.
    static func payload(_ data: Data) -> Data {
        var w = PBWriter()
        w.blob(1, data)
        return w.data
    }

    /// MGetRequest { repeated string keys = 1 }
    static func mgetRequest(_ keys: [String]) -> Data {
        var w = PBWriter()
        for k in keys { w.always(1, Data(k.utf8)) }
        return w.data
    }

    /// Error { string code = 1; string message = 2 }
    static func decodeError(_ body: Data) throws -> GatewayError {
        var code = "", message = ""
        var r = PBReader(body)
        while let (field, wire) = try r.next() {
            switch (field, wire) {
            case (1, 2): code = try r.string()
            case (2, 2): message = try r.string()
            default: try r.skip(wire: wire)
            }
        }
        return GatewayError(code: code, message: message)
    }

    /// Value { string key = 1; bytes value = 2; bool found = 3 }
    static func decodeValue(_ body: Data) throws -> (value: GatewayValue, found: Bool) {
        var key = ""
        var data = Data()
        var found = false
        var r = PBReader(body)
        while let (field, wire) = try r.next() {
            switch (field, wire) {
            case (1, 2): key = try r.string()
            case (2, 2): data = try r.lengthDelimited()
            case (3, 0): found = try r.bool()
            default: try r.skip(wire: wire)
            }
        }
        return (GatewayValue(key: key, data: data), found)
    }

    /// MGetResponse { repeated Value values = 1 }: a missing key is nil.
    static func decodeValues(_ body: Data) throws -> [GatewayValue?] {
        var out: [GatewayValue?] = []
        var r = PBReader(body)
        while let (field, wire) = try r.next() {
            if field == 1 && wire == 2 {
                let v = try decodeValue(try r.lengthDelimited())
                out.append(v.found ? v.value : nil)
            } else {
                try r.skip(wire: wire)
            }
        }
        return out
    }

    /// A message whose one field is a varint: PutResponse.stored (1),
    /// DeleteResponse.deleted (1), IncrResponse.value (1),
    /// PublishResponse.receivers (1). An absent field is zero.
    static func decodeCounter(_ body: Data) throws -> Int64 {
        var n: Int64 = 0
        var r = PBReader(body)
        while let (field, wire) = try r.next() {
            if field == 1 && wire == 0 { n = try r.int64() } else { try r.skip(wire: wire) }
        }
        return n
    }
}
