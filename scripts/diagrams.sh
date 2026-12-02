#!/usr/bin/env bash
# Renders the archify diagram sources in docs/diagrams/src into interactive
# HTML (docs/diagrams/*.html, not committed) and README-ready SVG
# (docs/diagrams/*.svg) that follows the reader's light or dark theme.
#
#   ARCHIFY=/path/to/archify/archify scripts/diagrams.sh            # all
#   ARCHIFY=/path/to/archify/archify scripts/diagrams.sh c4-context  # one
#
# ARCHIFY points at the archify skill directory (the one holding
# bin/archify.mjs) from https://github.com/tt-a1i/archify. Needs Node 18+
# and Chrome or Chromium for the browser check and the SVG export. Sources
# cite code by line at the commit in their meta.repository; after moving
# code, update the lines and that revision, or the evidence check fails.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
: "${ARCHIFY:?set ARCHIFY to the archify skill directory (contains bin/archify.mjs)}"
export ARCHIFY_UPDATE_CHECK_DISABLED=1
cd "$ROOT"

only="${1:-}"
stamp="$(date +%Y%m%d-%H%M%S)" # each run keeps its own browser evidence
for src in docs/diagrams/src/*.json; do
  base="$(basename "$src" .json)" # name.type
  name="${base%.*}"
  type="${base##*.}"
  if [ -n "$only" ] && [ "$only" != "$name" ]; then
    continue
  fi
  echo "== $name ($type)"
  node "$ARCHIFY/bin/archify.mjs" finalize "$type" "$src" "docs/diagrams/$name.html" \
    --repo-root . --quality showcase --out-dir "docs/diagrams/.receipts/$name-$stamp" >/dev/null
  rm -f "docs/diagrams/$name.svg" # the exporter will not overwrite
  node "$ARCHIFY/bin/export-svg.mjs" "docs/diagrams/$name.html" "docs/diagrams/$name.svg" auto
done
