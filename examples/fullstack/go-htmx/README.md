# go-htmx

The [fullstack demo](../README.md) as one Go server: `html/template`, htmx
2.0.11 and the htmx SSE extension 2.2.4, both vendored in `static/` and
embedded in the binary. No JavaScript build step.

- `store.go`: the Redis layer, the same file as `../backend-go/store.go`.
- `web.go`: pages, htmx fragments, and `/events`, which sends ready-to-swap
  HTML (the leaderboard is rendered per viewer, so "You are #N" is personal).
- `templates/page.html`: the page and its fragments.
- `httpsec.go`: body size cap, client IP, session cookie flags (same file as
  `../backend-go/httpsec.go`). Limits are per session and per IP, never per
  name: names are unauthenticated demo identities. See "Request limits and
  hardening" in the [main README](../README.md).

## Run

Prerequisites: Go 1.27 and a DistCache server on `localhost:6379`
(or set `DISTCACHE_ADDR=host:port`).

```sh
go run .                 # http://localhost:8082 (PORT to change)
```

## Test

```sh
DISTCACHE_ADDR=127.0.0.1:6379 go test ./...
```

`web_test.go` covers login, forms, the 429 fragment, HTML escaping, the
embedded assets and an SSE client that must receive the leaderboard and chat
fragments in the right order.
