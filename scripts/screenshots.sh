#!/usr/bin/env bash
# Regenerates the web console screenshots in docs/assets/screenshots.
# Prerequisite: Google Chrome or Chromium (set CHROME to its path if it is
# not in the default place). The live Pub/Sub page is captured with
# src/cmd/democapture, the rest with Chrome's --screenshot. The Explore and edit pages are also captured with
# democapture, which clicks Run first. The Server pages (slow log, clients,
# config) are plain Chrome shots; the Monitor page is captured with
# democapture, which clicks Start while a background loop runs commands. Builds and starts
# a throwaway server on ports 6390 and 7390, so those ports must be free.
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/demo-env.sh"
demo_start

OUT="$ROOT/docs/assets/screenshots"
mkdir -p "$OUT"

# The Pub/Sub page is captured by democapture, which waits for live messages;
# Chrome's --screenshot would capture it before the first one arrives.
(cd "$ROOT" && go build -o "$BIN/democapture" ./src/cmd/democapture)

# Messages for the Pub/Sub page, alternating between a channel and a
# pattern-matched channel, published until the cleanup stops this loop.
(
  n=0
  while :; do
    n=$((n + 1))
    if [ $((n % 2)) -eq 1 ]; then
      "$BIN/distcache-cli" -p $RESP_PORT PUBLISH news "headline $n: cache warmed" >/dev/null 2>&1 || true
    else
      "$BIN/distcache-cli" -p $RESP_PORT PUBLISH orders.eu "{\"order\":$n,\"status\":\"shipped\"}" >/dev/null 2>&1 || true
    fi
    sleep 0.4
  done
) &
DEMO_PIDS+=($!)

# shot <file> <url>: one 1440x900 screenshot with a fresh Chrome profile,
# taken as soon as the document has loaded; data streamed in afterwards is
# not in it. --timeout only caps that wait (--virtual-time-budget would never
# finish while a page keeps an event stream open).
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

# The Pub/Sub shot is taller, so the live log and the Active channels box
# below it both fit. It waits until the log holds six messages and the box,
# refreshed after the stream subscribed, lists the channel; it fails rather
# than cut the page off if the page grew taller than the window first.
rm -f "$OUT/pubsub.png"
"$BIN/democapture" -chrome "$CHROME" -width 1440 -height 1500 \
  -url "$BASE/pubsub?ch=news&pat=orders.*" -shot "$OUT/pubsub.png" \
  -wait "document.querySelectorAll('#pubsub-log li').length >= 6 && !!document.querySelector('tr[data-channel=\"news\"]') && document.documentElement.scrollHeight <= window.innerHeight"
[ -s "$OUT/pubsub.png" ] || { echo "screenshot pubsub was not written" >&2; exit 1; }

# The Explore shot is the ZINCRBY demo after a run: democapture clicks Run
# and waits for the before and after views, which highlight the changed rows
# of the diff and the table.
rm -f "$OUT/explore.png"
"$BIN/democapture" -chrome "$CHROME" -width 1440 -height 1100 \
  -url "$BASE/explore/op?name=ZINCRBY" \
  -click '#explore-panel form.explore-run button[type="submit"]' -shot "$OUT/explore.png" \
  -wait "document.querySelectorAll('#explore-result .explore-side').length >= 2"
[ -s "$OUT/explore.png" ] || { echo "screenshot explore was not written" >&2; exit 1; }

# The edit shot: the form is fetched when Edit is clicked, so the run opens
# the hash, clicks the first row's Edit, changes the value and clicks Save,
# which shows the confirm panel with the exact commands. It waits for the
# panel.
rm -f "$OUT/edit.png"
"$BIN/democapture" -chrome "$CHROME" -width 1440 -height 1000 \
  -url "$(demo_key_url sample:hash)" -shot "$OUT/edit.png" \
  -click 'tr[data-edit-scope] button[data-edit-open]' \
  -step 'fill:tr[data-edit-scope] .edit-form textarea[name=value]=>Ada Lovelace' \
  -step 'click:tr[data-edit-scope] .edit-form button[type=submit]' \
  -wait "!!document.querySelector('#edit-panel .edit-confirm')"
[ -s "$OUT/edit.png" ] || { echo "screenshot edit was not written" >&2; exit 1; }

# The Server pages. Clients and Config come first, while the load tool's
# connections are open. The slow log comes last: the Lua loops below hold every
# shard lock, so the load tool's own commands would queue behind them and fill
# the log. The load tool is stopped first (DEMO_PIDS[1], started by
# demo_start), the log is cleared, and three loops over a million keys, each
# slower than the 100 ms threshold, are its entries.
shot server-clients "$BASE/server/clients"
shot server-config "$BASE/server/config?q=pass"

cli() { "$BIN/distcache-cli" -p $RESP_PORT "$@" >/dev/null; }
kill "${DEMO_PIDS[1]}" 2>/dev/null || true
wait "${DEMO_PIDS[1]}" 2>/dev/null || true
sleep 1
cli CONFIG SET slowlog-log-slower-than 100000
cli SLOWLOG RESET
cli EVAL "for i = 1, 1000000 do redis.call('SET', 'tmp:' .. i, i) end return 1" 0
cli EVAL "for i = 1, 1000000 do redis.call('GET', 'tmp:' .. i) end return 1" 0
cli EVAL "for i = 1, 1000000 do redis.call('DEL', 'tmp:' .. i) end return 1" 0
shot server-slowlog "$BASE/server/slowlog"

# The Monitor shot: a background loop runs SET and INCR on user:* keys, and
# democapture opens the Monitor tab, limits it to that key pattern, clicks
# Start and waits for six masked lines.
(
  n=0
  while :; do
    n=$((n + 1))
    "$BIN/distcache-cli" -p $RESP_PORT SET "user:$((n % 20)):session" "token-$n" >/dev/null 2>&1 || true
    "$BIN/distcache-cli" -p $RESP_PORT INCR "user:$((n % 20)):visits" >/dev/null 2>&1 || true
    sleep 0.1
  done
) &
DEMO_PIDS+=($!)
rm -f "$OUT/server-monitor.png"
"$BIN/democapture" -chrome "$CHROME" -width 1440 -height 900 \
  -url "$BASE/server/monitor" -shot "$OUT/server-monitor.png" \
  -click 'form.monitor-start input[name=key]' \
  -step 'fill:form.monitor-start input[name=key]=>user:*' \
  -step 'click:form.monitor-start button[type=submit]' \
  -wait "document.querySelectorAll('#monitor-log li').length >= 6 && document.documentElement.scrollHeight <= window.innerHeight"
[ -s "$OUT/server-monitor.png" ] || { echo "screenshot server-monitor was not written" >&2; exit 1; }

ls -l "$OUT"/*.png
