# Guide 11 — Connecting web, Android and iOS apps

This guide is for the developer of an app that runs on a user's device and
needs DistCache: a web page, an Android app or an iPhone app. It shows how
the pieces fit and what each platform needs. The gateway's settings, the
token file and the full API are in [guide 9](09-gateway.md); this guide
points there rather than repeating them.

## 1. The shape of it

```
  app (browser, Android, iOS)
     |  HTTPS: JSON or protobuf, Authorization: Bearer <user token>
     v
  distcache-gateway  (public side, TCP + UDP 8443)
     |  RESP, upstream password (never leaves this host)
     v
  DistCache          (private network)

  your backend  --signs the user in, issues the token, updates the token file
```

Three rules follow from the gateway's design:

- **The app never gets the DistCache password.** A phone app can be unpacked
  and its traffic replayed, so anything in it is public. The app holds only
  a bearer token. The upstream password stays with the gateway
  (`upstream-password-file`, `DISTCACHE_GATEWAY_UPSTREAM_PASSWORD`, or
  `/run/secrets/distcache_password`).
- **A token reaches one user's keys and a fixed set of operations.** The
  gateway prepends the token's `key_prefix` to every key and
  `channel_prefix` to every channel. The app names only the part after the
  prefix, and cannot send a raw command.
