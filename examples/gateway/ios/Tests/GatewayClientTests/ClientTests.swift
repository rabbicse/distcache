import XCTest
@testable import GatewayClient
#if canImport(FoundationNetworking)
import FoundationNetworking
#endif

/// Answers every request from `handler`, so the client runs without a gateway.
final class StubProtocol: URLProtocol {
    typealias Handler = (URLRequest, Data) -> (status: Int, headers: [String: String], body: Data)
    nonisolated(unsafe) static var handler: Handler?
    nonisolated(unsafe) static var requests: [(request: URLRequest, body: Data)] = []

    override class func canInit(with request: URLRequest) -> Bool { true }
    override class func canonicalRequest(for request: URLRequest) -> URLRequest { request }
    override func stopLoading() {}

    override func startLoading() {
        let body = Self.readBody(request)
        Self.requests.append((request, body))
        let (status, headers, data) = Self.handler!(request, body)
        let resp = HTTPURLResponse(url: request.url!, statusCode: status, httpVersion: "HTTP/1.1", headerFields: headers)!
        client?.urlProtocol(self, didReceive: resp, cacheStoragePolicy: .notAllowed)
        client?.urlProtocol(self, didLoad: data)
        client?.urlProtocolDidFinishLoading(self)
    }

    /// Apple's URLSession turns httpBody into a stream before a URLProtocol sees it.
    private static func readBody(_ request: URLRequest) -> Data {
        if let body = request.httpBody { return body }
        guard let stream = request.httpBodyStream else { return Data() }
        stream.open()
        defer { stream.close() }
        var out = Data()
        var buf = [UInt8](repeating: 0, count: 4096)
        while stream.hasBytesAvailable {
            let n = stream.read(&buf, maxLength: buf.count)
            if n <= 0 { break }
            out.append(buf, count: n)
        }
        return out
    }
}

final class ClientTests: XCTestCase {
    private let base = URL(string: "https://gw.test:8443")!

    private func client(_ format: GatewayFormat) -> GatewayClient {
        let config = URLSessionConfiguration.ephemeral
        config.protocolClasses = [StubProtocol.self]
        StubProtocol.requests = []
        return GatewayClient(base: base, token: "dcg_t", session: URLSession(configuration: config), format: format)
    }

    private func proto(_ body: [UInt8], status: Int = 200) -> (status: Int, headers: [String: String], body: Data) {
        (status, ["Content-Type": "application/x-protobuf"], Data(body))
    }

    private func json(_ text: String, status: Int = 200) -> (status: Int, headers: [String: String], body: Data) {
        (status, ["Content-Type": "application/json"], Data(text.utf8))
    }

    func testProtobufBatchSendsTheRightHeadersAndBody() async throws {
        let c = client(.protobuf)
        StubProtocol.handler = { _, _ in
            // OpResult{200, counter:42}
            self.proto([0x0A, 0x05, 0x08, 0xC8, 0x01, 0x30, 0x2A])
        }
        let results = try await c.batch([.incr("visits", by: 2)])
        let sent = try XCTUnwrap(StubProtocol.requests.first)
        XCTAssertEqual(sent.request.httpMethod, "POST")
        XCTAssertEqual(sent.request.url?.path, "/v1/batch")
        XCTAssertEqual(sent.request.value(forHTTPHeaderField: "Content-Type"), "application/x-protobuf")
        XCTAssertEqual(sent.request.value(forHTTPHeaderField: "Accept"), "application/x-protobuf")
        XCTAssertEqual(sent.request.value(forHTTPHeaderField: "Authorization"), "Bearer dcg_t")
        // IncrOp{key:"visits", by:2}
        XCTAssertEqual([UInt8](sent.body), [0x0A, 0x0C, 0x22, 0x0A, 0x0A, 0x06, 0x76, 0x69, 0x73, 0x69, 0x74, 0x73, 0x10, 0x02])
        guard case .counter(42) = results[0].outcome else { return XCTFail("\(results)") }
    }

    func testJSONBatchRoundTrip() async throws {
        let c = client(.json)
        StubProtocol.handler = { _, _ in
            self.json("""
            {"results":[
              {"status":200,"key":"a","value":"1","encoding":"utf8"},
              {"status":412,"error":{"code":"precondition_failed","message":"the key exists (nx)"}},
              {"status":200,"value":42},
              {"status":200,"values":[{"key":"a","value":"1","encoding":"utf8"},null]},
              {"status":200,"receivers":3}
            ]}
            """)
        }
        let results = try await c.batch([
            .get("a"), .put("b", Data("x".utf8), nx: true), .incr("n"), .mget(["a", "z"]), .publish("room", Data("hi".utf8)),
        ])
        let sent = try XCTUnwrap(StubProtocol.requests.first)
        XCTAssertEqual(sent.request.value(forHTTPHeaderField: "Content-Type"), "application/json")
        XCTAssertNil(sent.request.value(forHTTPHeaderField: "Accept"))
        let ops = try XCTUnwrap(JSONSerialization.jsonObject(with: sent.body) as? [String: Any])["ops"] as? [[String: Any]]
        XCTAssertEqual(ops?.map { $0["op"] as? String ?? "" }, ["get", "put", "incr", "mget", "publish"])
        XCTAssertEqual(ops?[1]["nx"] as? Bool, true)
        XCTAssertNil(ops?[2]["by"], "the default step is left out")

        XCTAssertEqual(results.map(\.status), [200, 412, 200, 200, 200])
        guard case .value(let v) = results[0].outcome else { return XCTFail("\(results[0])") }
        XCTAssertEqual(v.value, "1")
        guard case .failed(let e) = results[1].outcome else { return XCTFail("\(results[1])") }
        XCTAssertEqual(e.code, "precondition_failed")
        XCTAssertEqual(e.status, 412)
        guard case .counter(42) = results[2].outcome else { return XCTFail("\(results[2])") }
        guard case .values(let vs) = results[3].outcome else { return XCTFail("\(results[3])") }
        XCTAssertEqual(vs.count, 2)
        XCTAssertNil(vs[1])
        guard case .receivers(3) = results[4].outcome else { return XCTFail("\(results[4])") }
    }

