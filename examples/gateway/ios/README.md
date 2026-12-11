# iOS / Swift example

A Swift package with:

- `GatewayClient` ([Sources/GatewayClient/GatewayClient.swift](Sources/GatewayClient/GatewayClient.swift)):
  the gateway API on `URLSession` with async/await: `get`, `put` (TTL,
  only-if-absent), `delete`, `incr`, `mget`, `publish`, and `subscribe` as an
  `AsyncThrowingStream` over Server-Sent Events. iOS 16+, macOS 13+.
- `gateway-demo` ([Sources/GatewayDemo/main.swift](Sources/GatewayDemo/main.swift)):
  a command-line run of each call, on macOS.

It was not built in this repository's CI: it needs Xcode 15 (Swift 5.9) or
newer.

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
