#!/usr/bin/env bash
# Runs one fixed job on Redis and then on DistCache, on the same CPUs,
# and prints how long each took to finish it.
#
#   scripts/race/race.sh <scenario> [--requests N] [--clients 50]
#                        [--pipeline 1|16] [--tests set,get]
#   scripts/race/race.sh build <output-path>    (only build the server)
#
# Scenarios:
#   single       one Redis with its defaults (io-threads 1) against one
#                DistCache with its defaults
#   iothreads    one Redis with --io-threads 4 against one DistCache
#   replication  a primary and one replica of each; the time runs from the
#                start of the write burst on the primary until the replica's
#                slave_repl_offset reaches the primary's master_repl_offset
#   cluster      three primaries of each, built with redis-cli --cluster
#                create and driven with redis-benchmark --cluster
#
# The job is redis-benchmark from the redis image, Redis's own load tool:
#   redis-benchmark -t TESTS -n N -c CLIENTS -P PIPELINE -r KEYSPACE
#                   --threads LOAD_THREADS [--cluster]
# Before the timed run each side gets a warm-up run of the same job with a
# tenth of the requests, then FLUSHALL, so both start from an empty keyspace
# with warm caches and connections. The wall time is taken with
# date +%s.%N around the job inside the load container.
#
# Every server runs in its own container of the redis image, --network host,
# bound to 127.0.0.1, persistence off (--save '' --appendonly no, the same
# flags for both), all of them on SERVER_CPUS; the load generator (and the
# redis-cli that polls replication) runs in one container on CLIENT_CPUS.
# DistCache is the binary from this tree (or DISTCACHE_BIN), run inside the
# same redis image so both servers start from the same base.
#
# Where several servers share SERVER_CPUS (replication: 2, cluster: 3) each
# DistCache node gets --threads = ceil(CPUs / servers), as the deployment
# guide says for several servers on one host; Redis needs no such setting.
# DC_SHARED_THREADS overrides it (0: leave DistCache's automatic sizing).
#
# Containers are named distcache-race-*; the script removes only those, at
# start and at exit, and never removes images.
#
# Options (defaults):
#   --requests N    requests per test (P16: 10000000, P1: 1000000)
#   --clients N     redis-benchmark connections (50)
#   --pipeline N    requests in flight per connection (16)
#   --tests LIST    redis-benchmark tests (set,get)
#
# Environment:
#   DISTCACHE_BIN      a linux distcache-server binary to use instead of
#                      building this tree
#   RACE_IMAGE         image with redis-server, redis-cli, redis-benchmark
#                      (default redis, the latest release, pulled again
#                      each run; give a tag such as redis:8.4 to pin one)
#   GOLANG_IMAGE       image that builds the server when Go is not installed
#                      (default golang:1.27)
#   SERVER_CPUS        CPUs for the servers (default 0,1,4,5)
#   CLIENT_CPUS        CPUs for the load generator (default 2,3,6,7); on a
#                      machine with hyperthreads give each side whole cores
#                      (see lscpu -e)
#   LOAD_THREADS       redis-benchmark --threads (default 4)
#   KEYSPACE           redis-benchmark -r (default 100000)
#   WARMUP             warm-up requests per test (default requests / 10)
#   DC_SHARED_THREADS  see above
#   RACE_PORT          first port (default 7600; uses up to +13, and +10000
#                      for the cluster bus)
#   RACE_CSV           results file, appended to (default ./race-results.csv)
#   RACE_RUN, RACE_REP run id and repetition written to the CSV (all.sh)
#   RACE_NO_HEADER     set to skip the header
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$HERE/../.." && pwd)"
IMAGE="${RACE_IMAGE:-redis}"
GOLANG_IMAGE="${GOLANG_IMAGE:-golang:1.27}"
SERVER_CPUS="${SERVER_CPUS:-0,1,4,5}"
CLIENT_CPUS="${CLIENT_CPUS:-2,3,6,7}"
LOAD_THREADS="${LOAD_THREADS:-4}"
KEYSPACE="${KEYSPACE:-100000}"
BASE="${RACE_PORT:-7600}"
RACE_CSV="${RACE_CSV:-$PWD/race-results.csv}"
RACE_RUN="${RACE_RUN:-$(date -u +%Y%m%dT%H%M%SZ)-$$}"
RACE_REP="${RACE_REP:-1}"
P=distcache-race

