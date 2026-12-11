// GatewayClient: the distcache-gateway API over URLSession, with async/await.
//
// URLSession negotiates HTTP/2 over TLS, and switches to HTTP/3 (QUIC) on
// its own when the gateway advertises it with Alt-Svc. Setting
// `assumesHTTP3Capable` on requests lets it try HTTP/3 on the very first
// request instead of after the first answer.

import Foundation

/// A value read from the gateway.
public struct GatewayValue: Decodable, Sendable {
    public let key: String
    public let value: String
    /// "utf8" or "base64".
    public let encoding: String

    /// The value's bytes, decoding base64 when needed.
    public var data: Data {
        encoding == "base64" ? (Data(base64Encoded: value) ?? Data()) : Data(value.utf8)
    }
}

/// A message from a subscription.
public struct GatewayMessage: Decodable, Sendable {
    public let channel: String
    public let data: String
    public let encoding: String
}

/// An error answer: `{"error":{"code","message"}}` with its HTTP status.
public struct GatewayError: Error, Decodable, Sendable, CustomStringConvertible {
    public var status = 0
    public let code: String
    public let message: String
    /// Seconds to wait after a 429, from Retry-After.
    public var retryAfter: Int?

    enum CodingKeys: String, CodingKey { case code, message }

    public var description: String { "\(status) \(code): \(message)" }
}

private struct ErrorBody: Decodable { let error: GatewayError }

public final class GatewayClient: Sendable {
    private let base: URL
    private let token: String
    private let session: URLSession

    /// - Parameters:
    ///   - base: the gateway, e.g. https://cache.example.com:8443
    ///   - token: the bearer token for this user (from your backend, kept in the Keychain)
    ///   - session: a URLSession; pass one with a delegate to trust a dev certificate
    public init(base: URL, token: String, session: URLSession = .shared) {
        self.base = base
        self.token = token
        self.session = session
    }

    private func request(_ method: String, _ path: String, query: [URLQueryItem] = [], body: Data? = nil, json: Bool = false) -> URLRequest {
        var comps = URLComponents(url: base, resolvingAgainstBaseURL: false)!
        // percentEncodedPath keeps "/" inside a key escaped as %2F.
        comps.percentEncodedPath = path
        if !query.isEmpty { comps.queryItems = query }
        var req = URLRequest(url: comps.url!)
        req.httpMethod = method
        req.setValue("Bearer \(token)", forHTTPHeaderField: "Authorization")
        req.assumesHTTP3Capable = true
        req.timeoutInterval = 15
        if let body {
            req.httpBody = body
            req.setValue(json ? "application/json" : "application/octet-stream", forHTTPHeaderField: "Content-Type")
        }
        return req
    }

    private static func escape(_ name: String) -> String {
        var allowed = CharacterSet.urlPathAllowed
        allowed.remove(charactersIn: "/?#%")
        return name.addingPercentEncoding(withAllowedCharacters: allowed) ?? name
    }

    /// Sends a request; returns the body of a 2xx, throws GatewayError otherwise.
    private func send(_ req: URLRequest, allow404: Bool = false) async throws -> Data? {
        let (data, resp) = try await session.data(for: req)
        let http = resp as! HTTPURLResponse
        if (200..<300).contains(http.statusCode) { return data }
        if allow404 && http.statusCode == 404 { return nil }
        var err = (try? JSONDecoder().decode(ErrorBody.self, from: data).error)
            ?? GatewayError(code: "http_\(http.statusCode)", message: HTTPURLResponse.localizedString(forStatusCode: http.statusCode))
        err.status = http.statusCode
        err.retryAfter = http.value(forHTTPHeaderField: "Retry-After").flatMap(Int.init)
        throw err
    }

    /// GET /v1/kv/{key}; nil when the key does not exist.
    public func get(_ key: String) async throws -> GatewayValue? {
        guard let data = try await send(request("GET", "/v1/kv/" + Self.escape(key)), allow404: true) else { return nil }
        return try JSONDecoder().decode(GatewayValue.self, from: data)
    }

