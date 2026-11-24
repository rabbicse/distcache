#!/usr/bin/env bash
# Compares server builds against each other, and optionally against Redis,
# on a quiet machine.
#
#   scripts/bench-compare.sh old=master new=HEAD redis
#   scripts/bench-compare.sh before=v1.0.0 after=WORKTREE
#
# Each "label=ref" is built from that git ref (WORKTREE means the files as
# they are now); "redis" adds the redis-server of the image. The variants
# then take turns, REPS times (default 3), inside one redis:8.4 container:
# the server pinned to CPUs 0-3 and the load tool to CPUs 4-7, so they do
# not compete and slow drift of the machine hits every variant alike. The
# table shows the median of the runs in thousands of operations per second
# and the ratio to the first variant.
#
# Needs Docker, Go and at least 8 CPUs in the Docker VM. Keep the machine
# idle while it runs: a build or a test run on the host changes the numbers.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
IMAGE="${BENCH_IMAGE:-redis:8.4}"
REPS="${REPS:-3}"
ARCH="$(go env GOARCH)"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

if [ "$#" -lt 2 ]; then
  sed -n '2,18p' "$0" >&2
  exit 1
fi

build() { # source-dir output-dir
  (cd "$1" && CGO_ENABLED=0 GOOS=linux GOARCH="$ARCH" go build -trimpath -o "$2/distcache-server" ./cmd/distcache-server)
}

labels=()
for spec in "$@"; do
  if [ "$spec" = redis ]; then
    labels+=(redis)
    continue
  fi
  label="${spec%%=*}"
  ref="${spec#*=}"
  labels+=("$label")
  mkdir -p "$WORK/bin-$label"
  if [ "$ref" = WORKTREE ]; then
    build "$ROOT" "$WORK/bin-$label"
  else
    mkdir -p "$WORK/src-$label"
    (cd "$ROOT" && git archive "$ref" | tar -x -C "$WORK/src-$label")
    build "$WORK/src-$label" "$WORK/bin-$label"
  fi
  echo "built $label ($ref)" >&2
done
mkdir -p "$WORK/bench"
(cd "$ROOT" && CGO_ENABLED=0 GOOS=linux GOARCH="$ARCH" go build -trimpath -o "$WORK/bench/distcache-bench" ./cmd/distcache-bench)

cat >"$WORK/inner.sh" <<'INNER'
#!/usr/bin/env bash
set -eo pipefail
B=/w/bench/distcache-bench
cell() { # label name bench-args...
  label="$1"; name="$2"; shift 2
  taskset -c 4-7 $B -p 6395 -c 1 -n 1 -t flushall -q >/dev/null
  taskset -c 4-7 $B -p 6395 "$@" --csv | awk -F, -v l="$label" -v c="$name" '{printf "%s,%s,%s,%.0f\n", c, $1, l, $2}'
}
for rep in $(seq 1 "$REPS"); do
  for label in "$@"; do
    rm -rf /tmp/s; mkdir -p /tmp/s
    if [ "$label" = redis ]; then
      taskset -c 0-3 redis-server --port 6395 --save "" --appendonly no --dir /tmp/s >/tmp/s.log 2>&1 &
    else
      taskset -c 0-3 "/w/bin-$label/distcache-server" --port 6395 --save "" --appendonly no --dir /tmp/s >/tmp/s.log 2>&1 &
    fi
    pid=$!
    sleep 1.2
    cell "$label" "1 P1 c50"          -c 50  -P 1  -n 600000  -t set,get -r 100000
    cell "$label" "2 P16 c50"         -c 50  -P 16 -n 3000000 -t set,get -r 100000
    cell "$label" "3 P16 c500"        -c 500 -P 16 -n 3000000 -t set,get -r 100000
    cell "$label" "4 P16 c50 spread"  -c 50  -P 16 -n 2000000 -t sadd,hset,zadd -r 100000 -spread
    cell "$label" "5 P16 c50 one key" -c 50  -P 16 -n 2000000 -t sadd,zadd -r 100000
    cell "$label" "6 P1 c50 one key"  -c 50  -P 1  -n 400000  -t zadd -r 100000
    kill -TERM "$pid"; wait "$pid" 2>/dev/null || true
  done
done
INNER

docker run --rm -e REPS="$REPS" -v "$WORK":/w:ro "$IMAGE" bash /w/inner.sh "${labels[@]}" >"$WORK/raw.csv"

# One line per cell, test and variant: the median and every run.
sort -t, -k1,1 -k2,2 -k3,3 -k4,4n "$WORK/raw.csv" | awk -F, '
  function flush() {
    if (n == 0) return
    printf "%s,%s,%s,%d,%s\n", cell, test, label, v[int((n + 1) / 2)], runs
  }
  { key = $1 FS $2 FS $3
    if (key != prev) { flush(); n = 0; runs = ""; prev = key; cell = $1; test = $2; label = $3 }
    v[++n] = $4; runs = runs (runs == "" ? "" : "/") int($4 / 1000) }
  END { flush() }' >"$WORK/median.csv"

first="${labels[0]}"
printf '%-18s %-5s' cell test
for l in "${labels[@]}"; do printf ' | %-26s' "$l"; done
printf '\n'
awk -F, -v first="$first" -v order="${labels[*]}" '
  BEGIN { nl = split(order, L, " ") }
  { key = $1 FS $2; if (!(key in seen)) { seen[key] = 1; keys[++nk] = key }
    med[key, $3] = $4; runs[key, $3] = $5 }
  END {
    for (i = 1; i <= nk; i++) {
      split(keys[i], p, FS)
      printf "%-18s %-5s", substr(p[1], 3), p[2]
      for (j = 1; j <= nl; j++) {
        m = med[keys[i], L[j]]; base = med[keys[i], first]
        printf " | %-26s", sprintf("%5d %.2fx (%s)", m / 1000, (base > 0 ? m / base : 0), runs[keys[i], L[j]])
      }
      printf "\n"
    }
  }' "$WORK/median.csv"
