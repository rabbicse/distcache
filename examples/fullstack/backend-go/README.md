# backend-go

The Go API behind the React version of the [fullstack demo](../README.md):
`net/http` from the standard library plus go-redis v9.

- `store.go`: every DistCache command the app uses (sessions, rate limit,
  leaderboard, chat stream, pub/sub, status). Same file as `../go-htmx/store.go`.
- `api.go`: the JSON endpoints and the `/api/events` Server-Sent Events stream.
- `httpsec.go`: body size cap, client IP, session cookie flags (same file as
  `../go-htmx/httpsec.go`). Limits are per session and per IP, never per name:
  names are unauthenticated demo identities. See "Request limits and
  hardening" in the [main README](../README.md).
- `main.go`: configuration and, in production, serving `../frontend-react/dist`.

## Run

Prerequisites: Go 1.27 and a DistCache server on `localhost:6379`
(or set `DISTCACHE_ADDR=host:port`).

```sh
go run .                 # http://localhost:8081 (PORT to change)
```

Without a React build it serves only `/api/*`; run the Vite dev server in
`../frontend-react` for the UI. It logs:

```
no React build in ../frontend-react/dist: API only (run the Vite dev server)
listening on :8081, DistCache at localhost:6379
```

## Test

```sh
DISTCACHE_ADDR=127.0.0.1:6379 go test ./...
```

`store_test.go` checks the Redis layer against the real server;
`api_test.go` drives the handlers through `httptest`, including an SSE client
that must receive the published score and chat events.
