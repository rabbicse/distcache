# Fullstack demo: live leaderboard with chat

One small app built twice on DistCache, so you can compare two web stacks over
the same Redis code:

- **React + Go API**: `frontend-react` (Vite, React 19, TypeScript) talks to
  `backend-go` (Go, `net/http`, go-redis v9) over JSON and Server-Sent Events.
- **Go + htmx**: `go-htmx` is one Go binary with `html/template`, htmx 2 and
  the htmx SSE extension. No JavaScript build step: htmx is vendored in
  `go-htmx/static` and embedded in the binary.

A native Android client, [`android`](android/README.md) (Kotlin, Jetpack
Compose), plays the same game against `backend-go`'s JSON API and live stream.

Players log in with a name, submit scores and chat. Every score and message
appears live in every open browser, in both apps.

**Names are unauthenticated demo identities.** Anyone can log in as any name,
and two people can pick the same one. Do not copy the login as is into an app
that needs real accounts; the rest of the patterns carry over.

## What it shows

| Feature | DistCache commands | Where |
|---|---|---|
| Session (name-only login, cookie holds the id) | `HSET`, `EXPIRE`, `HGET`, `DEL` | `Store.CreateSession`, `Store.Session` |
| Leaderboard, best score per player | `MULTI` / `ZADD GT` / `ZSCORE` / `ZREVRANK` / `EXEC` | `Store.SubmitScore` |
| Top 10 and your own rank, read together | `MULTI` / `ZREVRANGE WITHSCORES` / `ZREVRANK` / `ZSCORE` / `EXEC` | `Store.Board` |
| Chat history, capped | `XADD MAXLEN ~ 200`, `XREVRANGE COUNT 50` | `Store.PostChat`, `Store.History` |
| Live updates | `PUBLISH` / `SUBSCRIBE`, relayed as SSE | `Store.Subscribe`, the `/events` handlers |
| Rate limits: per session and per client IP, logins per IP | Lua `EVALSHA`: `INCR` + `PEXPIRE` in one step | `Store.Allow` |
| "Served from DistCache" footer | `PING` round trip, `INFO server` | `Store.Status` |

`backend-go/store.go` and `go-htmx/store.go` are the same file: all the Redis
logic lives there, and only the HTTP layer differs (`api.go` answers JSON,
`web.go` answers HTML). The two modules share nothing at compile time. Keys
start with `ex:fs:` (`KEY_PREFIX`), so both apps see the same leaderboard and
chat.

## Architecture

```
 browser (React)                      browser (htmx)
   |  fetch /api/*   ^ EventSource      |  hx-post   ^ sse-swap (HTML fragments)
   v                 | /api/events      v            | /events
 backend-go :8081 ---+                go-htmx :8082 -+
   |  serves frontend-react/dist        |  templates + htmx embedded
   |                                    |
   +--------- go-redis v9 -------+------+
                                 v
                         DistCache :7390
      session:<id> (hash, TTL)   leaderboard (zset)   chat (stream, MAXLEN ~ 200)
      rate:<action>:<user> (counter, TTL)             events (pub/sub channel)
```

A write goes to DistCache and is then `PUBLISH`ed on `ex:fs:events`. Every
open `/events` stream holds its own `SUBSCRIBE`, so DistCache does the fan-out
to every tab. The Go API forwards the JSON event as is and the React app
refetches the leaderboard (to get the viewer's rank). The htmx server renders
the leaderboard fragment for that stream's viewer, and a chat line as an
`<li>`, and sends HTML that htmx swaps in.

## Request limits and hardening

Because names are free to pick, nothing is keyed by name:

- Score submits and chat lines must pass two fixed-window limits: 5 per 10 s
  per session and 20 per 10 s per client IP. Logging in again under another
  name gives a new session, but the IP counter still applies.
- Logins are limited to 20 per minute per client IP.
- Over a limit, the API answers 429 with `Retry-After` (the htmx app shows a
  message fragment, or the page with a message for logins).
- Every POST body is capped at 4 KiB (`http.MaxBytesReader`); bigger bodies
  get 413.
- The `sid` cookie is `HttpOnly`, `SameSite=Lax` and, when the request came
  over HTTPS, `Secure`. The logout cookie that deletes it has the same flags.

The client IP is the TCP peer address. Behind a reverse proxy, set
`TRUST_PROXY=1` so the apps use the last `X-Forwarded-For` entry and treat
`X-Forwarded-Proto: https` as HTTPS. Leave it off otherwise: any client could
then choose its own IP and dodge the per-IP limits. Under Docker Compose all
host traffic arrives from the Docker gateway address, so the per-IP limits
count every local browser together.

The limits are fields on `Store` (`SessionLimit`, `IPLimit`, `LoginLimit`)
and the helpers are in `httpsec.go`, the same file in both Go modules.

## Run with Docker Compose

```sh
cd examples/fullstack
export DISTCACHE_PASSWORD="$(openssl rand -base64 32)"
docker compose up --build
```

`DISTCACHE_PASSWORD` is required: compose refuses to start without it. It is
set as DistCache's `requirepass` (the image itself runs with protected mode
off and no password) and passed to both apps. Open http://localhost:8081
(React) and http://localhost:8082 (htmx).

