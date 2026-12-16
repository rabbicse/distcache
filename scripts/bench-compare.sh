#!/usr/bin/env bash
# Compares server builds against each other, and optionally against Redis,
# on a quiet machine.
#
#   scripts/bench-compare.sh old=master new=HEAD redis
#   scripts/bench-compare.sh before=v1.0.0 after=WORKTREE
#
# Each "label=ref" is built from that git ref (WORKTREE means the files as
# they are now); "redis" adds the redis-server of the image and "redis-io"
# the same with --io-threads 4. The variants
# then take turns, REPS times (default 3), inside one redis:8.4 container:
# the server pinned to CPUs 0-3 and the load tool to CPUs 4-7, so they do
# not compete and slow drift of the machine hits every variant alike. The
# table shows the median of the runs in thousands of operations per second
# and the ratio to the first variant.
#
# Needs Docker, Go (for a local build) and at least 8 CPUs in the Docker VM. Keep the machine
# idle while it runs: a build or a test run on the host changes the numbers.
#
# Environment:
#   REPS          rounds per variant (default 3)
#   SERVER_CPUS   CPUs for the server (default 0-3)
#   CLIENT_CPUS   CPUs for the load tool (default 4-7); on a machine with
#                 hyperthreads, give each side whole cores (see lscpu -e)
#   BENCH_SSH     run on another machine, e.g. "ssh user@host": Docker runs
#                 there, and by default the builds too (see BENCH_BUILD)
#   BENCH_BUILD   where the servers and the load tool are compiled: local
#                 (go on this machine, binaries copied over) or remote (the
#                 source of each ref is copied to a new directory under /tmp
#                 there and built in a golang:1.27 container, with the Go
#                 build cache kept in the Docker volume distcache-gocache).
#                 Default: remote with BENCH_SSH, local without
#   BENCH_GOARCH  that machine's architecture (default: this machine's for
#                 a local build, the remote machine's own for a remote one)
#   BENCH_IMAGE   image with redis-server and taskset (default redis:8.4)
#   AOF           appendfsync policy (always, everysec or no) to run every
#                 variant with the append-only file on; default: off
#   CONNS         run the many-connections loads instead (GET and SET with
#                 that many clients, e.g. 10000), and also report p99
#                 latency in ms and the server's peak memory in MB (for
#                 those rows lower is better)
#   OPS           set to 1 to run PING, INCR and the list commands instead
#   CMDS          set to 1 to run HGET, HGETALL, LRANGE, SPOP, SISMEMBER,
#                 ZRANGE, ZRANK, MGET, MSET, DEL, EXISTS, EXPIRE, XADD and
#                 EVAL instead, at pipeline 1 and 16. The load tool writes
#                 the data a test reads before timing it:
#                   hget, sismember, zrange, zrank, lrange: one hash, set,
#                     sorted set or list of 1000 elements (ZRANGE and LRANGE
#                     return the first 100)
#                   hgetall: one hash of 10 fields
#                   mget (10 keys), exists, expire: 100000 string keys
#                   spop, del: one set member or key per request
#                   mset (10 keys), xadd (one stream), eval (a script that
#                     runs INCR on one of 100000 keys): start empty
#   SIZES         set to 1 to run GET and SET with 1 KB values (100000 keys)
#                 and 16 KB values (10000 keys) instead, at pipeline 1 and
#                 16; GET reads what the SET run before it wrote
#   BENCH_CSV     also write every run to this file, one line each
#                 (cell,test,variant,value, after "# key=value" lines that
#                 record the setup and the machine), for src/cmd/benchreport
# CONNS, OPS, CMDS and SIZES each replace the default loads; set only one.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
IMAGE="${BENCH_IMAGE:-redis:8.4}"
REPS="${REPS:-3}"
SERVER_CPUS="${SERVER_CPUS:-0-3}"
CLIENT_CPUS="${CLIENT_CPUS:-4-7}"
BENCH_SSH="${BENCH_SSH:-}"
if [ -n "$BENCH_SSH" ]; then BUILD="${BENCH_BUILD:-remote}"; else BUILD="${BENCH_BUILD:-local}"; fi
case "$BUILD" in
  local) ARCH="${BENCH_GOARCH:-$(go env GOARCH)}" ;;
  remote)
    [ -n "$BENCH_SSH" ] || { echo "BENCH_BUILD=remote needs BENCH_SSH" >&2; exit 1; }
    ARCH="${BENCH_GOARCH:-}" ;;
  *) echo "BENCH_BUILD must be local or remote, not $BUILD" >&2; exit 1 ;;
