#!/usr/bin/env bash
# Records the web console demo and writes docs/assets/screenshots/demo.gif.
# Prerequisites: Google Chrome or Chromium (set CHROME to its path if it is
# not in the default place) and ffmpeg. Builds and starts a throwaway server
# on ports 6390 and 7390, so those ports must be free.
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/demo-env.sh"
command -v ffmpeg >/dev/null || { echo "ffmpeg not found" >&2; exit 1; }
DEMO_SEED=late
# Fewer load connections than the screenshots use, so the recording Chrome keeps up.
DEMO_CLIENTS=8
demo_start

# The recording clicks "Load sample data" itself. Once the sample keys exist,
# add the extra cities and stream entries in the background.
(
  until [ "$("$BIN/distcache-cli" -p $RESP_PORT EXISTS sample:geo)" = "1" ]; do sleep 0.2; done
  demo_topup
) &
DEMO_PIDS+=($!)

FPS=8
OUT="$ROOT/docs/assets/screenshots/demo.gif"
FRAMES="$TMP/frames"

(cd "$ROOT" && go run ./src/cmd/democapture -chrome "$CHROME" -url "$BASE" \
  -out "$FRAMES" -fps $FPS -width 1280 -height 800)

# Two passes: build one palette for the whole clip, then dither with it.
ffmpeg -v error -y -framerate $FPS -i "$FRAMES/frame_%04d.png" \
  -vf "fps=$FPS,scale=1000:-1:flags=lanczos,palettegen=stats_mode=diff" "$TMP/palette.png"
ffmpeg -v error -y -framerate $FPS -i "$FRAMES/frame_%04d.png" -i "$TMP/palette.png" \
  -lavfi "fps=$FPS,scale=1000:-1:flags=lanczos[x];[x][1:v]paletteuse=dither=bayer:bayer_scale=5:diff_mode=rectangle" \
  "$OUT"

ls -l "$OUT"
