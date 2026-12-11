# Getting started with the fullstack demo

The fullstack demo is a small web app: a live leaderboard with chat. It is
built twice on DistCache, so you can compare two stacks over the same Redis
code:

- **React + Go API.** A React 19 app (`frontend-react`) talks to a Go server
  (`backend-go`, go-redis v9) over JSON and Server-Sent Events. It runs on
  port 8081.
- **Go + htmx.** One Go program (`go-htmx`) renders HTML with templates and
  htmx 2. It needs no JavaScript build. It runs on port 8082.

Players log in with a name, submit scores and send chat messages. Every
score and message shows up live in every open browser, in both apps. Read the
[main getting-started page](README.md) first if you have no server yet.

**The names are demo identities with no password.** Anyone can log in as any
name. Do not copy that login into an app with real accounts. The other
patterns carry over.

## 1. Prerequisites

Pick one way to run it.

- **Docker Compose** (easiest): Docker with the `docker compose` command, and
  `openssl` to make a password. This builds DistCache from the repository.
- **No Docker**: Go 1.27, Node 22.12 or newer (for the React build), and a
  DistCache server you started yourself.

## 2. Run it with Docker Compose

1. Go to the folder and make a password. The compose file refuses to start
   without one:

   ```sh
   cd examples/fullstack
   export DISTCACHE_PASSWORD="$(openssl rand -base64 32)"
   ```
2. Build and start the three containers (DistCache and both apps):

   ```sh
   docker compose up --build
   ```

   The first build takes a few minutes. Wait until the logs stop moving.
3. Open <http://localhost:8081> (React) and <http://localhost:8082> (htmx).
4. To reach the server itself from your machine, use `distcache-cli` with the
   password:

   ```sh
   REDISCLI_AUTH="$DISTCACHE_PASSWORD" distcache-cli PING
   ```

   ```text
   PONG
   ```

   Set `DISTCACHE_PORT` before `docker compose up` to publish the server on a
   port other than 7390.

All ports are published on `127.0.0.1` only. Each container runs as an
unprivileged user with a read-only file system.

## 3. Run it without Docker

1. Start a server and leave it running (from the repository root):

   ```sh
   make build && ./bin/distcache-server
   ```

   If the server has a password, `export DISTCACHE_PASSWORD=...` in every
   terminal below.
2. Terminal 1, the Go API for the React app, on port 8081:

   ```sh
   cd examples/fullstack/backend-go && go run .
   ```
3. Terminal 2, the React dev server on port 5173 (it forwards `/api` to 8081):

   ```sh
   cd examples/fullstack/frontend-react && npm install && npm run dev
   ```

   Open <http://localhost:5173>. For the production build, run `npm run build`
   in `frontend-react`; then `go run .` in `backend-go` serves it at
   <http://localhost:8081>.
4. Or run the htmx version instead, on port 8082:

   ```sh
   cd examples/fullstack/go-htmx && go run .
   ```

Settings for both Go servers are environment variables: `DISTCACHE_ADDR`
(default `localhost:7390`), `DISTCACHE_PASSWORD`, `PORT` (8081 or 8082),
`KEY_PREFIX` (default `ex:fs:`) and `TRUST_PROXY` (`1` only behind a reverse
proxy).

## 4. Try it

1. Open the app in two browser windows side by side.
2. Log in with a name in each window (for example `ann` and `bob`).
3. Submit a score in one window. It appears in the other at once, with no
   reload. The board keeps each player's best score.
4. Send a chat message. It also appears in both windows.
5. Submit more than 5 scores in 10 seconds. The app answers 429 (too many
   requests).
6. Look at the data from a terminal:

   ```sh
   distcache-cli --scan --pattern 'ex:fs:*'
   distcache-cli ZREVRANGE ex:fs:leaderboard 0 9 WITHSCORES
   ```

   (Add the password with `DISTCACHECLI_AUTH` if the server has one.) You see
   keys such as `ex:fs:leaderboard`, `ex:fs:chat`, `ex:fs:session:<id>` and
   `ex:fs:rate:...`.
7. Open the [web console](README.md#4-open-the-web-console) and click **Keys**
   to see the same keys, or **Pub/Sub** to watch the `ex:fs:events` channel
   while you submit scores.

## 5. What it shows

All the Redis code is in `backend-go/store.go` (the file in `go-htmx` is the
same). Only the HTTP part differs.

| Feature | DistCache commands | Function |
|---|---|---|
| Session (name-only login, the cookie holds the id) | `HSET`, `EXPIRE`, `HGET`, `DEL` | `CreateSession`, `Session` |
| Leaderboard, best score per player | `MULTI`, `ZADD GT`, `ZSCORE`, `ZREVRANK`, `EXEC` | `SubmitScore` |
| Top 10 and your own rank, read together | `MULTI`, `ZREVRANGE WITHSCORES`, `ZREVRANK`, `ZSCORE`, `EXEC` | `Board` |
| Chat history, capped | `XADD MAXLEN ~ 200`, `XREVRANGE COUNT 50` | `PostChat`, `History` |
| Live updates | `PUBLISH` and `SUBSCRIBE`, relayed as Server-Sent Events | `Subscribe` |
| Rate limits | a Lua script (`INCR` and `PEXPIRE` in one step) | `Allow` |
| "Served from DistCache" footer | `PING`, `INFO server` | `Status` |

How a score reaches every browser: the app writes to DistCache, then
`PUBLISH`es an event on `ex:fs:events`. Each open page holds its own
`SUBSCRIBE`, so DistCache does the fan-out, and the app forwards the event to
the browser as a Server-Sent Event.

The score step, as the code does it (a transaction, so the three commands run
together):

```go
_, err = s.rdb.TxPipelined(ctx, func(p redis.Pipeliner) error {
	p.ZAddGT(ctx, k, redis.Z{Score: float64(score), Member: name}) // only ever raises a score
	sc = p.ZScore(ctx, k, name)
	rk = p.ZRevRank(ctx, k, name)
	return nil
})
```

The demo does not use vector search. To add it, see [go.md](go.md), step 7.

## 6. Errors and connection pooling

Both servers create one `redis.Client` at start and share it for all requests.
go-redis keeps a pool of connections behind it, and each live page uses one
more for its subscription. At start the backend pings the server and exits
with `cannot reach DistCache at <addr>: ...` if it cannot connect. A
`NOAUTH` in that message means `DISTCACHE_PASSWORD` is missing or wrong. When
a rate limit is hit, the API answers 429 with a `Retry-After` header. Every
POST body is capped at 4 KiB (413 above that). More about the limits and the
cookie flags is in the example's README.

## 7. The matching tests

With a server running and `DISTCACHE_ADDR` (and `DISTCACHE_PASSWORD`) set:

```sh
cd examples/fullstack
(cd backend-go && go test ./...)
(cd go-htmx && go test ./...)
(cd frontend-react && npm run build && npm test)
./e2e/run.sh
```

`e2e/run.sh` needs `distcache-cli` (from `make build`, or set
`DISTCACHE_CLI`). It builds the React app, starts both apps with a throwaway
key prefix, and drives each one: it opens the event stream, logs in two
players, submits scores and a chat message, and checks that the updates
arrive. It prints lines like these for each app:

```text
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