esac
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
# A new directory on the remote machine for each run; nothing there is
# deleted (the builds in it belong to root, written by the Go container).
remote=""
[ -n "$BENCH_SSH" ] && remote="/tmp/bench-compare.$(date +%Y%m%d-%H%M%S).$$"

if [ "$#" -lt 2 ]; then
  sed -n '2,61p' "$0" >&2
  exit 1
fi

build() { # source-dir output-dir
  local pkg=./src/cmd/distcache-server
  [ -d "$1/src/cmd" ] || pkg=./cmd/distcache-server # refs from before the src/ layout
  (cd "$1" && CGO_ENABLED=0 GOOS=linux GOARCH="$ARCH" go build -trimpath -o "$2/distcache-server" "$pkg")
  # Older refs reject --web-port as an unknown option; mark the ones that know it (either layout).
  if grep -rqs --include=config.go '"web-port"' "$1"; then touch "$2/web-port"; fi
}

# Remote build: the source goes to $remote/src-NAME and is compiled there in
# golang:1.27 (the machine's own Go may be too old), into $remote/bin-LABEL.
ship_ref() { # git-ref name
  (cd "$ROOT" && git archive "$1") | $BENCH_SSH "mkdir -p $remote/src-$2 && tar -x -C $remote/src-$2"
}
ship_worktree() { # name: the files as they are now, tracked and untracked, minus ignored and deleted ones
  (cd "$ROOT" && git ls-files -z -co --exclude-standard |
    while IFS= read -r -d '' f; do [ -e "$f" ] && printf '%s\0' "$f"; done |
    COPYFILE_DISABLE=1 tar -c --null -T -) |
    $BENCH_SSH "mkdir -p $remote/src-$1 && tar -x -C $remote/src-$1"
}
remote_go_build() { # source-name output-dir package
  local goarch=""
  [ -n "$ARCH" ] && goarch="-e GOARCH=$ARCH"
  $BENCH_SSH "mkdir -p $remote/$2 && docker run --rm -v $remote:/w -v distcache-gocache:/root/.cache -w /w/src-$1 -e CGO_ENABLED=0 $goarch golang:1.27 go build -trimpath -o /w/$2/ $3"
}
remote_build() { # source-name label
  local pkg=./src/cmd/distcache-server
  # refs from before the src/ layout
  $BENCH_SSH "test -d $remote/src-$1/src/cmd" || pkg=./cmd/distcache-server
  remote_go_build "$1" "bin-$2" "$pkg"
  # Older refs reject --web-port as an unknown option; mark the ones that know it (either layout).
  $BENCH_SSH "if grep -rqs --include=config.go '\"web-port\"' $remote/src-$1; then touch $remote/bin-$2/web-port; fi"
}
worktree_shipped=""
remote_worktree() { # ships the worktree once per run
  [ -n "$worktree_shipped" ] && return
  ship_worktree WORKTREE
  worktree_shipped=1
}

labels=()
builds=() # "label=ref (commit)", recorded in BENCH_CSV
for spec in "$@"; do
  if [ "$spec" = redis ] || [ "$spec" = redis-io ]; then
    labels+=("$spec")
    continue
  fi
  label="${spec%%=*}"
  ref="${spec#*=}"
  labels+=("$label")
  if [ "$ref" = WORKTREE ]; then
    builds+=("$label=WORKTREE ($(cd "$ROOT" && git rev-parse --short HEAD 2>/dev/null || echo unknown), uncommitted changes included)")
  else
    builds+=("$label=$ref ($(cd "$ROOT" && git rev-parse --short "$ref" 2>/dev/null || echo unknown))")
  fi
  if [ "$BUILD" = remote ]; then
    if [ "$ref" = WORKTREE ]; then
      remote_worktree
      remote_build WORKTREE "$label"
    else
      ship_ref "$ref" "$label"
      remote_build "$label" "$label"
    fi
    echo "built $label ($ref) on the remote machine" >&2
    continue
  fi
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
if [ "$BUILD" = remote ]; then
  # The load tool comes from the files as they are now, as in a local build.
  remote_worktree
  remote_go_build WORKTREE bench ./src/cmd/distcache-bench
else
  mkdir -p "$WORK/bench"
  (cd "$ROOT" && CGO_ENABLED=0 GOOS=linux GOARCH="$ARCH" go build -trimpath -o "$WORK/bench/distcache-bench" ./src/cmd/distcache-bench)
fi

