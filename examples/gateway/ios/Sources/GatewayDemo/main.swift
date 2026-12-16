// gateway-demo: exercises GatewayClient against a running gateway.
//
//   GATEWAY_URL=https://localhost:8443 GATEWAY_TOKEN=dcg_... swift run gateway-demo
//
// GATEWAY_INSECURE=1 trusts any certificate, for the gateway's
// --dev-self-signed certificate only. Never ship that in an app.

import Foundation
import GatewayClient
#if canImport(FoundationNetworking)
import FoundationNetworking
#endif

#if !canImport(FoundationNetworking)
/// Trusts any server certificate: for a local dev gateway only.
final class TrustAnyCertificate: NSObject, URLSessionDelegate {
    func urlSession(_ session: URLSession, didReceive challenge: URLAuthenticationChallenge) async
        -> (URLSession.AuthChallengeDisposition, URLCredential?)
    {
        guard let trust = challenge.protectionSpace.serverTrust else { return (.performDefaultHandling, nil) }
        return (.useCredential, URLCredential(trust: trust))
    }
}
#endif

let env = ProcessInfo.processInfo.environment
guard let token = env["GATEWAY_TOKEN"], let base = URL(string: env["GATEWAY_URL"] ?? "https://localhost:8443") else {
    print("set GATEWAY_TOKEN (and GATEWAY_URL)")
    exit(2)
}
#if !canImport(FoundationNetworking)
let session = env["GATEWAY_INSECURE"] == "1"
    ? URLSession(configuration: .ephemeral, delegate: TrustAnyCertificate(), delegateQueue: nil)
    : URLSession(configuration: .ephemeral)
#else
// Linux: no certificate override; use a certificate the system trusts.
let session = URLSession(configuration: .ephemeral)
#endif
let client = GatewayClient(base: base, token: token, session: session)

do {
    try await client.put("greeting", Data("hello from Swift".utf8), ttl: 300)
    print("OK put")
    if let v = try await client.get("greeting") { print("OK get:", String(decoding: v.data, as: UTF8.self)) }
    print("OK incr:", try await client.incr("visits"))
    print("OK mget:", try await client.mget(["greeting", "visits", "missing"]).map { $0?.value ?? "nil" })

    // Subscribe, publish once, print the message, stop.
    let listener = Task {
        for try await m in client.subscribe("room") {
            print("OK message on \(m.channel):", m.data)
            break
        }
    }
    try await Task.sleep(for: .milliseconds(500))
    print("OK publish, receivers:", try await client.publish("room", Data("hi from Swift".utf8)))
    try await listener.value
    print("OK delete:", try await client.delete("greeting"))
} catch {
    print("FAILED:", error)
    exit(1)
}