The compose file builds DistCache from the repository
(`deploy/docker/Dockerfile`, the same image as `make docker`) and hardens every
container like `deploy/docker/docker-compose.yml`: the unprivileged user
65532, a read-only root filesystem (DistCache writes only to its `/data`
volume, the apps get a `/tmp` tmpfs), `cap_drop: ALL` and
`no-new-privileges`. All ports are published on 127.0.0.1. To reach DistCache
from the host, use `REDISCLI_AUTH="$DISTCACHE_PASSWORD" distcache-cli PING`.
Set `DISTCACHE_PORT` to publish it on a host port other than 7390.

Browsers share cookies between ports of the same host, so on `localhost` both
apps use the same login.

## Run for development (no Docker)

Prerequisites: Go 1.27, Node 22.12 or newer (Vitest 5 needs it), and a DistCache server.

```sh
make build && ./bin/distcache-server                 # repository root, port 7390

# terminal 1: the Go API on :8081
cd examples/fullstack/backend-go && go run .

# terminal 2: the React dev server on :5173 (proxies /api to :8081)
cd examples/fullstack/frontend-react && npm install && npm run dev

# or the htmx version on :8082
cd examples/fullstack/go-htmx && go run .
```

For production mode, `npm run build` in `frontend-react`, then `go run .` in
`backend-go` serves the built app from `../frontend-react/dist`
(`STATIC_DIR`) on http://localhost:8081.

Environment for both Go servers: `DISTCACHE_ADDR` (default `localhost:7390`),
`DISTCACHE_PASSWORD`, `PORT` (8081 / 8082), `KEY_PREFIX` (default `ex:fs:`),
`TRUST_PROXY` (`1` behind a reverse proxy, see above).

## Tests

```sh
export DISTCACHE_ADDR=127.0.0.1:7390
export DISTCACHE_PASSWORD=...           # only if the server has one
(cd backend-go && go test ./...)        # Redis layer + HTTP handlers + SSE
(cd go-htmx && go test ./...)           # same Redis tests + HTML handlers + SSE fragments
(cd frontend-react && npm run build && npm test)   # type-check, build, Vitest
./e2e/run.sh                            # both apps end to end
```

The Go tests run against a real server; each test uses its own key prefix
and deletes its keys. Without `DISTCACHE_ADDR` they try `localhost:7390` and
skip if nothing answers.

`e2e/run.sh` needs `distcache-cli` (`make build`, or set `DISTCACHE_CLI`) to
delete its keys afterwards, and stops at once if the CLI is missing or the
server does not answer PING. It builds the React app, starts backend-go and
go-htmx with a throwaway key prefix, and runs `e2e/e2e.mjs` (Node, no dependencies) against
each: it opens the SSE stream, logs in two players, submits a score for each
and a chat message, and checks that both updates arrive on the stream, that
the higher score ranks first, and that the rate limit answers 429. Expected
output:

```
== backend-go + React (:8081)
OK serves the React build
OK login
OK sse connected
OK scores submitted
OK chat posted
OK sse received score and chat
OK leaderboard order
OK ranks (bob #1, alice #2)
OK rate limit (2 of 6 rejected with 429)
== go-htmx (:8082)
OK login
...
OK rate limit (2 of 6 rejected with 429)
```

The Go tests also cover each hardening rule: a new name does not reset the
limits, logins per IP, the 413 body cap, the cookie flags with and without
TLS or a trusted proxy, and the client IP.

`e2e.mjs` also runs on its own against any running copy, for example the
compose stack: `node e2e/e2e.mjs json http://localhost:8081` and
`node e2e/e2e.mjs htmx http://localhost:8082`.

## Load test with k6