cat >"$WORK/inner.sh" <<'INNER'
#!/usr/bin/env bash
set -eo pipefail
B=/w/bench/distcache-bench
if [ -n "${HOSTINFO:-}" ]; then
  # Only with BENCH_CSV: the machine the runs happened on, as "# key=value".
  echo "# cpu=$(grep -m1 'model name' /proc/cpuinfo | cut -d: -f2- | sed 's/^ *//')"
  echo "# cpus=$(nproc)"
  echo "# kernel=$(uname -sr)"
  echo "# mem=$(awk '/MemTotal/ {printf "%.1f GiB", $2/1048576}' /proc/meminfo)"
  echo "# redis=$(redis-server --version | sed 's/^Redis server //')"
fi
cell() { # label name bench-args...
  label="$1"; name="$2"; shift 2
  taskset -c "$CLIENT_CPUS" $B -p 6395 -c 1 -n 1 -t flushall -q >/dev/null
  taskset -c "$CLIENT_CPUS" $B -p 6395 "$@" --csv | awk -F, -v l="$label" -v c="$name" -v lat="${CONNS:-}" '{
    printf "%s,%s,%s,%.0f\n", c, $1, l, $2
    if (lat != "") printf "%s,%s p99 ms,%s,%.0f\n", c, $1, l, $5 }'
}
limits=()
[ -n "${CONNS:-}" ] && limits=(--maxclients $((CONNS + 100)))
persist=(--appendonly no)
[ -n "${AOF:-}" ] && persist=(--appendonly yes --appendfsync "$AOF")
for rep in $(seq 1 "$REPS"); do
  for label in "$@"; do
    rm -rf /tmp/s; mkdir -p /tmp/s
    if [ "$label" = redis ] || [ "$label" = redis-io ]; then
      io=(); [ "$label" = redis-io ] && io=(--io-threads 4)
      [ -n "${CONNS:-}" ] && io+=(--tcp-backlog 16384)
      taskset -c "$SERVER_CPUS" redis-server --port 6395 --save "" "${persist[@]}" "${io[@]}" "${limits[@]}" --dir /tmp/s >/tmp/s.log 2>&1 &
    else
      web=(); [ -e "/w/bin-$label/web-port" ] && web=(--web-port 0)
      taskset -c "$SERVER_CPUS" "/w/bin-$label/distcache-server" --port 6395 "${web[@]}" --save "" "${persist[@]}" "${limits[@]}" --dir /tmp/s >/tmp/s.log 2>&1 &
    fi
    pid=$!
    sleep 1.2
    if [ -n "${CONNS:-}" ]; then
      cell "$label" "1 P1 c$CONNS"  -c "$CONNS" -P 1  -n 1000000 -t set,get -r 100000
      cell "$label" "2 P16 c$CONNS" -c "$CONNS" -P 16 -n 3200000 -t set,get -r 100000
      # The table divides by 1000, so kB comes out as MB.
      awk -v l="$label" '/^VmHWM/ {printf "3 peak memory,MB,%s,%d\n", l, $2}' "/proc/$pid/status"
      kill -TERM "$pid"; wait "$pid" 2>/dev/null || true
      continue
    fi
    if [ -n "${OPS:-}" ]; then
      cell "$label" "1 P1 c50"  -c 50 -P 1  -n 600000  -t ping,incr,lpush,rpush,lpop,rpop -r 100000
      cell "$label" "2 P16 c50" -c 50 -P 16 -n 2000000 -t ping,incr,lpush,rpush,lpop,rpop -r 100000
      kill -TERM "$pid"; wait "$pid" 2>/dev/null || true
      continue
    fi
    if [ -n "${CMDS:-}" ]; then
      # Two groups per pipeline depth: the second has the commands that do
      # more work each, so it gets fewer requests.
      light=hget,hgetall,sismember,zrank,exists,expire,del,spop,xadd
      heavy=lrange,zrange,mget,mset,eval
      cell "$label" "1 P1 c50"  -c 50 -P 1  -n 600000  -t "$light" -r 100000
      cell "$label" "1 P1 c50"  -c 50 -P 1  -n 300000  -t "$heavy" -r 100000
      cell "$label" "2 P16 c50" -c 50 -P 16 -n 2000000 -t "$light" -r 100000
      cell "$label" "2 P16 c50" -c 50 -P 16 -n 600000  -t "$heavy" -r 100000
      kill -TERM "$pid"; wait "$pid" 2>/dev/null || true
      continue
    fi
    if [ -n "${SIZES:-}" ]; then
      # GET runs after SET on the same keys; each key is written many times
      # over, so nearly every GET finds a value.
      cell "$label" "1 P1 c50 1KB"   -c 50 -P 1  -n 600000  -d 1024  -t set,get -r 100000
      cell "$label" "2 P16 c50 1KB"  -c 50 -P 16 -n 2000000 -d 1024  -t set,get -r 100000
      cell "$label" "3 P1 c50 16KB"  -c 50 -P 1  -n 300000  -d 16384 -t set,get -r 10000
      cell "$label" "4 P16 c50 16KB" -c 50 -P 16 -n 500000  -d 16384 -t set,get -r 10000
      kill -TERM "$pid"; wait "$pid" 2>/dev/null || true
      continue
    fi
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

