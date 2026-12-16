// POST /v1/batch: many operations in one request, as JSON or protobuf.
// See docs/guides/09-gateway.md, "Batches".

import Foundation

/// One operation of a batch. Keys and channels are the app's own names; the
/// gateway adds the token's prefix.
public enum BatchOp: Sendable, Equatable {
    case get(String)
    /// `ttl` in seconds; `nx` stores only if the key is absent, `xx` only if it exists.
    case put(String, Data, ttl: Int? = nil, nx: Bool = false, xx: Bool = false)
    case delete(String)
    case incr(String, by: Int64 = 1)
    case mget([String])
    case publish(String, Data)
}

/// What one op of a batch answered. A failed op does not fail the batch: its
/// result is `.failed` and the others run.
public enum BatchOutcome: Sendable {
    /// `get`; a missing key is `.failed` with status 404.
    case value(GatewayValue)
    /// `put`; false is a refused `nx` or `xx` (status 412).
    case stored(Bool)
    case deleted(Int)
    /// `incr`: the value after the increment.
    case counter(Int64)
    /// `mget`: nil entries are missing keys.
    case values([GatewayValue?])
    /// `publish`
    case receivers(Int)
    case failed(GatewayError)
}

public struct BatchResult: Sendable {
    /// The HTTP status the op's own route would have answered.
    public let status: Int
    public let outcome: BatchOutcome
}

enum BatchCodec {
    // MARK: protobuf

    static func encodeProtobuf(_ ops: [BatchOp]) -> Data {
        var batch = PBWriter()
        for op in ops {
            batch.message(1) { o in
                switch op {
                case .get(let key):
                    o.message(1) { $0.string(1, key) }
                case .put(let key, let value, let ttl, let nx, let xx):
                    o.message(2) { p in
                        p.string(1, key)
                        p.blob(2, value)
                        if let ttl { p.int(3, Int64(ttl)) }
                        p.bool(4, nx)
                        p.bool(5, xx)
                    }
                case .delete(let key):
                    o.message(3) { $0.string(1, key) }
                case .incr(let key, let by):
                    o.message(4) { i in
                        i.string(1, key)
                        if by != 1 { i.int(2, by) }
                    }
                case .mget(let keys):
                    o.message(5) { m in for k in keys { m.always(1, Data(k.utf8)) } }
                case .publish(let channel, let message):
                    o.message(6) { p in
                        p.string(1, channel)
                        p.blob(2, message)
                    }
                }
            }
        }
        return batch.data
    }

    static func decodeProtobuf(_ body: Data) throws -> [BatchResult] {
        var results: [BatchResult] = []
        var r = PBReader(body)
        while let (field, wire) = try r.next() {
            if field == 1 && wire == 2 {
                results.append(try decodeResult(try r.lengthDelimited()))
            } else {
                try r.skip(wire: wire)
            }
        }
        return results
    }

    private static func decodeResult(_ body: Data) throws -> BatchResult {
        var status = 0
        var outcome: BatchOutcome?
        var r = PBReader(body)
        while let (field, wire) = try r.next() {
            switch (field, wire) {
            case (1, 0): status = Int(try r.varint())
            case (2, 2): outcome = .failed(try WireMessages.decodeError(try r.lengthDelimited()))
            case (3, 2): outcome = .value(try WireMessages.decodeValue(try r.lengthDelimited()).value)
            case (4, 0): outcome = .stored(try r.bool())
            case (5, 0): outcome = .deleted(Int(try r.int64()))
            case (6, 0): outcome = .counter(try r.int64())
            case (7, 2): outcome = .values(try WireMessages.decodeValues(try r.lengthDelimited()))
            case (8, 0): outcome = .receivers(Int(try r.int64()))
            default: try r.skip(wire: wire)
            }
        }
        guard var outcome else { throw ProtoError("an op result has no member") }
        if case .failed(var e) = outcome {
            e.status = status
            outcome = .failed(e)
        }
        return BatchResult(status: status, outcome: outcome)
    }

    // MARK: JSON

    static func encodeJSON(_ ops: [BatchOp]) throws -> Data {
        let list: [[String: Any]] = ops.map { (op: BatchOp) -> [String: Any] in
            switch op {
            case .get(let key):
                return ["op": "get", "key": key]
            case .put(let key, let value, let ttl, let nx, let xx):
                var d: [String: Any] = ["op": "put", "key": key]
                addValue(&d, "value", value)
                if let ttl { d["ttl"] = ttl }
                if nx { d["nx"] = true }
                if xx { d["xx"] = true }
                return d
            case .delete(let key):
                return ["op": "delete", "key": key]
            case .incr(let key, let by):
                return by == 1 ? ["op": "incr", "key": key] : ["op": "incr", "key": key, "by": by]
            case .mget(let keys):
                return ["op": "mget", "keys": keys]
            case .publish(let channel, let message):
                var d: [String: Any] = ["op": "publish", "channel": channel]
                addValue(&d, "message", message)
                return d
            }
        }
        return try JSONSerialization.data(withJSONObject: ["ops": list])
    }

    /// Text goes as UTF-8, anything else as base64.
    private static func addValue(_ d: inout [String: Any], _ name: String, _ data: Data) {
        if let text = String(data: data, encoding: .utf8) {
            d[name] = text
        } else {
            d[name] = data.base64EncodedString()
            d["encoding"] = "base64"
        }
    }

    /// The answer's shape depends on the op, so each result is read as that op's.
    static func decodeJSON(_ body: Data, for ops: [BatchOp]) throws -> [BatchResult] {
        guard let root = try JSONSerialization.jsonObject(with: body) as? [String: Any],
              let list = root["results"] as? [[String: Any]], list.count == ops.count
        else { throw ProtoError("the batch answer does not match the request") }
        return try zip(ops, list).map { op, item in
            let status = item["status"] as? Int ?? 0
            if let e = item["error"] as? [String: Any] {
                let err = GatewayError(status: status, code: e["code"] as? String ?? "", message: e["message"] as? String ?? "")
                return BatchResult(status: status, outcome: .failed(err))
            }
            let outcome: BatchOutcome
            switch op {
            case .get: outcome = .value(try jsonValue(item))
            case .put: outcome = .stored(item["stored"] as? Bool ?? false)
            case .delete: outcome = .deleted(item["deleted"] as? Int ?? 0)
            case .incr: outcome = .counter((item["value"] as? NSNumber)?.int64Value ?? 0)
            case .mget:
                let values = item["values"] as? [Any] ?? []
                outcome = .values(try values.map { v in
                    guard let m = v as? [String: Any] else { return nil }
                    return try jsonValue(m)
                })
            case .publish: outcome = .receivers(item["receivers"] as? Int ?? 0)
            }
            return BatchResult(status: status, outcome: outcome)
        }
    }

    private static func jsonValue(_ m: [String: Any]) throws -> GatewayValue {
        guard let key = m["key"] as? String, let value = m["value"] as? String else {
            throw ProtoError("a value is missing its key or value")
        }
        return GatewayValue(key: key, value: value, encoding: m["encoding"] as? String ?? "utf8")
    }
}