[k6/leaderboard.js](k6/leaderboard.js) is a [k6](https://k6.io) script
(standard modules only, no extensions) that plays the game against either
app: `APP=json` drives backend-go's `/api/*`, `APP=htmx` drives go-htmx's
form posts and fragments. Each player VU logs in once under its own name,
then loops: read the leaderboard, submit a score, read the chat history,
post a chat line, now and then read the status line. `VIEWERS` adds VUs that
only read the leaderboard and the history. Every action has its own Trend
(`action_login`, `action_board`, `action_score`, `action_chat_read`,
`action_chat_post`, `action_status`), success counter (`ok_*`) and, for
the limited ones, a 429 counter (`limited_*`). Thresholds: under 1% failed
requests, checks above 99% overall and per action (`checks{action:...}`),
p95 under `P95_MS` (250 ms) overall and per action. k6 empties each VU's
cookie jar before every iteration, so the script keeps each player's `sid`
and puts it back at the start of each iteration, as a browser keeps its
cookie. The first time a VU sees a failed check for a given action and
status, it logs the status, the failed checks and the first 200 bytes of the
body. The SSE stream (`/events`) is not loaded: plain k6 has no
Server-Sent Events client; `e2e/e2e.mjs` covers it.

The easy way runs everything in Docker on a Linux host, against DistCache or
a real Redis 8.4 (`redis:8.4.8`) with the same load. From the repository
root:

```sh
scripts/k6-showcase.sh                                         # DistCache: json, htmx and the gateway
BACKENDS="distcache redis" TARGETS="json htmx" scripts/k6-showcase.sh   # side by side
VUS=200 VIEWERS=200 STEADY=5m scripts/k6-showcase.sh           # more load
```

It builds the images from the same Dockerfiles as `docker-compose.yml`,
starts `distcache-k6-*` containers with throwaway passwords on
`127.0.0.1:18390` (the server), `:18081` (React) and `:18082` (htmx), runs
`grafana/k6` on the same Docker network, and removes only its own containers
afterwards (the header of [scripts/k6-showcase.sh](../../scripts/k6-showcase.sh)
lists every setting). While k6 runs, open the apps to watch the board move,
and the k6 web dashboard on http://127.0.0.1:18665.

Against any running copy, with k6 installed (from the repository root):

```sh
k6 run -e APP=json -e BASE_URL=http://localhost:8081 examples/fullstack/k6/leaderboard.js
k6 run -e APP=htmx -e BASE_URL=http://localhost:8082 -e VUS=20 -e STEADY=1m examples/fullstack/k6/leaderboard.js
```

**Rate limits.** The limits above are per session and per client IP, and k6
sends everything from one IP. Each player stays under the per-session limit
by itself (at most one score and one chat line per `WRITE_GAP_MS`, 2.2 s).
For the per-IP limits there are two modes, and the app's limits are the
same in both:

- `SPOOF_IP=1` (what `k6-showcase.sh` uses): every VU sends
  `X-Forwarded-For: 10.x.y.z` of its own, and the apps run with
  `TRUST_PROXY=1`, as behind a reverse proxy. Each simulated player is then
  limited like a real one on its own address. A 429 means something is off,
  and the `rate_limited` threshold (under 1%) fails the run.
- `SPOOF_IP=0` (the script's default, for a stack without `TRUST_PROXY`
  such as `docker compose up`): all VUs share one IP, so most writes and
  logins get 429. That is the app doing its job: 429 is not counted as a
  failed request but in `rate_limited` and `limited_*`, and the VU waits for
  `Retry-After` before trying that action again.

### Reading the results

`k6-showcase.sh` writes to `bench/results/k6-showcase-<time>/` (or `OUT`):

| File | What |
|---|---|
| `env.txt` | host, CPU, image IDs, k6 version and the settings (no secrets) |
| `<backend>/<target>.summary.json` | `k6 run --summary-export` |
| `<backend>/<target>.log` | the k6 console: checks, thresholds (each marked passed or failed) and the end-of-test summary |
| `<backend>/<target>.html` | the k6 web dashboard report, to open in a browser |
| `<backend>/<target>.stats.csv` | `docker stats` of the server and the app every 5 s (CPU, memory) |
| `summary.md` | one table over every run: requests, req/s, p50/p95/p99, failed, 429s, checks; and p50/p95/p99 per action |

In `summary.json`, `metrics.http_req_duration` holds `med`, `p(95)` and
`p(99)` in milliseconds, `metrics.http_reqs.rate` the requests per second,
`metrics.http_req_failed.value` the failed share and `metrics.checks.value`
the passed share; `action_*` are the same figures per action. k6 exits
with 99 when a threshold failed; the script then names the run at the end
and exits with 1 after running the rest.

The players think between actions, so the request rate follows the number
of VUs rather than the server's capacity: compare latency between
backends at the same `VUS`, and raise `VUS`, `VIEWERS` or lower
`THINK_MIN_MS`/`THINK_MAX_MS` to push harder. Each request goes through
the Go app, whose own work (JSON or templates, the HTTP stack) is part of
every figure; the server's share is what differs between a DistCache and a
Redis run.

## Versions

go-redis v9.24.1; React 19.3.1, Vite 8.4.1, TypeScript 7.0.2, Vitest 5.1.2;
htmx 2.0.11 and htmx-ext-sse 2.2.4 (vendored as `htmx.min.js` and
`sse.min.js`).