usage() { awk 'NR > 1 && /^#/ { sub(/^# ?/, ""); print; next } NR > 1 { exit }' "$0" >&2; exit 2; }

# build_distcache OUT builds a static linux distcache-server from this tree,
# with the local Go when there is one and in GOLANG_IMAGE otherwise.
build_distcache() {
  local out="$1" arch dir
  case "$(uname -m)" in
    x86_64 | amd64) arch=amd64 ;;
    aarch64 | arm64) arch=arm64 ;;
    *) echo "unsupported architecture $(uname -m)" >&2; exit 1 ;;
  esac
  dir="$(cd "$(dirname "$out")" && pwd)"
  # A local Go older than go.mod asks for fails here (GOTOOLCHAIN=local keeps
  # it from downloading one), and the build falls back to GOLANG_IMAGE.
  if command -v go >/dev/null 2>&1 &&
    (cd "$ROOT" && GOTOOLCHAIN=local CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath -buildvcs=false \
      -o "$dir/$(basename "$out")" ./src/cmd/distcache-server) 2>/dev/null; then
    :
  else
    docker run --rm --user "$(id -u):$(id -g)" -e HOME=/tmp -e GOCACHE=/tmp/gocache \
      -e CGO_ENABLED=0 -e GOOS=linux -e GOARCH="$arch" \
      -v "$ROOT":/src:ro -v "$dir":/out -w /src "$GOLANG_IMAGE" \
      go build -trimpath -buildvcs=false -o "/out/$(basename "$out")" ./src/cmd/distcache-server
  fi
  echo "built $out ($(cd "$ROOT" && git rev-parse --short HEAD 2>/dev/null || echo unknown))" >&2
}

[ "$#" -ge 1 ] || usage
SCENARIO="$1"
shift
if [ "$SCENARIO" = build ]; then
  [ "$#" -eq 1 ] || usage
  build_distcache "$1"
  exit 0
fi
case "$SCENARIO" in
  single | iothreads | replication | cluster) ;;
  -h | --help) usage ;;
  *) echo "unknown scenario: $SCENARIO" >&2; usage ;;
esac

REQUESTS="" CLIENTS=50 PIPELINE=16 TESTS=set,get
while [ "$#" -gt 0 ]; do
  [ "$#" -ge 2 ] || { echo "$1 needs a value" >&2; usage; }
  case "$1" in
    --requests) REQUESTS="$2" ;;
    --clients) CLIENTS="$2" ;;
    --pipeline) PIPELINE="$2" ;;
    --tests) TESTS="$2" ;;
    *) echo "unknown option: $1" >&2; usage ;;
  esac
  shift 2
done
if [ -z "$REQUESTS" ]; then
  if [ "$PIPELINE" -gt 1 ]; then REQUESTS=10000000; else REQUESTS=1000000; fi
fi
WARMUP="${WARMUP:-$((REQUESTS / 10))}"
[ "$WARMUP" -ge 1000 ] || WARMUP=1000

WORK="$(mktemp -d)"

# cleanup removes the containers this script names (distcache-race-*), and
# nothing else.
cleanup() {
  local id name
  docker ps -a --filter "name=^$P-" --format '{{.ID}} {{.Names}}' 2>/dev/null |
    while read -r id name; do
      case "$name" in "$P"-*) docker rm -f "$id" >/dev/null 2>&1 || true ;; esac
    done
}
trap 'cleanup; rm -rf "$WORK"' EXIT
trap 'exit 130' INT TERM

# ncpus LIST counts the CPUs in a cpuset list such as 0,1,4,5 or 0-3.
ncpus() {
  local n=0 part a b
  local IFS=,
  for part in $1; do
    if [[ "$part" == *-* ]]; then
      a="${part%-*}" b="${part#*-}"
      n=$((n + b - a + 1))
    else
      n=$((n + 1))
    fi
  done
  echo "$n"
}

if [ -n "${DISTCACHE_BIN:-}" ]; then
  cp "$DISTCACHE_BIN" "$WORK/distcache-server"
  chmod +x "$WORK/distcache-server"
else
  build_distcache "$WORK/distcache-server"
fi
# A floating tag (none, or :latest) is pulled every run so it is the current
# release, falling back to the local copy when the pull fails; a pinned tag or
# digest is pulled only when missing.
image_name="${IMAGE##*/}"
if [[ "$IMAGE" != *@* && ("$image_name" != *:* || "$image_name" == *:latest) ]]; then
  docker pull -q "$IMAGE" >/dev/null || docker image inspect "$IMAGE" >/dev/null
