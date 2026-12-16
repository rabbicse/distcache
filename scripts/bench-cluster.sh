#!/usr/bin/env bash
# Benchmarks multi-node setups of DistCache and Redis in Docker, one
# container per node.
#
#   BENCH_SSH="ssh user@host" BENCH_GOARCH=amd64 scripts/bench-cluster.sh
#
# Three setups (replicas runs each node count in NODES):
#
#   replicas  one master and the rest replicas, for DistCache and for Redis:
#             SET throughput on the master while it feeds the replicas, how
#             long the replicas take to catch up after a burst of writes,
#             and GET throughput with every node serving its own clients.
#   sharded   Redis Cluster with 3 and 5 masters against one DistCache node
#             and one Redis node: whether one multi-core node keeps up with a
#             sharded Redis on the same CPUs. It was written before DistCache
#             had a cluster mode; scripts/race/race.sh cluster compares a
#             DistCache cluster with a Redis cluster.
#   apply     one node as a replica of a fake master: how fast it applies
#             2000000 streamed SETs, for DistCache and for Redis, on
#             APPLY_CPU alone (one hyperthread). Run with SETUPS=apply.
#
# With REPLICA_MODE=null the replicas setup starts only the master and has
# distcache-bench attach NODES-1 null replicas that discard the stream and
# ACK, so the master's fan-out cost shows without real replicas competing
# for CPU. Those rows are labelled replicas-null, so medians never mix with
# the real ones; catch-up and GET all nodes are skipped.
#
# All server containers share SERVER_CPUS and redis-benchmark runs on
# CLIENT_CPUS, so the setups get the same CPU budget and the numbers show
# how they use it, not what separate machines would do. REPLICA_CPUS moves
# the replicas of the replicas setup onto their own CPUs, so the master's
# throughput and the replicas' apply rate stop competing for the same cores. Variants take turns,
# REPS times; the tables show medians. redis-benchmark drives every variant
# because it is the load tool that speaks Redis Cluster.
#
# Needs Docker and Go here, and Docker on the benchmark host. The nodes bind
# 127.0.0.1 on ports 7101-7105 and 7201-7205 of that host.
#
# Environment:
#   REPS          rounds per variant (default 3)
#   SERVER_CPUS   CPUs for all server containers (default 0,1,4,5)
#   CLIENT_CPUS   CPUs for redis-benchmark (default 2,3,6,7)
#   REPLICA_CPUS  CPUs for the replicas of the replicas setup (default:
#                 SERVER_CPUS, so master and replicas share them)
#   BENCH_SSH     run on another machine, e.g. "ssh user@host"
#   BENCH_GOARCH  that machine's architecture (default: this machine's)
#   BENCH_IMAGE   image with redis-server and redis-benchmark (default redis:8.4)
#   SETUPS        "replicas sharded" (default both); "apply" is opt-in
#   NODES         node counts for the replicas setup (default "1 2 3 5")
#   REPLICA_MODE  real (default) or null, see above
#   APPLY_CPU     CPU for the node in the apply setup (default 0)
#   APPLY_ARGS    extra server args for the DistCache node of the apply setup,
#                 e.g. "--replica-apply-workers 4" (default none; Redis gets
#                 none, it would reject DistCache options)
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
ARCH="${BENCH_GOARCH:-$(go env GOARCH)}"
BENCH_SSH="${BENCH_SSH:-}"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

mkdir -p "$WORK/w"
(cd "$ROOT" && CGO_ENABLED=0 GOOS=linux GOARCH="$ARCH" go build -trimpath -o "$WORK/w/distcache-server" ./src/cmd/distcache-server)
(cd "$ROOT" && CGO_ENABLED=0 GOOS=linux GOARCH="$ARCH" go build -trimpath -o "$WORK/w/distcache-bench" ./src/cmd/distcache-bench)
echo "built distcache-server ($(cd "$ROOT" && git rev-parse --short HEAD))" >&2

