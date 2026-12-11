# Browser example

One static page, [index.html](index.html), that uses the gateway with
`fetch` (keys, counters, publish) and `EventSource` (live messages). No build
step and no dependencies.

## Run it

1. Start DistCache and the gateway. For a local try, the gateway can make
   its own certificate (dev only):

   ```sh
   distcache-server &
   cd gateway
   go run ./cmd/distcache-gateway gen-token          # note the token, copy the entry
   # write tokens.json with that entry (see docs/guides/09-gateway.md)
   go run ./cmd/distcache-gateway --tokens tokens.json --dev-self-signed \
     --cors-origins http://localhost:8080
   ```

2. Serve this folder on the origin you allowed:

   ```sh
   cd examples/gateway/browser
   python3 -m http.server 8080
   ```

3. With the dev certificate, open <https://localhost:8443/healthz> once and
   accept the warning, so the browser trusts it for `fetch`. With a real
   certificate, skip this.

4. Open <http://localhost:8080>, paste the token, and try PUT, GET, INCR,
   Subscribe and Publish. Open a second tab to see messages arrive.

## What it shows

- Every request carries `Authorization: Bearer <token>`. Keys and channels
  are relative: the gateway adds the token's prefix, so `greeting` is stored
  as, for example, `app:alice:greeting`.
- `EventSource` cannot send headers, so subscribing first asks
  `POST /v1/tickets` for a single-use ticket valid for 30 seconds and puts it
  in the stream URL. When the stream drops, the page gets a new ticket and
  reconnects.
- Output is written with `textContent`, never `innerHTML`: values come from
  other users.
- The token stays in memory. A real app gets a per-user token from its own
  backend after login, rather than shipping one in the page.

Browsers use HTTP/2 to the gateway, one connection for every request and
stream. They switch to HTTP/3 by themselves when the gateway is built with
HTTP/3 and answers with `Alt-Svc`.