else
  docker image inspect "$IMAGE" >/dev/null 2>&1 || docker pull -q "$IMAGE" >/dev/null
fi

# job.sh runs inside the load container: the timed job, then the results as
# metric,value lines.
cat >"$WORK/job.sh" <<'JOB'
#!/usr/bin/env bash
# job.sh MODE PORT [REPLICA_PORT...]; MODE is plain, cluster or replication.
set -euo pipefail
mode="$1" port="$2"
shift 2
flags=()
[ "$mode" = cluster ] && flags=(--cluster)
off() { redis-cli -p "$1" INFO replication | tr -d '\r' | sed -n "s/^$2://p"; }
out="$(mktemp)"
t0="$(date +%s.%N)"
redis-benchmark -h 127.0.0.1 -p "$port" ${flags[@]+"${flags[@]}"} -t "$TESTS" -n "$N" \
  -c "$C" -P "$PIPE" -r "$KEYSPACE" --threads "$THREADS" -q --csv >"$out"
t1="$(date +%s.%N)"
t2="$t1"
if [ "$mode" = replication ]; then
  target="$(off "$port" master_repl_offset)"
  while :; do
    caught=1
    for r in "$@"; do
      o="$(off "$r" slave_repl_offset)" || o=""
      { [ -n "$o" ] && [ "$o" -ge "$target" ]; } || caught=0
    done
    [ "$caught" = 1 ] && break
    if awk -v a="$t1" -v b="$(date +%s.%N)" 'BEGIN { exit !(b - a > 300) }'; then
      echo "replica did not catch up within 300 s" >&2
      exit 1
    fi
  done
  t2="$(date +%s.%N)"
fi
awk -v a="$t0" -v b="$t1" -v c="$t2" -v m="$mode" 'BEGIN {
  printf "wall_s,%.3f\n", c - a
  if (m == "replication") printf "burst_s,%.3f\ncatchup_s,%.3f\n", b - a, c - b }'
awk -F, '/^"[A-Z]/ { gsub(/"/, ""); printf "ops_s:%s,%.0f\n", $1, $2 }' "$out"
rm -f "$out"
JOB

# The load container: redis-benchmark and the polling redis-cli run in it,
# pinned to CLIENT_CPUS.
cleanup
docker run -d --name "$P-load" --network host --cpuset-cpus "$CLIENT_CPUS" \
  -v "$WORK":/w:ro "$IMAGE" sleep infinity >/dev/null
tool() { docker exec "$P-load" "$@"; }
rcli() { local port="$1"; shift; tool redis-cli -p "$port" "$@" | tr -d '\r'; }
info() { rcli "$1" INFO "$2" | awk -F: -v k="$3" '$1 == k { print $2 }'; }

REDIS_CMD=(redis-server)
DC_CMD=(/w/distcache-server --web-port 0)
COMMON=(--bind 127.0.0.1 --save "" --appendonly no --dir /data)
REDIS_EXTRA=()
DC_EXTRA=()
SERVERS=1
case "$SCENARIO" in
  iothreads) REDIS_EXTRA=(--io-threads 4) ;;
  replication) SERVERS=2 ;;
  cluster) SERVERS=3; REDIS_EXTRA=(--cluster-enabled yes); DC_EXTRA=(--cluster-enabled yes) ;;
esac
# Redis 8.12 and later refuse to start a cluster node whose bus has no TLS
# unless told the bus port is reachable by trusted hosts only; every node here
# binds 127.0.0.1. Older versions do not know the setting.
if [ "$SCENARIO" = cluster ] && tool redis-server --version | awk '{
  for (i = 1; i <= NF; i++) if ($i ~ /^v=/) { split(substr($i, 3), v, "."); exit !(v[1] > 8 || (v[1] == 8 && v[2] >= 12)) }
  exit 1 }'; then
  REDIS_EXTRA+=(--cluster-bus-port-protected-mode no)
fi
if [ "$SERVERS" -gt 1 ]; then
  cpus="$(ncpus "$SERVER_CPUS")"
  shared="${DC_SHARED_THREADS:-$(((cpus + SERVERS - 1) / SERVERS))}"
  [ "$shared" = 0 ] || DC_EXTRA+=(--threads "$shared")
fi