- **The gateway does not sign users in.** Your backend does that, then hands
  the app a token ([section 2](#2-issuing-tokens)).

If you would rather keep the cache entirely behind your own server, that
works too: the [full-stack demo](../../examples/fullstack/README.md) has a Go
backend that talks to DistCache with go-redis and gives browsers and an
Android client its own JSON API and a session cookie. Use the gateway when
the app should read and write the cache directly, with live updates and
without a backend hop per request.

## 2. Issuing tokens

The gateway reads its tokens from a JSON file ([guide 9, section
5](09-gateway.md#5-the-token-file)). It stores only the SHA-256 of each
token, never the token. There is no issuing endpoint in the gateway; your
backend does these steps when a user signs in:

1. Generate a token: 256 random bits. `distcache-gateway gen-token` prints
   one in the `dcg_...` form together with its SHA-256 and a token-file
   entry; `distcache-gateway hash-token < token.txt` hashes one you made
   yourself.
2. Add an entry with that `sha256`, a unique `name`, the user's `subject`
   and prefixes that contain it, and only the `ops` the app needs:

   ```json
   {
     "name": "web-alice",
     "sha256": "5983a60c6bd109ccc9cf66d2b8c8b9527440ca57df8a7392300bd753006f7f11",
     "subject": "alice",
     "key_prefix": "app:{sub}:",
     "channel_prefix": "app:{sub}:",
     "ops": ["read", "write", "subscribe"],
     "rate": 20,
     "burst": 50,
     "max_subscriptions": 4
   }
   ```

3. Send `SIGHUP` to the gateway. It reloads the file; if the file is
   invalid the old one stays and the error is logged. Rate-limit state
   carries over for tokens whose name and limits did not change.
4. Return the plain token to the app over your own authenticated HTTPS
   connection. It is shown once; you cannot recover it from the hash.

To revoke a token, remove its entry and send `SIGHUP`. `subject` accepts
only letters, digits and `. _ @ -`, so a user id that may hold other
characters needs mapping first.

Things to decide:

- **Prefix.** With `key_prefix` `app:{sub}:`, the app's `/v1/kv/greeting` is
  the key `app:alice:greeting`. Put the user in the prefix and give no two
  users the same one. For a cluster, a hash tag keeps one user's keys in
  one slot: `"{u:{sub}}:"` becomes `{u:alice}:`.
- **Ops.** `read`, `write`, `publish`, `subscribe`. A token that never
  publishes should not have `publish`.
- **Defence in depth.** Set `upstream_user` to a DistCache ACL user whose
  key and channel patterns match the prefix, so DistCache checks every
  command again ([guide 9, section 5](09-gateway.md#5-the-token-file)).
- **Token file churn.** The file is rewritten and reloaded by a signal, so
  a backend that issues a token per sign-in needs to manage that file
  (and expire old entries) itself. Many apps issue one token per user and
  reuse it; the guide does not prescribe either.

## 3. What every client does

The same few facts hold on every platform:

- `Authorization: Bearer <token>` on every request but `/healthz`.
- Keys and channels are relative to the token's prefix and percent-encoded
  in paths.
- Unknown query parameters are a `400`, so a misspelt `?TTL=` fails
  instead of storing a key forever.
- Errors have one shape, `{"error": {"code", "message"}}`, with a matching
  HTTP status ([guide 9, Errors](09-gateway.md#errors)).
- TLS is required, with a certificate the device trusts. There is no
  plain-HTTP mode.

## 4. Web

The page in [examples/gateway/browser](../../examples/gateway/browser/README.md)
is one static file with no build step.

Allow the page's origin on the gateway:

```sh
distcache-gateway --tokens tokens.json --tls-cert ... --tls-key ... \
  --cors-origins https://app.example.com
```

CORS is answered only for listed origins and never with credentials; the API
uses bearer tokens, not cookies.

Requests are plain `fetch`:

```js
const res = await fetch(`${base}/v1/kv/greeting?ttl=60`, {
  method: "PUT",
  headers: { Authorization: `Bearer ${token}` },
  body: "hello",
});
```

**Live updates.** `EventSource` cannot send an `Authorization` header, so the
page first trades its token for a ticket and puts the ticket in the URL:

```js
const t = await fetch(`${base}/v1/tickets`, {
  method: "POST",
  headers: { Authorization: `Bearer ${token}`, "Content-Type": "application/json" },
  body: JSON.stringify({ channel: "room" }),
}).then(r => r.json());                       // {"ticket": "...", "expires_in": 30}

const es = new EventSource(`${base}/v1/subscribe/room?ticket=${t.ticket}`);
es.addEventListener("message", e => {
  const m = JSON.parse(e.data);               // {"channel","data","encoding"}
  output.textContent = m.data;                // never innerHTML
});
```

A ticket is random, single use, valid for one channel and for 30 seconds,
so a ticket that lands in a log or the history is useless. When a stream
drops, ask for a new ticket and reconnect (the example does). An
`event: error` (`upstream_closed`, `shutting_down`) ends the stream.
Write values with `textContent`: they may come from other users.

Keep the token in memory or in whatever your app's session handling
already protects; do not put it in the URL.

With `--dev-self-signed`, browsers stay on HTTP/2 and need the certificate
accepted once. Use a real certificate for anything but a local try.

## 5. Android

[examples/gateway/android](../../examples/gateway/android/README.md) is a
Kotlin app. `GatewayClient.kt` has `get`, `put` (TTL, only-if-absent),
`delete`, `incr`, `mget`, `publish` and `subscribe` (a `Flow` over
Server-Sent Events) on OkHttp. `batch(ops, format)` sends many operations
in one request, as JSON or protobuf ([section 7](#7-batches)); the single-key
calls stay JSON. (`batch` is on the `feat/kotlin-batch-protobuf` branch until
it is merged.)

```kotlin
val client = GatewayClient.create(context, "https://cache.example.com:8443", token)
client.put("profile", json.toByteArray(), ttlSeconds = 3600)
client.subscribe("inbox").collect { message -> ... }
```

- The `Authorization` header goes on every request, including the event
  stream, so no tickets are needed.
- A `GatewayException` carries the status, the error `code` and
  `retryAfter` (seconds) for a 429.
- **HTTP/3.** OkHttp speaks HTTP/1.1 and HTTP/2 only. The example installs
  Cronet from Google Play services and puts it under OkHttp with
  `CronetInterceptor`; without Play services, `create` falls back to plain
  OkHttp (HTTP/2). The event stream uses plain OkHttp over HTTP/2: the
  example's README says streaming through Cronet was not verified.
- **Token storage.** Get the token from your backend after sign-in and keep
  it in the Android Keystore (EncryptedSharedPreferences, or DataStore with
  Tink), never in `BuildConfig`. The example takes it from
  `~/.gradle/gradle.properties` for a local try only.
- **Certificates.** Debug builds of the example trust a user-installed CA
  (`network_security_config.xml`); release builds do not. Give the gateway a
  real certificate.
- Resubscribe when the app returns to the foreground.

Build and run steps (JDK 17, Android SDK 35, `./gradlew assembleDebug`) are
in that README.

## 6. iOS

[examples/gateway/ios](../../examples/gateway/ios/README.md) is a Swift
package (iOS 16+, macOS 13+, Swift 5.9) with no dependencies. Its
`GatewayClient` runs on `URLSession` with async/await.

```swift
let client = GatewayClient(base: URL(string: "https://cache.example.com:8443")!, token: token)
try await client.put("profile", Data(json), ttl: 3600)
let value = try await client.get("profile")
for try await message in client.subscribe("inbox") { ... }
```

Beyond `get`, `put`, `delete`, `incr`, `mget` and `publish`, the client has:

- **`batch(_:)`**: many operations in one request ([section 7](#7-batches)).
  Each result has a `status` and an `outcome` (`.counter`, `.values`,
  `.failed`, and so on); a failed op is `.failed` in its own result and
  does not throw.
- **`GatewayFormat.protobuf`**: `GatewayClient(base:token:format: .protobuf)`
  switches every call to protobuf bodies ([section 8](#8-protobuf-or-json)).
  The codec is in the package (`ProtoWire.swift`), so there is no protobuf
  dependency.

```swift
let client = GatewayClient(base: base, token: token, format: .protobuf)
let results = try await client.batch([
    .put("a", Data("1".utf8), ttl: 60),
    .incr("visits", by: 2),
    .mget(["a", "visits", "missing"]),
])
```

The package's tests run with `swift test` from `examples/gateway/ios`; they
check the protobuf bytes, malformed bodies and the client against a stubbed
`URLProtocol`, and need no gateway. The package README says they also run
on Linux, and that the repository's CI does not run them.

Notes for an app:

- Keep the token in the Keychain, one per user, from your backend.
- **HTTP/3.** `URLSession` uses it by itself when the gateway advertises it
  and the network lets UDP through. The client sets `assumesHTTP3Capable` on
  each request so the first one may try QUIC.
- **Background.** A subscription ends when the app goes to the background.
  Subscribe again when the scene becomes active (`sceneDidBecomeActive`) and
  re-read what you show, since messages sent meanwhile are not replayed.
- A 429 gives `retryAfter` in seconds on the error.
- App Transport Security requires a real certificate. Do not ship
  `TrustAnyCertificate`, which the demo has for `--dev-self-signed` only.

## 7. Batches

`POST /v1/batch` runs many operations in one request, so an app that needs
ten keys at start-up pays one round trip. Operations are `get`, `put`,
`delete`, `incr`, `mget` and `publish`; the JSON body is
`{"ops": [{"op": "get", "key": "profile"}, ...]}` and the answer is
`{"results": [...]}`, one result per op in order, each with the `status` its
own route would have used. The field list is in [guide 9,
Batches](09-gateway.md#batches). The behaviour to design around:

- **One rate-limit token per op.** A batch of 50 ops needs a `burst` of at
  least 50 to run whole. Ops past an empty bucket are not run and get `429
  rate_limited` in their result; the response carries `Retry-After`.
- **Pipelined, in order, not atomic.** The ops go to DistCache as one
  pipeline, so later ops see earlier ones, but other clients' commands can
  run between them. It is not MULTI/EXEC. On a cluster, ops on different
  nodes have no fixed order relative to each other.
- **A failed op does not fail the batch.** A `404`, `409`, `412`, a `403`
  for an operation the token lacks, or an upstream error appears in that op's
  result. Check each result.
- **A malformed batch is refused whole with a 400** and nothing runs:
  invalid JSON, a wrong field type, an unknown field or op name, no ops, or
  more than `max-batch` ops (default 100). The body is limited by
  `max-body` (default 1 MiB).
- Each op gets the token's prefix and the same checks as its own route,
  including `max-value`, `max-key`, `max-mget` and `max-ttl`.

The guide 9 text says batch latency and throughput against single requests
have not been measured, so this guide makes no claim about the speed-up.

## 8. Protobuf or JSON

JSON is the default. Choose protobuf per request and per direction:

| Header | Effect |
|---|---|
| `Content-Type: application/x-protobuf` | The request body is protobuf. |
| `Accept: application/x-protobuf` | The response body is protobuf. |

- The messages are in
  [gateway/proto/gateway.proto](../../gateway/proto/gateway.proto) (package
  `distcache.gateway.v1`); generate classes with `protoc`. A body is **one
  message with no length prefix**.
- In JSON, text that is valid UTF-8 travels as text (`"encoding": "utf8"`)
  and anything else as base64. In protobuf, values are `bytes`: no
  `encoding` field and no base64. Use protobuf for binary values.
- Unknown fields are skipped, so an app built from an older `gateway.proto`
  keeps working. A body that is not well-formed protobuf is a
  `400 bad_request`. Errors come back as an `Error` message when the client
  accepts protobuf.
- A `PUT` or publish with `Content-Type: application/x-protobuf` is read as
  a `Payload` message. To store bytes that merely happen to be protobuf, send
  them as `application/octet-stream`.
- `/healthz` and `/v1/tickets` answer JSON, and event streams stay
  `text/event-stream`, whatever the client asks for.

Guide 9 says the size and speed of protobuf against JSON have not been
measured, so choose it for binary values and typed clients, not for a speed
promise. This is the gateway's protobuf option; the server's separate
protobuf port, for programs that talk to DistCache directly, is
[guide 6](06-protobuf.md).

## 9. HTTP/3

The gateway listens on TCP and UDP of the same port (8443 by default).
Over TCP it serves HTTP/2 and HTTP/1.1; over UDP, HTTP/3 (QUIC). Every TCP
response carries `Alt-Svc: h3=":8443"; ma=86400`.

- **Clients need no code.** Browsers, iOS `URLSession` and Cronet (Android)
  see `Alt-Svc` on the first answer and move later requests to HTTP/3 by
  themselves. When UDP is blocked on the way, they stay on HTTP/2.
- **Open UDP 8443** to the gateway in your firewall and load balancer, as
  well as TCP. `--http3 auto` (default) serves HTTP/3 and carries on with
  TCP only if the UDP socket cannot be opened; `on` refuses to start
  without it; `off` serves TCP only and sends no `Alt-Svc`.
- **0-RTT is not implemented.** A new HTTP/3 connection costs one round trip
  for the handshake.
- On Linux hosts, raise the UDP buffer caps (`net.core.rmem_max`,
  `net.core.wmem_max`) as [guide 9, section 2](09-gateway.md#udp-buffer-sizes)
  describes.
- Browsers use HTTP/3 only with a certificate they trust, so the
  `--dev-self-signed` certificate keeps them on HTTP/2.

## 10. Rate limits and 429

Each token has a token bucket: `rate` requests per second (default 20) and
`burst` (default twice the rate). When it is empty the gateway answers
`429 rate_limited` with `Retry-After` in seconds. In a batch, each op takes a
token. Event streams are limited separately: `max_subscriptions` per token
(default 4) and `max-streams` across all tokens (default 1000), answered
`429` or `503` `too_many_streams`.

In the app:

- Wait for `Retry-After` before retrying that request, then add jitter.
  Android's `GatewayException.retryAfter` and iOS's `GatewayError.retryAfter`
  hold it.
- Count your own requests: a screen that loads ten keys should use one
  `mget` or one batch, not ten requests.
- Size `rate` and `burst` for the busiest screen, not the average one.

## 11. App lifecycle

An event stream is a long-lived request, and mobile systems end those.

- **Lifecycle.** Open streams when the screen that shows them is visible and
  close them when it is not. On iOS a subscription ends when the app goes to
  the background; on Android, resubscribe on return to the foreground.
- **Messages are not replayed.** A subscription sees only what is published
  while it is open (this is pub/sub). After a reconnect, re-read the state
  you display with a `get` or `mget`.
- **Reconnect with backoff.** The stream sends `retry: 3000`, and the
  gateway sends a keep-alive comment every 15 seconds (`sse-keepalive`).
  After an `error` event or a dropped connection, wait before reconnecting
  and increase the wait. The full-stack Android client reconnects after 3 s,
  doubling to 30 s with jitter, and refetches after each reconnect.
- **Shutdowns.** On a gateway restart each stream gets an `error` event with
  `shutting_down`; reconnect after a pause.

## 12. Production checklist

- [ ] The app holds a per-user gateway token and never the DistCache
      password. The token comes from your backend after sign-in and sits in
      the Keychain or Android Keystore.
- [ ] Each token has the narrowest `ops`, a `key_prefix` and `channel_prefix`
      that contain the user, and a `rate` and `burst` sized for the app.
- [ ] `upstream_user` with an ACL whose key and channel patterns match the
      prefixes, so DistCache enforces them too.
- [ ] A real TLS certificate (`--tls-cert`, `--tls-key`), not
      `--dev-self-signed`; renewals reach the gateway with `SIGHUP`.
- [ ] DistCache on a private network that only the gateway reaches; the
      gateway on the public side.
- [ ] `--cors-origins` lists your web origins, not `*`.
- [ ] TCP and UDP 8443 open to the gateway; a firewall or load balancer that
      drops UDP leaves clients on HTTP/2, which works.
- [ ] A process for adding and revoking token entries and sending `SIGHUP`.
- [ ] Clients honour `Retry-After`, treat a failed batch op as that op's
      error, and re-read state after reconnecting a stream.
- [ ] Streams close with the screen or the app's background state.
- [ ] Values are rendered as text (`textContent`, not `innerHTML`), because
      other users can write them.
- [ ] If users share a key prefix and a value mixes a secret with text
      another writer chose, set `compress false`
      ([guide 9, Compression](09-gateway.md#compression)).
- [ ] The gateway's log (one line per request, with the token name, never the
      key or the token) is collected, and `/healthz` is monitored.
