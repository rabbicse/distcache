# Guide 9 — The HTTP gateway for browsers and mobile apps

`distcache-gateway` is a separate program that puts a small JSON API over
HTTPS in front of DistCache, so browsers and mobile apps can use the cache
directly: read and write keys, count, and receive live messages.

## 1. Why a gateway

- **Browsers and phones cannot speak RESP.** A web page can only make HTTP
  requests (and WebSocket or WebTransport connections); it cannot open a raw
  TCP socket to port 7390. Mobile apps could, but would then hold a
  connection-level password to the whole cache.
- **The cache must not trust the client.** A phone app can be unpacked and
  its traffic replayed. The gateway gives each user a bearer token that only
  reaches that user's keys (a prefix the gateway adds itself) and only a
  fixed set of operations. There is no way to send a raw command.
- **Mobile networks are slow and lossy.** HTTP/2 over TLS multiplexes every
  request and event stream on one connection, so a page or app does one
  handshake. HTTP/3 runs over QUIC (UDP): one lost packet stalls only the
  stream it belongs to rather than every request on the connection, the
  handshake takes one round trip instead of two, and a connection survives
  a switch from Wi-Fi to cellular. Those are the conditions the
  [benchmark](#9-benchmark) emulates.

The gateway is its own Go module in [gateway/](../../gateway). Unlike the
server, which uses only the standard library, it has one outside dependency:
[quic-go](https://github.com/quic-go/quic-go) (v0.66.0), for HTTP/3. The
root module stays stdlib-only.

## 2. HTTP/3, HTTP/2 and HTTP/1.1 on one port

The gateway listens on TCP and UDP with the same port number (8443 by
default):

- **TCP:** TLS 1.2+ with ALPN `h2` and `http/1.1`, from Go's `net/http`.
- **UDP:** QUIC with ALPN `h3`, from quic-go's `http3` server. Same
  certificate (a reload with `SIGHUP` reaches both), same handler and
  middleware, so tokens, limits, logs and errors are identical.
- Every TCP response carries `Alt-Svc: h3=":8443"; ma=86400`. Browsers,
  `URLSession` and Cronet see it on the first answer and move later requests
  to HTTP/3 by themselves. When UDP is blocked on the way, they stay on
  HTTP/2. Clients need no code for this.
- QUIC limits: 250 concurrent request streams per connection (as Go's HTTP/2
  server), a 60-second idle timeout (event streams send a keep-alive every
  15 s, so they stay up), a 10-second handshake timeout, 16 KiB of headers
  and a 10-second header timeout.

`--http3` chooses: `auto` (the default) serves HTTP/3 and, if the UDP socket
cannot be opened, logs a warning and carries on with HTTP/2 and HTTP/1.1;
`on` refuses to start without it; `off` serves TCP only and sends no
`Alt-Svc`.

Why not `golang.org/x/net`: as of v0.65.0 it publishes only a low-level
QUIC package (`golang.org/x/net/quic`, marked not ready for production) and
no importable HTTP/3 server; Go 1.27's `net/http` uses its vendored copy
only in its own tests. HTTP/3 lives in one file,
[gateway/internal/transport/http3.go](../../gateway/internal/transport/http3.go),
so it can be swapped once the Go team ships one.

### UDP buffer sizes

quic-go asks the kernel for 7 MiB receive and send buffers on its UDP
socket. Linux caps them at `net.core.rmem_max` and `net.core.wmem_max`,
usually about 208 KiB; then quic-go logs once "failed to sufficiently
increase receive buffer size" and runs with the smaller buffers, which can
drop packets at high rates. Raise the caps on the host:

```sh
sudo sysctl -w net.core.rmem_max=7500000 net.core.wmem_max=7500000
# keep across reboots:
printf 'net.core.rmem_max=7500000\nnet.core.wmem_max=7500000\n' | sudo tee /etc/sysctl.d/90-distcache-gateway.conf
```

These two sysctls are host-wide, not per network namespace, so Docker's
`--sysctl` and Compose's `sysctls:` cannot set them for one container; set
them on the Docker host (or the Kubernetes node). On macOS and BSD the
defaults are usually enough. `QUIC_GO_DISABLE_RECEIVE_BUFFER_WARNING=true`
silences the warning without changing anything.

## 3. Setup

### Get it

Each release attaches `distcache-gateway-<version>-<os>-<arch>` archives
(Linux, macOS and Windows on amd64 and arm64; the binary, an example token
file, LICENSE and NOTICE), listed in `SHA256SUMS`, and publishes the image
`ghcr.io/rabbicse/distcache-gateway:<version>` for amd64 and arm64. To
build it yourself:

```sh
make gateway                      # bin/distcache-gateway and bin/gateway-bench
# or
cd gateway && go build ./cmd/distcache-gateway
```

### A token

```sh
distcache-gateway gen-token
```

prints a new token (`dcg_...`, 256 random bits), its SHA-256, and a token
file entry to start from. The token goes to the app (one per user); only the
hash goes in the token file. `distcache-gateway hash-token < token.txt`
hashes an existing token.

### Run locally

```sh
distcache-server &
distcache-gateway --tokens tokens.json --dev-self-signed --upstream 127.0.0.1:7390
curl -k https://localhost:8443/healthz
curl -k -H "Authorization: Bearer $TOKEN" -X PUT --data-binary 'hello' 'https://localhost:8443/v1/kv/greeting?ttl=60'
curl -k -H "Authorization: Bearer $TOKEN" https://localhost:8443/v1/kv/greeting
```

`--dev-self-signed` generates a certificate in memory (ECDSA P-256, seven
days, for localhost, 127.0.0.1, ::1, the host name and `--dev-hosts`) and
logs a warning with its SHA-256 fingerprint. It is for local testing only:
clients must skip verification (`curl -k`) or trust it explicitly
(`--dev-cert-out file.pem` writes the public certificate).

### Run in production

```sh
DISTCACHE_GATEWAY_UPSTREAM_PASSWORD_FILE=/run/secrets/distcache_password \
distcache-gateway --tokens /etc/distcache-gateway/tokens.json \
  --tls-cert /etc/distcache-gateway/tls/fullchain.pem --tls-key /etc/distcache-gateway/tls/key.pem \
  --upstream 10.0.0.5:7390 --cors-origins https://app.example.com
```

TLS is required; there is no plain-HTTP mode. Put the gateway on the public
side and DistCache on a private network only the gateway reaches.

### Docker

[deploy/docker/gateway/Dockerfile](../../deploy/docker/gateway/Dockerfile)
builds a distroless image running as uid 65532 (`make docker-gateway`), and
[deploy/docker/gateway/compose.yaml](../../deploy/docker/gateway/compose.yaml)
runs DistCache on an internal network behind the gateway; the comments at
its top list the steps, and
[the deployment guide](03-deployment.md#compose-with-the-gateway) runs it with
the published images. Both containers read the password from
`/run/secrets/distcache_password`, and the gateway starts once DistCache's
health check passes.

### Signals

`SIGHUP` reloads the token file and the certificate files; if either is
invalid the previous one stays and the error is logged. Rate-limit state
carries over for tokens whose name and limits did not change. `SIGINT` and
`SIGTERM` end event streams (each gets an `error` event with code
`shutting_down`), finish requests in flight within 15 seconds, and exit.

## 4. Settings

Each setting is a flag (`--listen :8443`), a line of the config file given
with `--config` (`listen :8443`; `#` starts a comment), and an environment
variable (`DISTCACHE_GATEWAY_LISTEN=:8443`). Precedence: default < config
file < environment < flags.

| Setting | Default | Meaning |
|---|---|---|
| `listen` | `:8443` | TCP address, and the UDP address for HTTP/3. |
| `tls-cert`, `tls-key` | | PEM certificate chain and key. Required unless `dev-self-signed`. |
| `dev-self-signed` | off | DEV ONLY: generate a certificate in memory. |
| `dev-cert-out` | | DEV ONLY: write the generated certificate (public part) here. |
| `dev-hosts` | | DEV ONLY: extra names or IPs for the generated certificate. |
| `http3` | `auto` | `auto` (HTTP/3 unless UDP cannot be opened), `on` (fail without it) or `off`. See section 2. |
| `upstream` | `127.0.0.1:7390` | One node, or comma-separated cluster seed nodes; `unix:/path` for a socket. |
| `upstream-user` | default user | ACL user the gateway authenticates as. |
| `upstream-password-file` | | File holding the upstream password. |
| `upstream-pool-size` | `64` | Connections in use per node and user. |
| `upstream-dial-timeout` | `5s` | Connect and AUTH timeout. |
| `tokens` | | The token file. Required. |
| `cors-origins` | none | Browser origins allowed to call the API, comma-separated; `*` for any. |
| `max-body` | `1mb` | Largest request body. |
| `max-value` | `512kb` | Largest stored value or published message. |
| `max-key` | `512` | Longest key or channel name in bytes, before the prefix. |
| `max-mget` | `100` | Most keys in one `/v1/mget`, and in one `mget` op of a batch. |
| `max-batch` | `100` | Most operations in one `/v1/batch`. |
| `compress` | `true` | Gzip JSON and protobuf responses for clients that accept gzip (`true` or `false`). Gzip request bodies are accepted either way. |
| `compress-min` | `1kb` | Smallest response body that is gzipped. |
| `max-ttl` | `0` (no cap) | Largest `?ttl=` in seconds. |
| `request-timeout` | `5s` | Timeout of each upstream call. |
| `sse-keepalive` | `15s` | Interval of keep-alive comments on event streams. |
| `max-streams` | `1000` | Open event streams across all tokens. |
| `log-level` | `info` | `debug`, `info`, `warn`, `error`. |
| `log-format` | `text` | `text` or `json` (log/slog). |

The upstream password has no flag, so it never appears in a process list.
It comes from `upstream-password-file`, else `DISTCACHE_GATEWAY_UPSTREAM_PASSWORD`,
else `/run/secrets/distcache_password` if that file exists (as for the
server). It is never logged.

## 5. The token file

JSON; unknown fields are refused, so a typo cannot silently widen access.

```json
{
  "tokens": [
    {
      "name": "web-alice",
      "sha256": "5983a60c6bd109ccc9cf66d2b8c8b9527440ca57df8a7392300bd753006f7f11",
      "subject": "alice",
      "key_prefix": "app:{sub}:",
      "channel_prefix": "app:{sub}:",
      "ops": ["read", "write", "publish", "subscribe"],
      "rate": 20,
      "burst": 40,
      "max_subscriptions": 4,
      "upstream_user": "app",
      "upstream_password_file": "/run/secrets/app_password"
    }
  ]
}
```

| Field | Meaning |
|---|---|
| `name` | Required, unique. Shown in logs; keeps the rate-limit state across reloads. |
| `sha256` | Required: hex SHA-256 of the bearer token. The token itself is never stored. |
| `subject` | Replaces `{sub}` in the prefixes. Letters, digits and `. _ @ -` only. |
| `key_prefix` | Prepended to every key; required for `read` and `write`. `{sub}` and `{name}` are replaced. |
| `channel_prefix` | Prepended to every channel; required for `publish` and `subscribe`. |
| `ops` | Any of `read` (GET, mget), `write` (PUT, DELETE, incr), `publish`, `subscribe`. |
| `rate`, `burst` | Token bucket: sustained requests per second (default 20) and bucket size (default 2 × rate). |
| `max_subscriptions` | Open event streams for this token (default 4). |
| `upstream_user` | DistCache ACL user this token's requests run as; default: the gateway's own user. |
| `upstream_password_file`, `upstream_password_env` | Where that user's password comes from (one of them). |

Other braces in a prefix stay as they are, which lets a prefix carry a Redis
hash tag: `"{u:{sub}}:"` becomes `{u:alice}:`, so all of a user's keys share
one cluster slot.

With `upstream_user`, DistCache checks every command again against that
user's ACL. Give it key and channel patterns that match the token's prefixes
and only the commands the gateway sends:

```
ACL SETUSER app on >... ~app:* &app:* +get +set +del +incrby +mget +publish +subscribe
```

A token whose prefix falls outside those patterns then gets `403 forbidden`
from DistCache even if the token file is wrong.

## 6. API

All endpoints but `/healthz` need `Authorization: Bearer <token>` (the scheme
is case-insensitive). Keys and channels in paths are percent-encoded and
relative to the token's prefix: with `key_prefix` `app:alice:`,
`/v1/kv/greeting` is the key `app:alice:greeting`. Responses are JSON (or
[protobuf](#protobuf) on request) with `Cache-Control: no-store`; in JSON,
values that are valid UTF-8 come back as text (`"encoding": "utf8"`),
others as standard base64 (`"encoding": "base64"`).

| Request | Op | Answer |
|---|---|---|
| `GET /v1/kv/{key}` | read | `200 {"key","value","encoding"}`, or `404 not_found`. With `Accept: application/octet-stream`, the raw bytes. |
| `PUT /v1/kv/{key}?ttl=60&nx&xx` | write | `200 {"stored": true}`; `412 precondition_failed` when `nx` (only if absent) or `xx` (only if present) is not met. Body: the raw bytes, or with `Content-Type: application/json` `{"value": "...", "encoding": "utf8"\|"base64"}`. |
| `DELETE /v1/kv/{key}` | write | `200 {"deleted": 0\|1}` |
| `POST /v1/kv/{key}/incr?by=N` | write | `200 {"value": n}`; `409 not_integer` when the value is not an integer. `by` defaults to 1 and may be negative. |
| `POST /v1/mget` `{"keys": [...]}` | read | `200 {"values": [{"key","value","encoding"} \| null, ...]}`, in order. |
| `POST /v1/publish/{channel}` | publish | `200 {"receivers": n}`. Body: the raw message, or JSON `{"message": "...", "encoding": ...}`. On a cluster, `n` counts the receiving node's subscribers. |
| `POST /v1/batch` `{"ops": [...]}` | per op | `200 {"results": [...]}`, one result per op, in order. See [Batches](#batches). |
| `GET /v1/subscribe/{channel}` | subscribe | `text/event-stream`, see below. |
| `POST /v1/tickets` `{"channel": "..."}` | subscribe | `200 {"ticket": "...", "expires_in": 30}` for `GET /v1/subscribe/{channel}?ticket=...`. |
| `GET /healthz` | none | `200 {"status": "ok", "protocol": "HTTP/2.0"}` when DistCache answers PING, else `503`. |

Unknown query parameters are refused (`400`), so a misspelt `?TTL=` cannot
store a key forever. Paths with `.` or `..` segments, even percent-encoded,
are cleaned by the router and answered with a redirect, never served.

### Batches

`POST /v1/batch` runs many operations in one request, so an app that needs
ten keys at start-up pays one round trip instead of ten. The body lists the
operations; each is one of the requests above, written as JSON:

```json
{"ops": [
  {"op": "get",     "key": "profile"},
  {"op": "put",     "key": "seen", "value": "1", "ttl": 3600, "nx": true},
  {"op": "put",     "key": "avatar", "value": "/9j/4AAQ", "encoding": "base64"},
  {"op": "delete",  "key": "draft"},
  {"op": "incr",    "key": "visits", "by": 1},
  {"op": "mget",    "keys": ["a", "b"]},
  {"op": "publish", "channel": "room", "message": "hi"}
]}
```

| Op | Fields | Stands for |
|---|---|---|
| `get` | `key` | `GET /v1/kv/{key}` |
| `put` | `key`, `value`, `encoding`, `ttl`, `nx`, `xx` | `PUT /v1/kv/{key}?ttl=&nx&xx` with a JSON body; `value` is required |
| `delete` | `key` | `DELETE /v1/kv/{key}` |
| `incr` | `key`, `by` (default 1) | `POST /v1/kv/{key}/incr?by=` |
| `mget` | `keys` | `POST /v1/mget` |
| `publish` | `channel`, `message`, `encoding` | `POST /v1/publish/{channel}` with a JSON body; `message` is required |

The answer is `200` with one result per op, in the order of the ops. A
result is the body that op's own route would answer, with `status`, the
HTTP status that route would have used, in front:

```json
{"results": [
  {"status": 200, "key": "profile", "value": "{\"name\":\"Alice\"}", "encoding": "utf8"},
  {"status": 412, "error": {"code": "precondition_failed", "message": "the key exists (nx)"}},
  {"status": 200, "stored": true},
  {"status": 200, "deleted": 1},
  {"status": 200, "value": 42},
  {"status": 200, "values": [{"key": "a", "value": "1", "encoding": "utf8"}, null]},
  {"status": 200, "receivers": 3}
]}
```

```sh
curl -k -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  --data '{"ops":[{"op":"put","key":"a","value":"1"},{"op":"incr","key":"n"},{"op":"mget","keys":["a","n"]}]}' \
  https://localhost:8443/v1/batch
```

Rules:

- **Nothing a run of single requests could not do.** Each op goes through
  the same code as its route: the token must grant its operation (`403
  forbidden` in its result otherwise), its key or channel gets the token's
  prefix and the same checks, and `max-value`, `max-key`, `max-mget` and
  `max-ttl` apply to it as to its route. A field that does not apply to an
  op (`ttl` on a `get`) is refused like an unknown query parameter.
- **Rate limit per op.** Each op takes one token from the token's bucket,
  as its own request would; the request's admission takes the first op's.
  Ops past an empty bucket are not run and get `429 rate_limited` in their
  result, and the response carries `Retry-After`. A batch of 50 ops
  therefore needs a `burst` of at least 50 to run whole.
- **One op failing does not fail the batch.** Refusals, `404`, `409`,
  `412` and upstream errors appear in that op's result; the others run.
- **Malformed batches are refused whole with `400`**, and nothing runs:
  invalid JSON, a field of the wrong type, an unknown field or op name,
  no ops, or more than `max-batch` ops. The body is limited by `max-body`.
- **Pipelined, in order, not atomic.** The ops are sent to DistCache as one
  pipeline on one connection, in request order, so later ops see the
  effects of earlier ones. On a cluster the ops are grouped by node (an
  `mget` is split by slot), each node gets one pipeline, the nodes are
  asked in parallel, and the results are put back in request order; ops on
  different nodes run in no fixed order relative to each other, and an op
  redirected with `MOVED` or `ASK` is sent again after its node's pipeline.
  Other clients' commands may run between the ops: a batch is not a
  transaction.

Batches are new: their latency and throughput against single requests
have not been measured yet (`gateway-bench -op batch`, section 9).

### Protobuf

JSON is the default. A client can use protobuf instead, chosen per request
and per direction:

- `Content-Type: application/x-protobuf` makes the request body protobuf;
- `Accept: application/x-protobuf` makes the response body protobuf.

The messages are in
[gateway/proto/gateway.proto](../../gateway/proto/gateway.proto); generate
classes from it with `protoc` (Swift, Kotlin, Java, and so on). A body is one
message without a length prefix.

| Route | Request body | Response body (2xx) |
|---|---|---|
| `GET /v1/kv/{key}` | | `Value` |
| `PUT /v1/kv/{key}` | `Payload` | `PutResponse` |
| `DELETE /v1/kv/{key}` | | `DeleteResponse` |
| `POST /v1/kv/{key}/incr` | | `IncrResponse` |
| `POST /v1/mget` | `MGetRequest` | `MGetResponse` |
| `POST /v1/publish/{channel}` | `Payload` | `PublishResponse` |
| `POST /v1/batch` | `BatchRequest` | `BatchResponse` |
| any error | | `Error` (`code`, `message`, as in JSON) |

Values are `bytes`, so there is no `encoding` field and no base64. In an
`MGetResponse` a missing key is a `Value` with its key and `found` false. A
`BatchResponse` holds one `OpResult` per op: `status` and a `oneof` with the
error or the op's result; a result that is zero (`deleted: 0`) is still
sent, because it is a `oneof` member. Query parameters (`ttl`, `nx`, `xx`,
`by`) are the same as for JSON; in a batch they are fields of the op.

```sh
P=gateway/proto/gateway.proto
printf 'keys: "a"\nkeys: "b"\n' | protoc --encode=distcache.gateway.v1.MGetRequest $P > mget.bin
curl -sk -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/x-protobuf' -H 'Accept: application/x-protobuf' \
  --data-binary @mget.bin https://localhost:8443/v1/mget |
  protoc --decode=distcache.gateway.v1.MGetResponse $P
```

Rules:

- **The same limits as JSON.** `max-body`, `max-value`, `max-key`,
  `max-mget` and `max-batch` apply as they do to JSON bodies; every check
  of the JSON route runs.
- **Unknown fields are skipped**, so clients built from a newer
  `gateway.proto` keep working. A body that is not well-formed protobuf (a
  length past the end, a truncated varint, a known field with the wrong
  wire type, a group) is `400 bad_request`. An `Op` with no known member
  refuses its batch. When an `Op` holds several members, the last one wins.
- **The media type decides.** A `PUT` or publish with `Content-Type:
  application/x-protobuf` is read as a `Payload` message. To store bytes
  that happen to be protobuf as they are, send them as
  `application/octet-stream` (or without a type), as before.
- **Not everything.** `/healthz` and `/v1/tickets` answer JSON; event
  streams stay `text/event-stream`; `GET /v1/kv/{key}` with `Accept:
  application/octet-stream` still answers the raw bytes.

The gateway has no protobuf library: the codec in
[gateway/internal/pbcodec](../../gateway/internal/pbcodec) is hand-written
on `encoding/binary`, checks every length before it slices, and has a fuzz
target (`make fuzz`). Size and speed against JSON have not been measured
yet.

### Compression

Responses are gzipped when the request's `Accept-Encoding` accepts gzip
(`gzip`, `x-gzip` or `*` with a `q` above 0; `gzip;q=0` refuses it) and
the body is at least `compress-min` bytes (default 1 KiB). Only JSON and
protobuf bodies are compressed: never event streams, never the raw bytes
of `GET /v1/kv/{key}` with `Accept: application/octet-stream`, and never
`POST /v1/tickets` (below). A compressible response carries `Vary:
Accept-Encoding`, whatever its size; a gzipped one has no
`Content-Length`. Browsers, `fetch` and most HTTP libraries (Go's
`net/http`, OkHttp, URLSession) ask for gzip and decompress on their own,
so `gateway-bench` is measuring gzipped responses for large bodies.

Request bodies may be gzipped too, with `Content-Encoding: gzip`:

```sh
curl --compressed -H "Authorization: Bearer $TOKEN" https://localhost:8443/v1/kv/report

gzip -c body.json > body.gz
curl -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -H 'Content-Encoding: gzip' --data-binary @body.gz https://localhost:8443/v1/batch
```

Limits:

- **`max-body` caps both sides.** The compressed body is limited to
  `max-body`, and so is the decompressed body: a byte past it ends the
  request with `413 too_large`, so a small "zip bomb" that inflates to
  gigabytes is read only up to `max-body` before it is refused.
- **gzip or nothing.** `Content-Encoding` must be `gzip`, `x-gzip` or
  `identity`; any other coding, a list (`gzip, gzip`) or two headers is
  `415 unsupported_media_type`. A body that is not valid gzip (bad header,
  bad checksum, truncated) is `400 bad_request`.
- The gzip level is `BestSpeed`, and writers and readers are pooled.
  Neither the CPU cost nor the bytes saved have been measured yet.

**BREACH.** Compressing a response that holds both a secret and text an
attacker controls lets the attacker recover the secret from response
sizes. Bearer tokens never appear in a response; subscription tickets do,
so `POST /v1/tickets` is never compressed. The API uses no cookies, so
another site cannot make a browser send authenticated requests to measure.
What remains is a value that mixes a secret with text another writer chose:
if several users share one key prefix and that matters to you, set
`compress false`.

### Event streams

`GET /v1/subscribe/{channel}` subscribes on a connection of its own to
DistCache and streams:

```
retry: 3000
event: subscribed
data: {"channel":"room"}

event: message
data: {"channel":"room","data":"hello","encoding":"utf8"}

: keepalive

event: error
data: {"code":"upstream_closed"}
```

A keep-alive comment comes every `sse-keepalive`. `event: error` (code
`upstream_closed` or `shutting_down`) ends the stream; reconnect after a
pause. A reader that stops reading is dropped once a write has waited 10
seconds past the keep-alive interval.

A browser's `EventSource` cannot send an `Authorization` header, so a page
first calls `POST /v1/tickets` with its token and opens
`/v1/subscribe/{channel}?ticket=...`. A ticket is random, single-use, valid
for one channel and for 30 seconds, so one that lands in a log or the
browser history is worthless. Native apps send the bearer header directly.

### Errors

Every error has the same shape and an HTTP status that matches (for a
client that accepts protobuf, an `Error` message with the same fields):

```json
{"error": {"code": "rate_limited", "message": "too many requests for this token"}}
```

| Status | Code | When |
|---|---|---|
| 400 | `bad_request` | Invalid key, channel, query parameter, JSON or base64; a malformed batch. |
| 401 | `unauthorized`, `invalid_ticket` | Missing or unknown token (with `WWW-Authenticate: Bearer`); bad ticket. |
| 403 | `forbidden` | The token lacks the operation, or DistCache's ACL refused it. |
| 403 | `origin_not_allowed` | CORS preflight from an origin not in `cors-origins`. |
| 404 | `not_found` | No such key, or no such endpoint. |
| 405 | `method_not_allowed` | With an `Allow` header. |
| 409 | `wrong_type`, `not_integer` | The key holds a non-string; incr on a non-integer or overflow. |
| 412 | `precondition_failed` | `nx` or `xx` not met. |
| 413 | `too_large` | Body over `max-body` (compressed or decompressed), value or message over `max-value`. |
| 415 | `unsupported_media_type` | `/v1/mget` or `/v1/batch` without `application/json` or `application/x-protobuf`; `/v1/tickets` without `application/json`; a `Content-Encoding` other than `gzip` or `identity`. |
| 429 | `rate_limited`, `too_many_streams` | Token bucket empty (with `Retry-After` in seconds; in a batch, per op); stream cap reached. |
| 502 | `upstream_unavailable`, `upstream_error`, `upstream_auth` | DistCache unreachable, refused for another reason, or the gateway's credentials are wrong. |
| 503 | `upstream_unavailable`, `too_many_streams` | DistCache loading, busy, down or read-only; the gateway's stream cap reached. |
| 504 | `upstream_timeout` | No answer within `request-timeout`. |
| 507 | `cache_full` | DistCache is out of memory (`maxmemory` with `noeviction`). |

The text of DistCache's error goes to the gateway's log, not to the client.

## 7. Security model

The gateway assumes its clients are hostile: anyone can extract a token from
an app and craft requests.

- **Confinement by construction.** The gateway prepends the token's prefix
  to every key and channel; the client only ever names the part after it.
  Keys are checked (not empty, at most `max-key` bytes, valid UTF-8, no
  control characters, no `.` or `..` segment even when escaped as `..%2F`;
  a failed check is a 400 on every method), and RESP bulk strings carry the
  bytes as they are, so a key cannot inject a command. The
  tests try `../`, encoded slashes, NUL, CRLF, overlong keys, keys that look
  like other prefixes and wildcard characters; every command that reaches
  DistCache stays under the prefix.
- **A closed set of operations.** GET, SET (with EX/NX/XX), DEL, INCRBY,
  MGET, PUBLISH and SUBSCRIBE are the only commands the gateway can send.
  There is no passthrough, no scripting, no admin command.
- **Defence in depth.** With `upstream_user`, DistCache's own ACL (key and
  channel patterns, allowed commands) applies to each token's requests.
- **Tokens.** Stored as SHA-256 hashes; the presented token is hashed and
  compared in constant time. 256-bit random tokens make guessing pointless.
- **Abuse limits.** A token bucket per token (`429` with `Retry-After`;
  each op of a batch takes its own token), `max-body` and `max-value`,
  `max-mget`, `max-batch`, per-token and global event-stream
  caps, header (10 s), body (30 s) and write deadlines, a timeout on every
  upstream call, and a bounded upstream connection pool.
- **Browsers.** CORS only for listed origins, never with credentials (the
  API uses bearer tokens, not cookies). Responses carry `nosniff`,
  `no-store`, `Referrer-Policy: no-referrer` and a `default-src 'none'`
  content security policy. Subscription tickets keep tokens out of URLs.
- **Compression.** Tokens never appear in a response and ticket responses
  are never gzipped, so compression gives no BREACH-style size oracle on
  them; a gzip request body is capped at `max-body` after decompression.
- **No secrets in logs.** One line per request (log/slog): method, route
  pattern, status, size, duration, protocol, token *name* and client IP.
  Never the path (keys may be personal data), the query (tickets), headers
  (tokens), values or the upstream password.
- **TLS only.** TLS 1.2 or newer, with a certificate that can be replaced
  with `SIGHUP`.

What it does not do: it does not authenticate users. Your backend signs
users in, issues each a token (or picks one from a pool) and keeps the token
file current; revoke a token by removing it and sending `SIGHUP`.

## 8. Upstream: one node or a cluster

The gateway's RESP client discovers the topology on first use with `CLUSTER
SLOTS`. A node with cluster support disabled makes it a single-node client
of the first seed that answers. On a cluster it keeps a slot map, routes
each key to its slot's primary (CRC16 with hash tags), follows `MOVED`
(remembering the new owner and refreshing the map in the background) and
`ASK` (sending `ASKING` first, without changing the map), and retries
`TRYAGAIN`. `/v1/mget` groups keys by slot, pipelines the groups for each
node on one connection and asks the nodes in parallel; `/v1/batch` does the
same with its ops, keeping each node's ops in request order. Each event stream has
a connection of its own; `PUBLISH` reaches subscribers on every node.

The gateway connects with `--upstream-user` and the upstream password for
topology and health checks, and as each token's `upstream_user` for its
requests: one connection pool per node and user.

## 9. Benchmark

[scripts/gateway-netem.sh](../../scripts/gateway-netem.sh) (`make
gateway-netem`, Linux with Docker) measures request latency (p50, p90, p99)
and throughput for HTTP/3, HTTP/2 and HTTP/1.1 under emulated networks:

| Condition | Round trip added | Loss per direction |
|---|---|---|
| `0:0` | 0 ms | 0% |
| `50:0` | 50 ms | 0% |
| `50:1` | 50 ms | 1% |
| `100:3` | 100 ms | 3% |

It starts DistCache, the gateway (in DistCache's network namespace, so that
hop stays on loopback) and a client container with `NET_ADMIN` on a
user-defined bridge network, applies `tc qdisc ... netem` on both sides of
the client-gateway link, and runs `gateway-bench` for each protocol and
condition. Raise the host's UDP buffer caps first (section 2); the script
warns when they are below what quic-go wants and records them with the
results. It creates only `distcache-netem-*` containers and the
`distcache-netem-net` network, removes only those, and never removes images.

```sh
scripts/gateway-netem.sh                                  # defaults: 20 s per run, 16 clients, 80% GET
REPS=3 DURATION=30s CLIENTS=32 scripts/gateway-netem.sh   # medians of three
```

`gateway-bench -op batch -batch 20` sends `POST /v1/batch` requests of 20
ops each (80% `get`, 20% `put`); its `requests` and `rps` count batches,
and `ops_per_request` records the size. Each op takes one token of the rate
limit, so give the bench token a `rate` and `burst` to match. Batch numbers
are pending: none have been measured yet.

Results: see [docs/benchmarks.md](../benchmarks.md).

### Load test with k6

[examples/gateway/k6/gateway.js](../../examples/gateway/k6/gateway.js) is a
k6 script for the key-value API (GET, PUT, incr and mget with a bearer
token, `insecureSkipTLSVerify` for `--dev-self-signed`), with a Trend and
thresholds per operation. `TARGETS=gateway scripts/k6-showcase.sh` runs it
in Docker against DistCache, or with `BACKENDS="distcache redis"` against
DistCache and then Redis 8.4, and writes `k6 --summary-export` JSON per run.
The load-test token gets its own `rate` and `burst` in the token file, so the
test measures the gateway rather than the per-token limiter. Details and how
to read the results: [examples/gateway/README.md](../../examples/gateway/README.md#load-test-with-k6).

## 10. Examples

[examples/gateway](../../examples/gateway/README.md) has a browser page
(`fetch` and `EventSource` with tickets), an iOS/macOS Swift package
(`URLSession`, which switches to HTTP/3 by itself when the gateway offers
it) and an Android app (OkHttp, with Cronet underneath, which is what gives
Android apps HTTP/3).