cat >"$WORK/w/inner.sh" <<'INNER'
#!/usr/bin/env bash
# Runs on the Docker host. Prints CSV: setup,nodes,kind,test,rps,p50_ms,p99_ms
set -euo pipefail
W="$(cd "$(dirname "$0")" && pwd)"
IMAGE="${BENCH_IMAGE:-redis:8.4}"
REPS="${REPS:-3}"
SERVER_CPUS="${SERVER_CPUS:-0,1,4,5}"
CLIENT_CPUS="${CLIENT_CPUS:-2,3,6,7}"
REPLICA_CPUS="${REPLICA_CPUS:-$SERVER_CPUS}"
SETUPS="${SETUPS:-replicas sharded}"
NODES="${NODES:-1 2 3 5}"
REPLICA_MODE="${REPLICA_MODE:-real}"
APPLY_CPU="${APPLY_CPU:-0}"
APPLY_ARGS="${APPLY_ARGS:-}"
P=distcache-bench

cleanup() {
  local ids
  ids="$(docker ps -aq --filter "name=^$P-")"
  [ -z "$ids" ] || docker rm -f $ids >/dev/null 2>&1 || true
}
trap cleanup EXIT
echo "cpus: master/servers $SERVER_CPUS, replicas $REPLICA_CPUS, client $CLIENT_CPUS, apply $APPLY_CPU" >&2
[ -z "$APPLY_ARGS" ] || echo "apply args: $APPLY_ARGS" >&2

cli() { local port="$1"; shift; docker exec "$P-$port" redis-cli -p "$port" "$@"; }
info() { cli "$1" INFO "$2" | tr -d '\r' | awk -F: -v k="$3" '$1 == k { print $2 }'; }

start_node() { # kind port [server args...]
  local kind="$1" port="$2"; shift 2
  local cmd
  if [ "$kind" = distcache ]; then
    cmd=(/w/distcache-server --web-port 0)
  else
    cmd=(redis-server)
  fi
  docker run -d --rm --name "$P-$port" --network host --cpuset-cpus "$SERVER_CPUS" \
    -v "$W":/w:ro --tmpfs /data:exec "$IMAGE" \
    "${cmd[@]}" --port "$port" --bind 127.0.0.1 --save "" --appendonly no --dir /data "$@" >/dev/null
  for _ in $(seq 1 100); do
    [ "$(cli "$port" PING 2>/dev/null)" = PONG ] && return 0
    sleep 0.1
  done
  echo "node $kind:$port did not start" >&2
  docker logs "$P-$port" >&2 || true
  return 1
}

# bench setup nodes kind label redis-benchmark-args...
bench() {
  local setup="$1" nodes="$2" kind="$3" label="$4"; shift 4
  docker run --rm --network host --cpuset-cpus "$CLIENT_CPUS" "$IMAGE" \
    redis-benchmark -h 127.0.0.1 "$@" -q --csv |
    awk -F, -v s="$setup" -v n="$nodes" -v k="$kind" -v l="$label" '
      /^"[A-Z]/ { gsub(/"/, ""); printf "%s,%d,%s,%s %s,%.0f,%s,%s\n", s, n, k, $1, l, $2, $5, $7 }'
}