    /// PUT /v1/kv/{key} with the raw bytes; ttl in seconds. Returns false
    /// when onlyIfAbsent is set and the key exists (412).
    @discardableResult
    public func put(_ key: String, _ value: Data, ttl: Int? = nil, onlyIfAbsent: Bool = false) async throws -> Bool {
        var q: [URLQueryItem] = []
        if let ttl { q.append(URLQueryItem(name: "ttl", value: String(ttl))) }
        if onlyIfAbsent { q.append(URLQueryItem(name: "nx", value: "true")) }
        do {
            _ = try await send(request("PUT", "/v1/kv/" + Self.escape(key), query: q, body: value))
            return true
        } catch let e as GatewayError where e.status == 412 {
            return false
        }
    }

    /// DELETE /v1/kv/{key}; returns how many keys were removed.
    @discardableResult
    public func delete(_ key: String) async throws -> Int {
        struct R: Decodable { let deleted: Int }
        let data = try await send(request("DELETE", "/v1/kv/" + Self.escape(key)))!
        return try JSONDecoder().decode(R.self, from: data).deleted
    }

    /// POST /v1/kv/{key}/incr?by=N; returns the new value.
    public func incr(_ key: String, by: Int64 = 1) async throws -> Int64 {
        struct R: Decodable { let value: Int64 }
        let data = try await send(request("POST", "/v1/kv/" + Self.escape(key) + "/incr", query: [URLQueryItem(name: "by", value: String(by))]))!
        return try JSONDecoder().decode(R.self, from: data).value
    }

    /// POST /v1/mget; nil entries are missing keys.
    public func mget(_ keys: [String]) async throws -> [GatewayValue?] {
        struct R: Decodable { let values: [GatewayValue?] }
        let body = try JSONEncoder().encode(["keys": keys])
        let data = try await send(request("POST", "/v1/mget", body: body, json: true))!
        return try JSONDecoder().decode(R.self, from: data).values
    }

    /// POST /v1/publish/{channel}; returns how many subscribers received it.
    @discardableResult
    public func publish(_ channel: String, _ message: Data) async throws -> Int {
        struct R: Decodable { let receivers: Int }
        let data = try await send(request("POST", "/v1/publish/" + Self.escape(channel), body: message))!
        return try JSONDecoder().decode(R.self, from: data).receivers
    }

    /// GET /v1/subscribe/{channel} as Server-Sent Events. The stream ends
    /// when the task is cancelled or the gateway closes it; reconnect then.
    public func subscribe(_ channel: String) -> AsyncThrowingStream<GatewayMessage, Error> {
        var req = request("GET", "/v1/subscribe/" + Self.escape(channel))
        req.timeoutInterval = 24 * 3600 // the gateway sends a keep-alive every 15 s
        req.setValue("text/event-stream", forHTTPHeaderField: "Accept")
        let session = self.session
        return AsyncThrowingStream { continuation in
            let task = Task {
                do {
                    let (bytes, resp) = try await session.bytes(for: req)
                    guard let http = resp as? HTTPURLResponse, http.statusCode == 200 else {
                        throw GatewayError(status: (resp as? HTTPURLResponse)?.statusCode ?? 0, code: "subscribe_failed", message: "the gateway refused the subscription")
                    }
                    var event = ""
                    for try await line in bytes.lines {
                        // bytes.lines drops empty lines, so each data line
                        // is handled as it arrives.
                        if line.hasPrefix("event: ") {
                            event = String(line.dropFirst(7))
                        } else if line.hasPrefix("data: ") {
                            let payload = Data(line.dropFirst(6).utf8)
                            if event == "message" {
                                continuation.yield(try JSONDecoder().decode(GatewayMessage.self, from: payload))
                            } else if event == "error" {
                                throw GatewayError(status: 200, code: "stream_closed", message: String(decoding: payload, as: UTF8.self))
                            }
                        }
                    }
                    continuation.finish()
                } catch {
                    continuation.finish(throwing: error)
                }
            }
            continuation.onTermination = { _ in task.cancel() }
        }
    }
}
