# Android / Kotlin example

A one-screen app that calls each gateway endpoint once and shows a log:

- [GatewayClient.kt](app/src/main/java/dev/distcache/gatewaydemo/GatewayClient.kt):
  `get`, `put` (TTL, only-if-absent), `delete`, `incr`, `mget`, `publish`
  and `subscribe` (a `Flow` over Server-Sent Events), on OkHttp.
- [MainActivity.kt](app/src/main/java/dev/distcache/gatewaydemo/MainActivity.kt):
  runs them.

## Build it

Requirements: JDK 17 and the Android SDK with `platforms;android-35` and
`build-tools;35.0.0` (Android Studio installs both). Point Gradle at the SDK
with `ANDROID_HOME` or a `local.properties` file holding `sdk.dir=...`. The
Gradle wrapper (Gradle 8.14.3) is checked in:

```sh
cd examples/gateway/android
./gradlew assembleDebug     # app/build/outputs/apk/debug/app-debug.apk
```

`assembleDebug` and `lint` pass; running it against a gateway needs an
emulator or a device (below).

## HTTP/3 on Android

OkHttp speaks HTTP/1.1 and HTTP/2 only. **Cronet**, Chromium's network
stack, is what gives Android apps HTTP/3 over QUIC. This example installs
Cronet from Google Play services (`play-services-cronet`) and puts it under
OkHttp with `CronetInterceptor` (`com.google.net.cronet:cronet-okhttp`), so
the code stays OkHttp-shaped:

- With Cronet, API calls use HTTP/3 when the gateway offers it (its
  `Alt-Svc` header, or the `addQuicHint` for the gateway's host) and fall
  back to HTTP/2 when UDP is blocked.
- Without Google Play services, `create` falls back to plain OkHttp
  (HTTP/2).
- The event stream (`subscribe`) uses plain OkHttp's `EventSource` over
  HTTP/2. Streaming a never-ending response through the Cronet interceptor
  was not verified for this example; try it before relying on it.

The gateway serves HTTP/3 on UDP 8443 by default (see
[docs/guides/09-gateway.md](../../../docs/guides/09-gateway.md)); a firewall
that drops UDP leaves the app on HTTP/2.

## Run it

1. Start DistCache and the gateway with a certificate the device trusts. On
   the emulator the host is `10.0.2.2`:

   ```sh
   go run ./gateway/cmd/distcache-gateway --tokens tokens.json --dev-self-signed \
     --dev-hosts 10.0.2.2 --dev-cert-out /tmp/gateway-dev.pem
   ```

   For a local try, install `/tmp/gateway-dev.pem` on the emulator
   (Settings > Security > Encryption & credentials > Install a certificate >
   CA certificate). Debug builds trust user-installed CAs
   ([network_security_config.xml](app/src/main/res/xml/network_security_config.xml));
   release builds do not.

2. Put the token in `~/.gradle/gradle.properties` (not in the project):

   ```properties
   GATEWAY_URL=https://10.0.2.2:8443
   GATEWAY_TOKEN=dcg_...
   ```

3. Open this folder in Android Studio and run the `app` configuration, or
   `./gradlew installDebug`.

In a real app, get a per-user token from your backend after sign-in and keep
it in the Android Keystore (EncryptedSharedPreferences or DataStore with
Tink), never in `BuildConfig`. Resubscribe when the app returns to the
foreground. A 429 carries `retryAfter` (seconds).

## Batch and protobuf

`GatewayClient.batch(ops, format)` sends many operations in one request
(`POST /v1/batch`) and returns one `BatchResult` per op, in order:

```kotlin
val results = client.batch(
    listOf(BatchOp.Put("a", "1".toByteArray(), ttl = 60), BatchOp.Incr("visits", by = 2), BatchOp.MGet(listOf("a", "missing"))),
    GatewayFormat.PROTOBUF, // or GatewayFormat.JSON
)
results.forEach { println(it.outcome) } // Stored, Counter, Values (null = missing key), or Failed for that op
```

One request costs one rate-limit token per op. The ops run pipelined, not
atomically, and a failed op is a `Failed` outcome without failing the others.
A malformed batch, or one over `max-batch` (100 by default), throws a
`GatewayException` with status 400. `PROTOBUF` uses `application/x-protobuf`
and keeps binary values exact; the codec is hand-written in
[ProtoWire.kt](app/src/main/java/dev/distcache/gatewaydemo/ProtoWire.kt) and
[Batch.kt](app/src/main/java/dev/distcache/gatewaydemo/Batch.kt), so there is
no protobuf library to add. The single-key calls stay JSON.

The codec is plain Kotlin (no Android classes). Its unit tests,
[BatchCodecTest.kt](app/src/test/java/dev/distcache/gatewaydemo/BatchCodecTest.kt),
check the protobuf bytes exactly, the JSON round trip, and malformed or
truncated bodies; run them with `./gradlew testDebugUnitTest`.