replicas() { # kind nodes
  local kind="$1" n="$2" port i
  if [ "$REPLICA_MODE" = null ]; then
    replicas_null "$kind" "$n"
    return
  fi
  start_node "$kind" 7101
  for i in $(seq 2 "$n"); do
    SERVER_CPUS="$REPLICA_CPUS" start_node "$kind" $((7100 + i)) --replicaof 127.0.0.1 7101
  done
  for _ in $(seq 1 300); do
    local up=0
    for i in $(seq 2 "$n"); do
      [ "$(info $((7100 + i)) replication master_link_status)" = up ] && up=$((up + 1))
    done
    [ "$up" -eq $((n - 1)) ] && break
    sleep 0.1
  done
  [ "$up" -eq $((n - 1)) ] || { echo "replicas of $kind did not connect" >&2; return 1; }

  bench replicas "$n" "$kind" "P1" -p 7101 -t set -n 400000 -r 100000 -c 50 -P 1 --threads 2
  bench replicas "$n" "$kind" "P16" -p 7101 -t set -n 2000000 -r 100000 -c 50 -P 16 --threads 2
  if [ "$n" -gt 1 ]; then
    # Time from the end of the burst until every replica has applied it,
    # polled from inside the master's container so each check costs one
    # redis-cli call, not a docker exec.
    local rports ms
    rports="$(seq -s ' ' 7102 $((7100 + n)))"
    ms="$(docker exec "$P-7101" sh -c '
      off() { redis-cli -p "$1" INFO replication | tr -d "\r" | sed -n "s/^$2://p"; }
      target=$(off 7101 master_repl_offset); t0=$(date +%s%N)
      while :; do
        caught=1
        for p in '"$rports"'; do [ "$(off "$p" slave_repl_offset)" -ge "$target" ] || caught=0; done
        [ "$caught" = 1 ] && break
        [ $(( ($(date +%s%N) - t0) / 1000000 )) -gt 60000 ] && { echo timeout; exit; }
      done
      echo $(( ($(date +%s%N) - t0) / 1000000 ))')"
    echo "replicas,$n,$kind,catch-up ms,$ms,,"
  fi
  # Reads: every node serves its own 50 clients at once; the rates add up.
  local pids=() out=()
  for i in $(seq 1 "$n"); do
    port=$((7100 + i))
    out+=("$(mktemp)")
    bench replicas "$n" "$kind" "P16" -p "$port" -t get -n 1500000 -r 100000 -c 50 -P 16 --threads 1 >"${out[-1]}" &
    pids+=($!)
  done
  wait "${pids[@]}"
  cat "${out[@]}" | awk -F, '{ sum += $5; if ($7 > p99) p99 = $7 } END {
      printf "%s,%s,%s,GET all nodes P16,%.0f,,%s\n", $1, $2, $3, sum, p99 }'
  rm -f "${out[@]}"
  cleanup
}

# replicas_null kind nodes: the master feeds n-1 null replicas that discard
# the stream; only the SET rows are measured.
replicas_null() {
  local kind="$1" n="$2" online=0 _
  start_node "$kind" 7101
  if [ "$n" -gt 1 ]; then
    docker run -d --rm --name "$P-nullrep" --network host --cpuset-cpus "$CLIENT_CPUS" \
      -v "$W":/w:ro "$IMAGE" \
      /w/distcache-bench -h 127.0.0.1 -p 7101 --null-replica $((n - 1)) >/dev/null
    for _ in $(seq 1 300); do
      online="$(cli 7101 INFO replication | tr -d '\r' | grep -c 'state=online' || true)"
      [ "$online" -eq $((n - 1)) ] && break
      sleep 0.1
    done
    [ "$online" -eq $((n - 1)) ] || {
      echo "null replicas of $kind did not come online ($online of $((n - 1)))" >&2
      docker logs "$P-nullrep" >&2 || true
      cleanup
      return 1
    }
  fi
  bench replicas-null "$n" "$kind" "P1" -p 7101 -t set -n 400000 -r 100000 -c 50 -P 1 --threads 2
  bench replicas-null "$n" "$kind" "P16" -p 7101 -t set -n 2000000 -r 100000 -c 50 -P 16 --threads 2
  cleanup
}

# apply_probe kind: one node as a replica of a fake master, on APPLY_CPU,
# with APPLY_ARGS when it is DistCache.
apply_probe() {
  local kind="$1" out rate extra=()
  if [ "$kind" = distcache ] && [ -n "$APPLY_ARGS" ]; then
    read -r -a extra <<<"$APPLY_ARGS"
  fi
  SERVER_CPUS="$APPLY_CPU" start_node "$kind" 7101 ${extra[@]+"${extra[@]}"}
  out="$(docker run --rm --network host --cpuset-cpus "$CLIENT_CPUS" -v "$W":/w:ro "$IMAGE" \
    /w/distcache-bench -h 127.0.0.1 -p 7101 --replica-apply 2000000 -r 100000 -d 3 \
    --replica-apply-listen 127.0.0.1:7199)" || { cleanup; return 1; }
  rate="$(printf '%s\n' "$out" | tr -d '\r' | awk -F, '$1 == "replica-apply" { print $2 }')"
  [ -n "$rate" ] || { echo "no replica-apply result for $kind" >&2; cleanup; return 1; }
  echo "apply,1,$kind,replica-apply SET,$rate,,"
  cleanup
}