# start_node KIND PORT [ARGS...] starts one server and waits for PONG.
start_node() {
  local kind="$1" port="$2" cmd _
  shift 2
  if [ "$kind" = distcache ]; then
    cmd=("${DC_CMD[@]}" "${COMMON[@]}" ${DC_EXTRA[@]+"${DC_EXTRA[@]}"})
  else
    cmd=("${REDIS_CMD[@]}" "${COMMON[@]}" ${REDIS_EXTRA[@]+"${REDIS_EXTRA[@]}"})
  fi
  docker run -d --name "$P-$kind-$port" --network host --cpuset-cpus "$SERVER_CPUS" \
    -v "$WORK":/w:ro --tmpfs /data:exec "$IMAGE" "${cmd[@]}" --port "$port" "$@" >/dev/null
  for _ in $(seq 1 100); do
    [ "$(rcli "$port" PING 2>/dev/null)" = PONG ] && return 0
    sleep 0.1
  done
  echo "$kind on port $port did not start" >&2
  docker logs "$P-$kind-$port" >&2 || true
  return 1
}

# wait_synced PRIMARY REPLICA waits until the replica's link is up and it
# has applied everything the primary has.
wait_synced() {
  local primary="$1" replica="$2" _ want got
  for _ in $(seq 1 600); do
    if [ "$(info "$replica" replication master_link_status)" = up ]; then
      want="$(info "$primary" replication master_repl_offset)" || want=""
      got="$(info "$replica" replication slave_repl_offset)" || got=""
      [ -n "$got" ] && [ -n "$want" ] && [ "$got" -ge "$want" ] && return 0
    fi
    sleep 0.1
  done
  echo "replica on $replica did not sync with $primary" >&2
  return 1
}

# start_side KIND starts the scenario's servers and sets JOB (job.sh args)
# and FLUSH (ports to FLUSHALL after the warm-up).
start_side() {
  local kind="$1" i ok _ nodes=()
  case "$SCENARIO" in
    single | iothreads)
      start_node "$kind" "$BASE"
      JOB=(plain "$BASE") FLUSH=("$BASE")
      ;;
    replication)
      start_node "$kind" "$BASE"
      start_node "$kind" $((BASE + 1)) --replicaof 127.0.0.1 "$BASE"
      wait_synced "$BASE" $((BASE + 1))
      JOB=(replication "$BASE" $((BASE + 1))) FLUSH=("$BASE")
      ;;
    cluster)
      FLUSH=()
      for i in 11 12 13; do
        start_node "$kind" $((BASE + i))
        nodes+=("127.0.0.1:$((BASE + i))")
        FLUSH+=($((BASE + i)))
      done
      tool redis-cli --cluster create "${nodes[@]}" --cluster-replicas 0 --cluster-yes >/dev/null
      for _ in $(seq 1 300); do
        ok=0
        for i in "${FLUSH[@]}"; do
          rcli "$i" CLUSTER INFO | grep -qx 'cluster_state:ok' && ok=$((ok + 1))
        done
        [ "$ok" -eq 3 ] && break
        sleep 0.1
      done
      [ "$ok" -eq 3 ] || { echo "the $kind cluster did not form" >&2; return 1; }
      JOB=(cluster $((BASE + 11)))
      ;;
  esac
}

# run_job REQUESTS runs job.sh with the scenario's arguments.
run_job() {
  docker exec -e TESTS="$TESTS" -e N="$1" -e C="$CLIENTS" -e PIPE="$PIPELINE" \
    -e KEYSPACE="$KEYSPACE" -e THREADS="$LOAD_THREADS" "$P-load" bash /w/job.sh "${JOB[@]}"
}

# fmt_int N prints N with thousands separators.
fmt_int() { awk -v n="$1" 'BEGIN { s = sprintf("%d", n); o = ""
  while (length(s) > 3) { o = "," substr(s, length(s) - 2) o; s = substr(s, 1, length(s) - 3) }
  print s o }'; }

REDIS_VERSION="$(tool redis-server --version | sed 's/^Redis server //')"
DC_VERSION="$(tool /w/distcache-server --version | sed 's/^DistCache server //')"
BENCH_FLAGS="-t $TESTS -n $REQUESTS -c $CLIENTS -P $PIPELINE -r $KEYSPACE --threads $LOAD_THREADS"
[ "$SCENARIO" = cluster ] && BENCH_FLAGS="--cluster $BENCH_FLAGS"

