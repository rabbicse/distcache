# iOS / Swift example

A Swift package with:

- `GatewayClient` ([Sources/GatewayClient/GatewayClient.swift](Sources/GatewayClient/GatewayClient.swift)):
  the gateway API on `URLSession` with async/await: `get`, `put` (TTL,
  only-if-absent), `delete`, `incr`, `mget`, `publish`, and `subscribe` as an
  `AsyncThrowingStream` over Server-Sent Events. iOS 16+, macOS 13+.
  `batch` sends many operations in one request (`POST /v1/batch`), and
  `GatewayFormat.protobuf` switches every call to protobuf bodies
  (`application/x-protobuf`, schema `gateway/proto/gateway.proto`), with a
  small codec in `ProtoWire.swift` and no dependency.
- `gateway-demo` ([Sources/GatewayDemo/main.swift](Sources/GatewayDemo/main.swift)):
  a command-line run of each call, on macOS.

It needs Xcode 15 (Swift 5.9) or newer. The codec and client tests also run
on Linux (`swift test`, the `swift:6.0` image); `subscribe` and the demo's
certificate override are Apple-only. This repository's CI does not run them.

## Test

```sh
cd examples/gateway/ios
swift test
```

The tests check the protobuf bytes exactly, malformed and truncated bodies,
and the client against a stubbed `URLProtocol`. They do not need a gateway.

## Run the demo on a Mac

Start DistCache and the gateway (see [docs/guides/09-gateway.md](../../../docs/guides/09-gateway.md)), then:

```sh
cd examples/gateway/ios
GATEWAY_URL=https://localhost:8443 GATEWAY_TOKEN=dcg_... swift run gateway-demo
# with the gateway's --dev-self-signed certificate (local only):
GATEWAY_INSECURE=1 GATEWAY_URL=https://localhost:8443 GATEWAY_TOKEN=dcg_... swift run gateway-demo
```

## Use it in an app

Add the package (File > Add Package Dependencies > Add Local, or a Git URL),
link `GatewayClient`, then:

```swift
let client = GatewayClient(base: URL(string: "https://cache.example.com:8443")!, token: token)
try await client.put("profile", Data(json), ttl: 3600)
let value = try await client.get("profile")
for try await message in client.subscribe("inbox") { ... }
```


## Batch and protobuf

```swift
let client = GatewayClient(base: base, token: token, format: .protobuf)
let results = try await client.batch([
    .put("a", Data("1".utf8), ttl: 60),
    .incr("visits", by: 2),
    .mget(["a", "visits", "missing"]),
])
for r in results {
    switch r.outcome {
    case .counter(let n): print("counter", n)
    case .values(let v): print("values", v)       // nil for a missing key
    case .failed(let e): print("failed", e)       // this op only
    default: break
    }
}
```

- One request costs one rate-limit token per operation. The batch runs
  pipelined and is **not atomic**; a failed operation does not fail the
  others, and a malformed batch is refused whole with a 400.
- The server allows 100 operations by default (`max-batch`).
- The answers come back in the order sent. JSON text is sent as UTF-8 and
  binary data as base64, so use protobuf for binary values.

- Get the token from your own backend after the user signs in, one token per
  user, and keep it in the Keychain. The gateway confines it to that user's
  key prefix.
- **HTTP/3**: `URLSession` uses HTTP/3 (QUIC) by itself when the gateway
  advertises it with `Alt-Svc` and the network lets UDP through, and falls
  back to HTTP/2 otherwise. `assumesHTTP3Capable` (set on every request
  here) lets it try QUIC on the first request. Nothing else is needed in
  the app; the gateway serves HTTP/3 on UDP 8443 by default, so let UDP
  through to it.
- On iOS a subscription ends when the app goes to the background; subscribe
  again in `sceneDidBecomeActive` and re-read what you show.
- A 429 carries `retryAfter` (seconds).
- Do not ship `TrustAnyCertificate`: give the gateway a real certificate.
  App Transport Security requires one anyway.