run_args=(--rm -e REPS="$REPS" -e SERVER_CPUS="$SERVER_CPUS" -e CLIENT_CPUS="$CLIENT_CPUS" -e AOF="${AOF:-}" -e CONNS="${CONNS:-}" -e OPS="${OPS:-}" -e CMDS="${CMDS:-}" -e SIZES="${SIZES:-}" -e HOSTINFO="${BENCH_CSV:+1}")
[ -n "${CONNS:-}" ] && run_args+=(--ulimit nofile=65536:65536 --sysctl net.core.somaxconn=16384)
if [ -n "$BENCH_SSH" ]; then
  if [ "$BUILD" = remote ]; then
    # The builds are already in $remote; only the runner goes over.
    (cd "$WORK" && COPYFILE_DISABLE=1 tar -c inner.sh) | $BENCH_SSH "mkdir -p $remote && tar -x -C $remote"
  else
    (cd "$WORK" && COPYFILE_DISABLE=1 tar -c bench bin-* inner.sh) | $BENCH_SSH "mkdir -p $remote && tar -x -C $remote"
  fi
  $BENCH_SSH "docker run ${run_args[*]} -v $remote:/w:ro $IMAGE bash /w/inner.sh ${labels[*]}" >"$WORK/raw.csv"
  echo "remote files left in $remote" >&2
else
  docker run "${run_args[@]}" -v "$WORK":/w:ro "$IMAGE" bash /w/inner.sh "${labels[@]}" >"$WORK/raw.csv"
fi

if [ -n "${BENCH_CSV:-}" ]; then
  {
    echo "# tool=bench-compare"
    echo "# date=$(date -u +%Y-%m-%dT%H:%M:%SZ)"
    echo "# command=scripts/bench-compare.sh $*"
    for b in ${builds[@]+"${builds[@]}"}; do echo "# build=$b"; done
    echo "# reps=$REPS"
    echo "# server_cpus=$SERVER_CPUS"
    echo "# client_cpus=$CLIENT_CPUS"
    echo "# image=$IMAGE"
    echo "# aof=${AOF:-off}"
    for v in CONNS OPS CMDS SIZES; do
      [ -z "${!v:-}" ] || echo "# $(echo "$v" | tr 'A-Z' 'a-z')=${!v}"
    done
    awk '/^#/' "$WORK/raw.csv"
    echo "cell,test,variant,value"
    awk '!/^#/' "$WORK/raw.csv"
  } >"$BENCH_CSV"
  echo "wrote every run to $BENCH_CSV" >&2
fi

# One line per cell, test and variant: the median and every run.
awk '!/^#/' "$WORK/raw.csv" | sort -t, -k1,1 -k2,2 -k3,3 -k4,4n | awk -F, '
  function flush() {
    if (n == 0) return
    printf "%s,%s,%s,%d,%s\n", cell, test, label, v[int((n + 1) / 2)], runs
  }
  { key = $1 FS $2 FS $3
    if (key != prev) { flush(); n = 0; runs = ""; prev = key; cell = $1; test = $2; label = $3 }
    v[++n] = $4; runs = runs (runs == "" ? "" : "/") int($4 / 1000) }
  END { flush() }' >"$WORK/median.csv"

first="${labels[0]}"
printf '%-18s %-9s' cell test
for l in "${labels[@]}"; do printf ' | %-26s' "$l"; done
printf '\n'
awk -F, -v first="$first" -v order="${labels[*]}" '
  BEGIN { nl = split(order, L, " ") }
  { key = $1 FS $2; if (!(key in seen)) { seen[key] = 1; keys[++nk] = key }
    med[key, $3] = $4; runs[key, $3] = $5 }
  END {
    for (i = 1; i <= nk; i++) {
      split(keys[i], p, FS)
      printf "%-18s %-9s", substr(p[1], 3), p[2]
      for (j = 1; j <= nl; j++) {
        m = med[keys[i], L[j]]; base = med[keys[i], first]
        printf " | %-26s", sprintf("%5d %.2fx (%s)", m / 1000, (base > 0 ? m / base : 0), runs[keys[i], L[j]])
      }
      printf "\n"
    }
  }' "$WORK/median.csv"
