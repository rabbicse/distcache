#!/usr/bin/env bash
# Regenerates the web console screenshots in docs/assets/screenshots.
# Prerequisite: Google Chrome or Chromium (set CHROME to its path if it is
# not in the default place). Builds and starts a throwaway server on ports
# 6390 and 7390, so those ports must be free.
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/demo-env.sh"
demo_start

OUT="$ROOT/docs/assets/screenshots"
mkdir -p "$OUT"

# Messages for the Pub/Sub page, published while it is open.
(
  for n in $(seq 1 400); do
    "$BIN/distcache-cli" -p $RESP_PORT PUBLISH news "order $n shipped" >/dev/null 2>&1
    sleep 0.2
  done
) &
DEMO_PIDS+=($!)

# shot <file> <url>: one 1440x900 screenshot with a fresh Chrome profile.
# --timeout (not --virtual-time-budget) because the live pages keep an event
# stream open, which stops virtual time from ever finishing.
shot() {
  rm -f "$OUT/$1.png"
  "$CHROME" --headless=new --disable-gpu --hide-scrollbars --window-size=1440,900 \
    --user-data-dir="$TMP/chrome-$1" --timeout=7000 \
    --screenshot="$OUT/$1.png" "$2" >/dev/null 2>&1
  [ -s "$OUT/$1.png" ] || { echo "screenshot $1 was not written" >&2; return 1; }
}

shot dashboard "$BASE/"
shot keyspace "$BASE/keyspace"
shot zset "$(demo_key_url sample:zset)"
shot stream "$(demo_key_url sample:stream)"
shot geo "$(demo_key_url sample:geo)"
shot console "$BASE/console"
shot pubsub "$BASE/pubsub?ch=news"

ls -l "$OUT"/*.png
