# Fullstack demo: live leaderboard with chat

One small app built twice on DistCache, so you can compare two web stacks over
the same Redis code:

- **React + Go API**: `frontend-react` (Vite, React 19, TypeScript) talks to
  `backend-go` (Go, `net/http`, go-redis v9) over JSON and Server-Sent Events.
- **Go + htmx**: `go-htmx` is one Go binary with `html/template`, htmx 2 and
  the htmx SSE extension. No JavaScript build step: htmx is vendored in
  `go-htmx/static` and embedded in the binary.

Players log in with a name, submit scores and chat. Every score and message
appears live in every open browser, in both apps.

## What it shows

| Feature | DistCache commands | Where |
|---|---|---|
| Session (name-only login, cookie holds the id) | `HSET`, `EXPIRE`, `HGET`, `DEL` | `Store.CreateSession`, `Store.Session` |
| Leaderboard, best score per player | `MULTI` / `ZADD GT` / `ZSCORE` / `ZREVRANK` / `EXEC` | `Store.SubmitScore` |
| Top 10 and your own rank, read together | `MULTI` / `ZREVRANGE WITHSCORES` / `ZREVRANK` / `ZSCORE` / `EXEC` | `Store.Board` |
| Chat history, capped | `XADD MAXLEN ~ 200`, `XREVRANGE COUNT 50` | `Store.PostChat`, `Store.History` |
| Live updates | `PUBLISH` / `SUBSCRIBE`, relayed as SSE | `Store.Subscribe`, the `/events` handlers |
| Rate limit, 5 actions per 10 s per user | Lua `EVALSHA`: `INCR` + `PEXPIRE` in one step | `Store.Allow` |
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
                         DistCache :6379
      session:<id> (hash, TTL)   leaderboard (zset)   chat (stream, MAXLEN ~ 200)
      rate:<action>:<user> (counter, TTL)             events (pub/sub channel)
```

A write goes to DistCache and is then `PUBLISH`ed on `ex:fs:events`. Every
open `/events` stream holds its own `SUBSCRIBE`, so DistCache does the fan-out
to every tab. The Go API forwards the JSON event as is and the React app
refetches the leaderboard (to get the viewer's rank). The htmx server renders
the leaderboard fragment for that stream's viewer, and a chat line as an
`<li>`, and sends HTML that htmx swaps in.

## Run with Docker Compose

```sh
cd examples/fullstack
docker compose up --build
```

Open http://localhost:8081 (React) and http://localhost:8082 (htmx). The
compose file builds DistCache from the repository (`deploy/docker/Dockerfile`,
the same image as `make docker`). Set `DISTCACHE_PORT` to publish DistCache on
a host port other than 6379. Note that browsers share cookies between ports of
the same host, so on `localhost` both apps use the same login.

## Run for development (no Docker)

Prerequisites: Go 1.27, Node 22.12 or newer (Vitest 5 needs it), and a DistCache server.

```sh
make build && ./bin/distcache-server                 # repository root, port 6379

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

Environment for both Go servers: `DISTCACHE_ADDR` (default `localhost:6379`),
`DISTCACHE_PASSWORD`, `PORT` (8081 / 8082), `KEY_PREFIX` (default `ex:fs:`).

## Tests

```sh
export DISTCACHE_ADDR=127.0.0.1:6379
(cd backend-go && go test ./...)        # Redis layer + HTTP handlers + SSE
(cd go-htmx && go test ./...)           # same Redis tests + HTML handlers + SSE fragments
(cd frontend-react && npm run build && npm test)   # type-check, build, Vitest
./e2e/run.sh                            # both apps end to end
```

The Go tests run against a real server; each test uses its own key prefix
and deletes its keys. Without `DISTCACHE_ADDR` they try `localhost:6379` and
skip if nothing answers.

`e2e/run.sh` builds the React app, starts backend-go and go-htmx with a
throwaway key prefix, and runs `e2e/e2e.mjs` (Node, no dependencies) against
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

`e2e.mjs` also runs on its own against any running copy, for example the
compose stack: `node e2e/e2e.mjs json http://localhost:8081` and
`node e2e/e2e.mjs htmx http://localhost:8082`.

## Versions

go-redis v9.24.1; React 19.3.1, Vite 8.4.1, TypeScript 7.0.2, Vitest 5.1.2;
htmx 2.0.11 and htmx-ext-sse 2.2.4 (vendored as `htmx.min.js` and
`sse.min.js`).
