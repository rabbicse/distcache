# Android client: live leaderboard with chat

A native Android app (Kotlin, Jetpack Compose, Material 3) for the
[fullstack demo](../README.md). It is a second client of the same
`backend-go` API the React app uses, so a score or chat line sent from the
phone shows up live in every browser, and the other way round.

## What it shows

- **Name-only login.** `POST /api/login` starts a session; the `sid` cookie
  is kept by an OkHttp `CookieJar` (and in private SharedPreferences, so the
  session survives a restart until its 24 hour TTL). At start the app asks
  `GET /api/me`, like the React app.
- **Score submit.** `POST /api/score`; only the best score counts
  (`ZADD GT`). The answer gives the best score and rank.
- **Top 10 with your own rank.** `GET /api/leaderboard`; your row is outlined
  and "You are #N" shows even when you are outside the top 10.
- **Chat.** `GET /api/chat` for the newest 50 lines, `POST /api/chat` to send.
- **Live updates.** `GET /api/events` over Server-Sent Events (okhttp-sse).
  A `score` event refetches the board (the order and your rank come from the
  server), a `chat` event adds the line. The stream is open while the app is
  on screen, and is reopened with backoff (3 s, doubling to 30 s, with
  jitter) when it drops; after a reconnect the app refetches the board and
  the chat history, since events sent meanwhile are lost.
- **"Served from DistCache" footer.** `GET /api/status` every 5 s: server,
  versions and the PING time backend-go measured. The dot is lit while the
  event stream is live.
- **Errors.** A 429 says when to try again (from `Retry-After`), a 401 goes
  back to the login screen, and a network error names the address it could
  not reach. The board and history keep their last contents meanwhile.

The app sends the same requests as `frontend-react/src/api.ts`, with no
backend change. backend-go has no CORS, Origin or CSRF checks (the cookie is
`SameSite=Lax`, which only matters to browsers), so a native client needs
nothing special: it only has to keep the cookie, which the `CookieJar` does.

| Code | What it does |
|---|---|
| [`data/HttpLeaderboardApi.kt`](app/src/main/java/dev/distcache/leaderboard/data/HttpLeaderboardApi.kt) | The JSON routes on OkHttp |
| [`data/SessionCookieJar.kt`](app/src/main/java/dev/distcache/leaderboard/data/SessionCookieJar.kt) | The `sid` cookie, kept like a browser keeps it |
| [`data/SseLiveEvents.kt`](app/src/main/java/dev/distcache/leaderboard/data/SseLiveEvents.kt), [`data/LiveEvents.kt`](app/src/main/java/dev/distcache/leaderboard/data/LiveEvents.kt) | The event stream, its parser and the reconnect loop |
| [`ui/LeaderboardViewModel.kt`](app/src/main/java/dev/distcache/leaderboard/ui/LeaderboardViewModel.kt) | State (`StateFlow<UiState>`) and actions |
| [`ui/`](app/src/main/java/dev/distcache/leaderboard/ui/) | The Compose screens: login, main screen, footer |

## Run the backend

From `examples/fullstack`, start DistCache, backend-go and go-htmx with
Docker Compose:

```sh
cd examples/fullstack
export DISTCACHE_PASSWORD="$(openssl rand -base64 32)"
docker compose up --build
```

backend-go listens on port 8081 (published on the host's 127.0.0.1). For
development without Docker, see [the fullstack README](../README.md#run-for-development-no-docker).

## Build and install

Requirements: JDK 17 and the Android SDK with `platforms;android-35` and
`build-tools;35.0.0` (Android Studio installs both). Point Gradle at the SDK
with `ANDROID_HOME` or a `local.properties` file holding `sdk.dir=...`.

```sh
cd examples/fullstack/android
./gradlew installDebug          # build and install on the running emulator or device
./gradlew assembleDebug         # or only build: app/build/outputs/apk/debug/app-debug.apk
./gradlew testDebugUnitTest     # JVM unit tests (JSON, SSE, ViewModel, HTTP against MockWebServer)
./gradlew lint                  # Android lint
```

Or open this folder in Android Studio and run the `app` configuration.

### Which address the app uses

The backend address is baked in at build time from the `LEADERBOARD_URL`
Gradle property. The default, `http://10.0.2.2:8081`, is right for the
Android emulator: `10.0.2.2` is the emulator's alias for the host's
loopback, where Compose publishes backend-go.

- **Physical device over USB:** run `adb reverse tcp:8081 tcp:8081`, then
  build with `./gradlew installDebug -PLEADERBOARD_URL=http://localhost:8081`.
- **Anything else** (a deployed backend): put it behind HTTPS and pass its
  `https://` URL. Plain HTTP is allowed only to `10.0.2.2` and `localhost`
  ([network_security_config.xml](app/src/main/res/xml/network_security_config.xml)).

All emulator and `adb reverse` traffic reaches backend-go from one address,
so the per-IP rate limits (20 actions per 10 s, 20 logins a minute) count the
phone together with every local browser.

## Versions

Android Gradle plugin 8.13.2 on Gradle 9.5.1, Kotlin 2.4.21, Compose BOM
2025.06.01 (Material 3), AndroidX core 1.16.0, activity 1.10.1, lifecycle
2.9.4, OkHttp and okhttp-sse 5.3.2, kotlinx.coroutines 1.11.0,
kotlinx.serialization 1.13.0. minSdk 26, compileSdk and targetSdk 35.

These are the newest versions that build against compileSdk 35 with build
tools 35.0.0: Android Gradle plugin 9 needs build tools 36, and newer
AndroidX, Compose and OkHttp releases need compileSdk 36 or 37. To move to
them, install the newer SDK platform and build tools, raise `compileSdk` and
`targetSdk`, and bump `gradle/libs.versions.toml`. Android Gradle plugin 8.x
does not run on Gradle 9.6 or newer, hence the 9.5.1 wrapper.
