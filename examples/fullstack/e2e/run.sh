#!/usr/bin/env bash
# Runs the end-to-end check against both apps. Needs a DistCache (or Redis)
# already listening on DISTCACHE_ADDR (default localhost:6379), with
# DISTCACHE_PASSWORD if it has one, plus go, node and distcache-cli (make
# build; DISTCACHE_CLI to point elsewhere). Builds the React app, starts
# backend-go on :8081 and go-htmx on :8082 with a throwaway key prefix, runs
# e2e.mjs against each, then stops them and deletes the keys it made.
set -euo pipefail
cd "$(dirname "$0")/.."

export DISTCACHE_ADDR="${DISTCACHE_ADDR:-localhost:6379}"
export KEY_PREFIX="ex:fs:e2e:$$:"
host="${DISTCACHE_ADDR%:*}"
port="${DISTCACHE_ADDR##*:}"
cli="${DISTCACHE_CLI:-../../bin/distcache-cli}"
# The CLI deletes the keys afterwards: without it the run would leave them
# behind, so stop before starting anything.
if [ ! -x "$cli" ]; then
  echo "FAIL setup: distcache-cli not found at $cli (run make build, or set DISTCACHE_CLI)" >&2
  exit 1
fi
# The CLI reads the password from the environment, so it stays off the command line.
export REDISCLI_AUTH="${DISTCACHE_PASSWORD:-}"
[ -n "$REDISCLI_AUTH" ] || unset REDISCLI_AUTH
if ! "$cli" -h "$host" -p "$port" PING | grep -q PONG; then
  echo "FAIL setup: no PONG from $DISTCACHE_ADDR (is the server up, is DISTCACHE_PASSWORD right?)" >&2
  exit 1
fi
tmp="$(mktemp -d)"
pids=()

cleanup() {
  for p in "${pids[@]}"; do kill "$p" 2>/dev/null || true; done
  wait 2>/dev/null || true
  "$cli" -h "$host" -p "$port" --scan --pattern "${KEY_PREFIX}*" | while read -r k; do
    "$cli" -h "$host" -p "$port" DEL "$k" >/dev/null
  done
  rm -rf "$tmp"
}
trap cleanup EXIT

(cd frontend-react && npm ci --silent && npm run build --silent)
(cd backend-go && go build -o "$tmp/api" .)
(cd go-htmx && go build -o "$tmp/htmx" .)

STATIC_DIR=frontend-react/dist PORT=8081 "$tmp/api" >"$tmp/api.log" 2>&1 & pids+=($!)
PORT=8082 "$tmp/htmx" >"$tmp/htmx.log" 2>&1 & pids+=($!)

wait_http() {
  for _ in $(seq 50); do curl -fsS "$1" >/dev/null 2>&1 && return 0; sleep 0.2; done
  echo "FAIL start: $1 did not answer"; cat "$tmp"/*.log; exit 1
}
wait_http http://localhost:8081/api/status
wait_http http://localhost:8082/status

echo "== backend-go + React (:8081)"
curl -fsS http://localhost:8081/ | grep -q '<div id="root">' && echo "OK serves the React build"
node e2e/e2e.mjs json http://localhost:8081
echo "== go-htmx (:8082)"
node e2e/e2e.mjs htmx http://localhost:8082
