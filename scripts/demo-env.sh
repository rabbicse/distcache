# Shared setup for scripts/screenshots.sh and scripts/demo-gif.sh. Source it;
# do not run it. It builds the server, the load tool and the CLI, starts a
# server on RESP port 6390 and console port 7390 with no password, loads the
# console's sample data and a few extra keys, and starts background load so
# the dashboard has live numbers. An EXIT trap stops everything it started
# and removes the temporary directory.
#
# Sets: ROOT, TMP, BIN, BASE (console URL), CHROME, DEMO_PIDS.
# Functions: demo_start, demo_seed, demo_topup, demo_exec, demo_key_url.
# DEMO_CLIENTS sets the load tool's connections (default 50).
# DEMO_SEED=late makes demo_start skip loading the sample data, for a caller
# that loads it itself (the demo GIF clicks "Load sample data").

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
BASE="http://127.0.0.1:7390"
RESP_PORT=6390
WEB_PORT=7390
if [ -z "${CHROME:-}" ]; then
  if [ "$(uname)" = "Darwin" ]; then
    CHROME="/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"
  else
    CHROME="google-chrome"
  fi
fi
DEMO_PIDS=()

# demo_cleanup stops the processes demo_start launched, by captured pid, and
# removes the temporary directory.
demo_cleanup() {
  set +e
  local pid
  for pid in "${DEMO_PIDS[@]:-}"; do
    [ -n "$pid" ] && kill "$pid" 2>/dev/null
  done
  for pid in "${DEMO_PIDS[@]:-}"; do
    [ -n "$pid" ] && wait "$pid" 2>/dev/null
  done
  [ -n "${TMP:-}" ] && rm -rf "$TMP"
  return 0
}

# demo_exec runs one console command through POST /console/exec.
demo_exec() {
  curl -fsS -b "$TMP/cookies" -H "X-CSRF-Token: $CSRF" \
    --data-urlencode "cmd=$1" "$BASE/console/exec" >/dev/null
}

# demo_key_url prints the key-page URL for a key name (base64url, no padding).
demo_key_url() {
  printf '%s/key?k=%s' "$BASE" "$(printf '%s' "$1" | base64 | tr '+/' '-_' | tr -d '=\n')"
}

# demo_seed loads the console's sample data, then tops up geo to 10 cities
# and the stream to 50 entries.
demo_seed() {
  local i
  curl -fsS -b "$TMP/cookies" -H "X-CSRF-Token: $CSRF" -X POST "$BASE/console/seed" >/dev/null
  demo_topup
}

# demo_topup adds the extra geo cities and stream entries; it needs the sample
# keys to exist.
demo_topup() {
  local i
  demo_exec 'GEOADD sample:geo 77.2090 28.6139 Delhi 72.8777 19.0760 Mumbai 88.3639 22.5726 Kolkata 85.3240 27.7172 Kathmandu 79.8612 6.9271 Colombo 73.5093 4.1755 Male 100.5018 13.7563 Bangkok 96.1951 16.8409 Yangon'
  for i in $(seq 1 49); do
    demo_exec "XADD sample:stream * event click n $i"
    sleep 0.1
  done
}

# demo_start builds, starts the server, loads the data and starts the load.
demo_start() {
  if ! command -v "$CHROME" >/dev/null 2>&1 && [ ! -x "$CHROME" ]; then
    echo "Chrome or Chromium not found; set CHROME to its path" >&2
    return 1
  fi
  local p
  for p in $RESP_PORT $WEB_PORT; do
    if (exec 3<>"/dev/tcp/127.0.0.1/$p") 2>/dev/null; then
      echo "port $p is already in use; stop whatever uses it and retry" >&2
      return 1
    fi
  done

  TMP="$(mktemp -d)"
  trap demo_cleanup EXIT
  BIN="$TMP/bin"
  mkdir -p "$BIN" "$TMP/data"
  (cd "$ROOT" &&
    go build -o "$BIN/distcache-server" ./src/cmd/distcache-server &&
    go build -o "$BIN/distcache-bench" ./src/cmd/distcache-bench &&
    go build -o "$BIN/distcache-cli" ./src/cmd/distcache-cli) || return 1

  "$BIN/distcache-server" --port $RESP_PORT --web-port $WEB_PORT --dir "$TMP/data" \
    >"$TMP/server.log" 2>&1 &
  DEMO_PIDS+=($!)
  local i
  for i in $(seq 1 100); do
    curl -fs -o /dev/null "$BASE/" && break
    sleep 0.1
  done
  curl -fs -c "$TMP/cookies" -o "$TMP/index.html" "$BASE/" || {
    echo "console did not start; see $TMP/server.log" >&2
    return 1
  }
  CSRF="$(sed -n 's/.*<meta name="csrf" content="\([^"]*\)".*/\1/p' "$TMP/index.html" | head -1)"
  [ -n "$CSRF" ] || { echo "no CSRF token on the dashboard page" >&2; return 1; }

  [ "${DEMO_SEED:-now}" = "now" ] && demo_seed

  "$BIN/distcache-bench" -p $RESP_PORT -c "${DEMO_CLIENTS:-50}" -P 16 -n 100000000 -t set,get -r 100000 \
    >"$TMP/bench.log" 2>&1 &
  DEMO_PIDS+=($!)
  # (-n is large so the load outlasts the recording.) Let the dashboard collect history: its sparklines fill one point a second.
  sleep 25
}