sharded() { # variant nodes
  local variant="$1" n="$2" i ports=() flags=()
  case "$variant" in
    distcache) start_node distcache 7201 ;;
    redis) start_node redis 7201 ;;
    redis-cluster)
      for i in $(seq 1 "$n"); do
        start_node redis $((7200 + i)) --cluster-enabled yes --cluster-config-file /data/nodes.conf
        ports+=("127.0.0.1:$((7200 + i))")
      done
      cli 7201 --cluster create "${ports[@]}" --cluster-replicas 0 --cluster-yes >/dev/null
      for _ in $(seq 1 300); do
        local ok=0
        for i in $(seq 1 "$n"); do
          cli $((7200 + i)) CLUSTER INFO | tr -d '\r' | grep -qx 'cluster_state:ok' && ok=$((ok + 1))
        done
        [ "$ok" -eq "$n" ] && break
        sleep 0.1
      done
      [ "$ok" -eq "$n" ] || { echo "cluster of $n did not form" >&2; return 1; }
      flags=(--cluster)
      ;;
  esac
  bench sharded "$n" "$variant" "P1" -p 7201 "${flags[@]}" -t set,get -n 400000 -r 100000 -c 50 -P 1 --threads 4
  bench sharded "$n" "$variant" "P16" -p 7201 "${flags[@]}" -t set,get -n 3000000 -r 100000 -c 50 -P 16 --threads 4
  bench sharded "$n" "$variant" "P16 c500" -p 7201 "${flags[@]}" -t set,get -n 3000000 -r 100000 -c 500 -P 16 --threads 4
  cleanup
}

cleanup
for rep in $(seq 1 "$REPS"); do
  for setup in $SETUPS; do
    if [ "$setup" = replicas ]; then
      for n in $NODES; do
        for kind in distcache redis; do replicas "$kind" "$n"; done
      done
    elif [ "$setup" = apply ]; then
      for kind in distcache redis; do apply_probe "$kind"; done
    else
      sharded distcache 1
      sharded redis 1
      sharded redis-cluster 3
      sharded redis-cluster 5
    fi
  done
  echo "round $rep done" >&2
done
INNER

env_args="REPS=${REPS:-3} SERVER_CPUS=${SERVER_CPUS:-0,1,4,5} CLIENT_CPUS=${CLIENT_CPUS:-2,3,6,7} REPLICA_CPUS=${REPLICA_CPUS:-${SERVER_CPUS:-0,1,4,5}} BENCH_IMAGE=${BENCH_IMAGE:-redis:8.4} SETUPS='${SETUPS:-replicas sharded}' NODES='${NODES:-1 2 3 5}' REPLICA_MODE=${REPLICA_MODE:-real} APPLY_CPU=${APPLY_CPU:-0} APPLY_ARGS='${APPLY_ARGS:-}'"
rc=0
if [ -n "$BENCH_SSH" ]; then
  remote="/tmp/bench-cluster.$$"
  (cd "$WORK/w" && COPYFILE_DISABLE=1 tar -c .) | $BENCH_SSH "rm -rf $remote && mkdir -p $remote && tar -x -C $remote"
  $BENCH_SSH "env $env_args bash $remote/inner.sh; rc=\$?; rm -rf $remote; exit \$rc" >"$WORK/raw.csv" || rc=$?
else
  eval "env $env_args bash '$WORK/w/inner.sh'" >"$WORK/raw.csv" || rc=$?
fi
[ "$rc" -eq 0 ] || echo "the run failed (exit $rc); results so far:" >&2

# Median of the rounds for each setup, node count, variant and test.
sort -t, -k1,1 -k2,2n -k4,4 -k3,3 -k5,5n "$WORK/raw.csv" | awk -F, '
  function flush() {
    if (n == 0) return
    printf "%-9s %-6s %-14s %-22s %12s   runs %s\n", s, nodes, kind, test, v[int((n + 1) / 2)], runs
  }
  { key = $1 FS $2 FS $3 FS $4
    if (key != prev) { flush(); n = 0; runs = ""; prev = key; s = $1; nodes = $2; kind = $3; test = $4 }
    v[++n] = $5; runs = runs (runs == "" ? "" : "/") $5 }
  END { flush() }'
echo
echo "raw: setup,nodes,kind,test,rps,p50_ms,p99_ms"
cat "$WORK/raw.csv"
exit "$rc"
