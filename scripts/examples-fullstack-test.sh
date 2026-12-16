#!/usr/bin/env bash
# examples-fullstack-test.sh
#
# Brings up examples/fullstack with docker compose (project distcache-fullstack,
# a random DISTCACHE_PASSWORD, DistCache on 127.0.0.1:${DISTCACHE_PORT:-7395},
# the apps on 127.0.0.1:8081 and :8082), then runs e2e/e2e.mjs against both apps
# and the Go tests of backend-go and go-htmx against that DistCache. Needs
# Docker with the compose plugin, curl and bash on Linux.
#
#   KEEP=1   leave the stack running (default: docker compose down -v at the end)
#   OUT=dir  logs (default a new temporary directory)
#
# Exits non-zero if any step fails, after printing that step's log.
set -u
ROOT=$(cd "$(dirname "$0")/.." && pwd)
OUT=${OUT:-$(mktemp -d "${TMPDIR:-/tmp}/distcache-fullstack.XXXXXX")}
mkdir -p "$OUT"
ENVF=$OUT/password.env
(umask 077; echo "DISTCACHE_PASSWORD=$(head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n')" > "$ENVF")
set -a; . "$ENVF"; set +a
export DISTCACHE_PORT=${DISTCACHE_PORT:-7395}
cd "$ROOT/examples/fullstack"
compose() { docker compose -p distcache-fullstack "$@"; }
if [ -z "${KEEP:-}" ]; then trap 'compose down -v >/dev/null 2>&1' EXIT; fi

failed=0
res() {
  printf '%-16s %s\n' "$1" "$2" | tee -a "$OUT/summary.txt"
  if [ "$2" != PASS ]; then failed=1; echo "== $1 log"; tail -n 40 "$OUT/$1.log"; fi
}
: > "$OUT/summary.txt"

if compose up -d --build --wait >"$OUT/compose-up.log" 2>&1; then
  res compose-up PASS
else
  compose logs >>"$OUT/compose-up.log" 2>&1; res compose-up FAIL; exit 1
fi

for app in "json http://localhost:8081" "htmx http://localhost:8082"; do
  set -- $app
  if docker run --rm --name "distcache-ex-fs-e2e-$1" --network host -v "$ROOT/examples/fullstack":/fs:ro -w /fs \
      node:22 node e2e/e2e.mjs "$1" "$2" >"$OUT/e2e-$1.log" 2>&1; then res "e2e-$1" PASS; else res "e2e-$1" FAIL; fi
done
if curl -fsS http://localhost:8081/ >"$OUT/react-served.log" 2>&1 && grep -q '<div id="root">' "$OUT/react-served.log"; then
  res react-served PASS
else
  res react-served FAIL
fi

for mod in backend-go go-htmx; do
  if docker run --rm --name "distcache-ex-fs-test-$mod" --network host --env-file "$ENVF" \
      -e DISTCACHE_ADDR="localhost:$DISTCACHE_PORT" -e GOFLAGS=-buildvcs=false \
      -v distcache-ex-gomod:/go/pkg/mod -v distcache-ex-gobuild:/root/.cache/go-build \
      -v "$ROOT/examples/fullstack/$mod":/m:ro -w /m golang:1.27 go test -count=1 ./... >"$OUT/test-$mod.log" 2>&1
  then res "test-$mod" PASS; else res "test-$mod" FAIL; fi
done
echo "== summary (logs in $OUT)"; cat "$OUT/summary.txt"
exit $failed
