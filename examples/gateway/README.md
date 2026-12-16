# distcache-gateway examples

Clients of the HTTP gateway ([docs/guides/09-gateway.md](../../docs/guides/09-gateway.md)),
for apps that cannot speak RESP: browsers and phones.

| Folder | Platform | HTTP stack | HTTP/3 when the gateway offers it |
|---|---|---|---|
| [browser](browser/README.md) | any modern browser | `fetch` and `EventSource` | automatic (the browser follows `Alt-Svc`) |
| [ios](ios/README.md) | iOS 16+, macOS 13+ (Swift package) | `URLSession` | automatic in `URLSession` |
| [android](android/README.md) | Android 8+ (Kotlin) | OkHttp, with Cronet underneath | through Cronet (Google Play services) |

Each one stores a value with a TTL, reads it back, increments a counter, reads
several keys at once, subscribes to a channel, publishes to it and deletes the
key. Keys and channels are relative to the token's prefix.

## Load test with k6

[k6/gateway.js](k6/gateway.js) is a [k6](https://k6.io) script (standard
modules only) for the key-value API: each VU runs a mix of `GET /v1/kv/{key}`
(70%), `PUT /v1/kv/{key}?ttl=3600` (20%), `POST /v1/kv/{key}/incr` (5%) and
`POST /v1/mget` (5%, 10 keys) with a bearer token, in a closed loop. `setup()`
checks `/healthz` and writes the keys the VUs read, and the checks verify
every value that comes back. Each operation has a Trend (`gw_get`, `gw_put`,
`gw_incr`, `gw_mget`) and a success counter (`ok_*`). Thresholds: under 1%
failed requests, checks above 99%, p95 under `P95_MS` (100 ms) overall and
per operation. k6 speaks HTTP/2 over TLS and has no HTTP/3; for HTTP/3 see
`scripts/gateway-netem.sh`.

On a Linux host with Docker, from the repository root:

```sh
TARGETS=gateway scripts/k6-showcase.sh                                # DistCache
TARGETS=gateway BACKENDS="distcache redis" scripts/k6-showcase.sh     # and the same against Redis 8.4
TARGETS=gateway GATEWAY_VUS=128 STEADY=5m VALUE_SIZE=1024 scripts/k6-showcase.sh
```

[scripts/k6-showcase.sh](../../scripts/k6-showcase.sh) starts DistCache (or
`redis:8.4.8`) and the gateway as `distcache-k6-*` containers, the gateway
with `--dev-self-signed` on `127.0.0.1:18443` and a throwaway token, runs
`grafana/k6` on the same Docker network with `--summary-export`, and removes
only its own containers. Results and how to read them:
[examples/fullstack/README.md](../fullstack/README.md#reading-the-results)
(the same layout, with `gateway` as the target).

Against a gateway you run yourself:

```sh
GATEWAY_TOKEN=dcg_... k6 run -e BASE_URL=https://localhost:8443 examples/gateway/k6/gateway.js
```

`INSECURE=1` (the default) accepts a self-signed certificate
(`--dev-self-signed`); set `INSECURE=0` against a real one. The header of the
script lists the other settings (`VUS`, stage lengths, the operation mix,
`KEYS`, `VALUE_SIZE`, `MGET_KEYS`, `THINK_MS`).

**Rate limits.** The gateway gives each token a token bucket (`rate`, 20
requests per second by default, and `burst`). With a default token, a load
test measures the limiter, so give the load-test token its own `"rate"` and
`"burst"` in the token file; `k6-showcase.sh` writes one with 1000000 for its
throwaway token and leaves every other token alone. A 429 is not counted as a
failed request: it is counted in `limited_total` and `rate_limited`, the VU
waits for `Retry-After`, and the `rate_limited` threshold (under 1%) fails the
run so a misconfigured token is plain to see. `RATE_LIMIT_OK=1` drops that
threshold, to watch the limiter on purpose.