    func testJSONBatchRefusesAnAnswerOfTheWrongLength() async {
        let c = client(.json)
        StubProtocol.handler = { _, _ in self.json(#"{"results":[]}"#) }
        do {
            _ = try await c.batch([.get("a")])
            XCTFail("expected an error")
        } catch {}
    }

    func testBatchRefusedWhole() async {
        let c = client(.protobuf)
        StubProtocol.handler = { _, _ in
            // Error{code:"bad_request", message:"too many ops"}
            self.proto([0x0A, 0x0B] + Array("bad_request".utf8) + [0x12, 0x0C] + Array("too many ops".utf8), status: 400)
        }
        do {
            _ = try await c.batch([])
            XCTFail("expected a GatewayError")
        } catch let e as GatewayError {
            XCTAssertEqual(e.status, 400)
            XCTAssertEqual(e.code, "bad_request")
            XCTAssertEqual(e.message, "too many ops")
        } catch {
            XCTFail("\(error)")
        }
    }

    func testRateLimitCarriesRetryAfter() async {
        let c = client(.json)
        StubProtocol.handler = { _, _ in
            (429, ["Content-Type": "application/json", "Retry-After": "7"],
             Data(#"{"error":{"code":"rate_limited","message":"slow down"}}"#.utf8))
        }
        do {
            _ = try await c.incr("n")
            XCTFail("expected a GatewayError")
        } catch let e as GatewayError {
            XCTAssertEqual(e.status, 429)
            XCTAssertEqual(e.retryAfter, 7)
        } catch {
            XCTFail("\(error)")
        }
    }

    func testProtobufSinglesUsePayloadAndTypedAnswers() async throws {
        let c = client(.protobuf)
        StubProtocol.handler = { req, _ in
            switch (req.httpMethod ?? "", req.url?.path ?? "") {
            case ("PUT", _): return self.proto([0x08, 0x01])                       // PutResponse{stored:true}
            case ("GET", _): return self.proto([0x0A, 0x01, 0x6B, 0x12, 0x02, 0xFF, 0x00]) // Value{k, ff 00}
            case ("DELETE", _): return self.proto([0x08, 0x01])                    // DeleteResponse{deleted:1}
            case ("POST", let p) where p.hasSuffix("/incr"): return self.proto([0x08, 0x2B]) // IncrResponse{43}
            case ("POST", let p) where p.hasPrefix("/v1/mget"):
                return self.proto([0x0A, 0x05, 0x0A, 0x01, 0x61, 0x18, 0x00])     // one Value{key:a, found:false}
            default: return self.proto([0x08, 0x02])                               // PublishResponse{2}
            }
        }
        let stored = try await c.put("k", Data("v".utf8), ttl: 30)
        XCTAssertTrue(stored)
        let put = try XCTUnwrap(StubProtocol.requests.first)
        XCTAssertEqual(put.request.value(forHTTPHeaderField: "Content-Type"), "application/x-protobuf")
        XCTAssertEqual([UInt8](put.body), [0x0A, 0x01, 0x76], "Payload{data:v}")
        XCTAssertEqual(put.request.url?.query, "ttl=30")

        let got = try await c.get("k")
        XCTAssertEqual(got?.data, Data([0xFF, 0x00]))
        let deleted = try await c.delete("k")
        XCTAssertEqual(deleted, 1)
        let n = try await c.incr("n")
        XCTAssertEqual(n, 43)
        let values = try await c.mget(["a"])
        XCTAssertEqual(values.count, 1)
        XCTAssertNil(values[0])
        let receivers = try await c.publish("room", Data("x".utf8))
        XCTAssertEqual(receivers, 2)
    }

    func testGetOfAMissingKeyIsNil() async throws {
        for format in [GatewayFormat.json, .protobuf] {
            let c = client(format)
            StubProtocol.handler = { _, _ in
                format == .json
                    ? self.json(#"{"error":{"code":"not_found","message":"no such key"}}"#, status: 404)
                    : self.proto([0x0A, 0x09] + Array("not_found".utf8), status: 404)
            }
            let value = try await c.get("missing")
            XCTAssertNil(value)
        }
    }

    func testKeysWithSlashesStayOneSegment() async throws {
        let c = client(.json)
        StubProtocol.handler = { _, _ in self.json(#"{"key":"a/b","value":"1","encoding":"utf8"}"#) }
        _ = try await c.get("a/b")
        XCTAssertEqual(StubProtocol.requests.first?.request.url?.absoluteString, "https://gw.test:8443/v1/kv/a%2Fb")
    }
}