if [ -z "${RACE_NO_HEADER:-}" ]; then
  if command -v lscpu >/dev/null 2>&1; then
    cpu_model="$(lscpu | sed -n 's/^Model name: *//p' | head -n 1)"
    topo="$(lscpu | awk -F: '/^Socket\(s\)/ { gsub(/ /, "", $2); s = $2 }
      /^Core\(s\) per socket/ { gsub(/ /, "", $2); c = $2 }
      /^Thread\(s\) per core/ { gsub(/ /, "", $2); t = $2 }
      END { printf "%s socket x %s cores x %s threads", s, c, t }')"
  else
    cpu_model="$(grep -m1 'model name' /proc/cpuinfo | cut -d: -f2- | sed 's/^ *//')"
    topo="unknown topology"
  fi
  case "$SCENARIO" in
    single) title="one node, defaults" ;;
    iothreads) title="one node, Redis --io-threads 4" ;;
    replication) title="primary + 1 replica, write burst until the replica has it all" ;;
    cluster) title="cluster of 3 primaries" ;;
  esac
  echo "=== race: $SCENARIO ($title) ==="
  echo "cpu         $cpu_model"
  echo "cores       $(nproc) CPUs ($topo)"
  echo "pinning     servers --cpuset-cpus $SERVER_CPUS (shared by all nodes), load --cpuset-cpus $CLIENT_CPUS"
  echo "redis       $REDIS_VERSION (image $IMAGE)"
  echo "distcache   $DC_VERSION"
  echo "redis cmd   ${REDIS_CMD[*]} ${COMMON[*]} ${REDIS_EXTRA[*]:-}" | sed "s/--save  /--save '' /"
  echo "dc cmd      ${DC_CMD[*]} ${COMMON[*]} ${DC_EXTRA[*]:-}" | sed "s/--save  /--save '' /"
  [ "$SCENARIO" = replication ] && echo "replica     the same, plus --replicaof 127.0.0.1 $BASE"
  echo "job         redis-benchmark $BENCH_FLAGS"
  echo "warm-up     the same job with -n $WARMUP, then FLUSHALL"
  echo
fi

if [ ! -s "$RACE_CSV" ]; then
  echo "date,run,rep,scenario,server,requests,clients,pipeline,tests,metric,value" >"$RACE_CSV"
fi

# cleanup_servers removes the server containers and keeps the load one.
cleanup_servers() {
  local id name
  docker ps -a --filter "name=^$P-" --format '{{.ID}} {{.Names}}' |
    while read -r id name; do
      case "$name" in "$P-load") ;; "$P"-*) docker rm -f "$id" >/dev/null 2>&1 || true ;; esac
    done
}

for kind in redis distcache; do
  cleanup_servers
  start_side "$kind"
  run_job "$WARMUP" >/dev/null
  for port in "${FLUSH[@]}"; do rcli "$port" FLUSHALL >/dev/null; done
  [ "$SCENARIO" = replication ] && wait_synced "$BASE" $((BASE + 1))
  printf '%-10s running...\r' "$kind"
  run_job "$REQUESTS" >"$WORK/out-$kind"
  cleanup_servers
  now="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
  while IFS=, read -r metric value; do
    echo "$now,$RACE_RUN,$RACE_REP,$SCENARIO,$kind,$REQUESTS,$CLIENTS,$PIPELINE,${TESTS//,/+},$metric,$value"
  done <"$WORK/out-$kind" >>"$RACE_CSV"
  line="$(printf '%-10s %8.2fs' "$kind" "$(awk -F, '$1 == "wall_s" { print $2 }' "$WORK/out-$kind")")"
  while IFS=, read -r metric value; do
    case "$metric" in
      ops_s:*) line="$line   ${metric#ops_s:} $(fmt_int "$value") ops/s" ;;
      burst_s) line="$line   burst ${value}s" ;;
      catchup_s) line="$line   replica catch-up ${value}s" ;;
    esac
  done <"$WORK/out-$kind"
  printf '%s\n' "$line"
done

echo
awk -F, '$1 == "wall_s" { w[FILENAME ~ /redis$/ ? "r" : "d"] = $2 } END {
  printf "redis %.1fs  distcache %.1fs  (%.2fx)\n", w["r"], w["d"], (w["d"] > 0 ? w["r"] / w["d"] : 0) }' \
  "$WORK/out-redis" "$WORK/out-distcache"
