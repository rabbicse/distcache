#!/usr/bin/env bash
# Runs the k6 load tests of the HTTP-facing parts of DistCache, on Linux with
# Docker, against DistCache or (for a side-by-side) a real Redis:
#
#   json     examples/fullstack backend-go, the JSON API of the React app
#   htmx     examples/fullstack go-htmx, the same app as HTML + htmx
#   gateway  distcache-gateway's key-value API over HTTPS (HTTP/2)
#
#   scripts/k6-showcase.sh                                  # DistCache, all three targets
#   BACKENDS="distcache redis" scripts/k6-showcase.sh       # the same load on each, one after the other
#   BACKENDS=redis TARGETS=json VUS=200 STEADY=5m scripts/k6-showcase.sh
#
# Scripts: examples/fullstack/k6/leaderboard.js and examples/gateway/k6/gateway.js
# (their headers list every knob). k6 runs from the grafana/k6 image, on the
# same Docker network as the apps, with --summary-export; results go to OUT:
#
#   OUT/env.txt                         hosts, images, versions and settings (no secrets)
#   OUT/<backend>/<target>.summary.json k6 --summary-export
#   OUT/<backend>/<target>.log          k6 console output (checks, thresholds, the summary)
#   OUT/<backend>/<target>.html         k6 web dashboard report (DASHBOARD=1)
#   OUT/<backend>/<target>.stats.csv    docker stats of the backend and the app, every 5 s
#   OUT/summary.md                      one table over every run (needs python3)
#
# While a run is going, the k6 web dashboard is live on
# http://127.0.0.1:$DASHBOARD_PORT and the apps on their ports below, so a
# browser can watch the leaderboard and the chat move.
#
# Setup, all on the user-defined network distcache-k6-net:
#
#   distcache-k6-db       DistCache (SERVER_IMAGE) or Redis (REDIS_IMAGE), with a
#                         random password, no snapshots and no AOF (both alike)
#   distcache-k6-json     backend-go           (TARGETS has json)
#   distcache-k6-htmx     go-htmx              (TARGETS has htmx)
#   distcache-k6-gateway  distcache-gateway, --dev-self-signed, a throwaway token
#                         with its own rate limit (TARGETS has gateway)
#   distcache-k6-runner   k6, one run at a time
#
# Why not `docker compose up` with examples/fullstack/docker-compose.yml: it
# publishes fixed ports (7390, 8081, 8082), names containers itself, creates a
# volume, and its distcache service cannot be swapped for Redis without
# overriding its build. So this script builds the same images from the same
# Dockerfiles and build contexts as that compose file, and runs them with
# `docker run` under explicit names, with the same hardening (uid 65532,
# read-only root, no capabilities, no privilege escalation, /tmp and /data on
# tmpfs).
#
# Rate limits. The apps limit score submits and chat lines per session and
# per client IP, and logins per client IP (examples/fullstack/README.md). k6
# sends everything from one address, so with SPOOF_IP=1 (the default) the
# apps start with TRUST_PROXY=1, as behind a reverse proxy, and each k6 VU
# sends X-Forwarded-For with an address of its own: every simulated player is
# then limited exactly as a real one, and the limits stay at the apps'
# defaults. Each player paces its writes under the per-session limit, so a 429
# fails the run's rate_limited threshold. SPOOF_IP=0 starts the apps without
# TRUST_PROXY: all VUs share one IP, most writes get 429, which k6 counts and
# reports apart. The gateway's token is written with rate and burst 1000000
# (a token file setting; the gateway's default for other tokens stays 20/s).
#
# Only the containers above and the network distcache-k6-net are created, and
# only those are removed (docker rm -f by name) between backends and on exit;
# the script refuses to start if any of them exists already. Images are built,
# pulled and tagged, never removed.
#
# Environment:
#   BACKENDS       "distcache", "redis" or "distcache redis" (default distcache)
#   TARGETS        any of "json htmx gateway" (default all three)
#   VUS            player VUs for json/htmx (default 50)
#   VIEWERS        read-only VUs for json/htmx (default 0)
#   GATEWAY_VUS    VUs for the gateway (default 32)
#   RAMP_UP, STEADY, RAMP_DOWN   stage lengths (default 30s, 2m, 20s)
#   SPOOF_IP       1 (default) or 0, see above
#   P95_MS         p95 threshold for json/htmx in ms (default 250)
#   GATEWAY_P95_MS p95 threshold for the gateway in ms (default 100)
#   Any other knob of the two k6 scripts (THINK_MIN_MS, WRITE_GAP_MS, GET_PCT,
#   VALUE_SIZE, KEYS, ...) is passed through when set.
#   PUBLISH_ADDR   host address for the published ports (default 127.0.0.1)
#   DB_PORT        DistCache/Redis on the host (default 18390)
#   JSON_PORT      backend-go + React (default 18081)
#   HTMX_PORT      go-htmx (default 18082)
#   GATEWAY_PORT   gateway, TCP (default 18443)
#   DASHBOARD      1 (default) for the k6 web dashboard and its HTML report, 0 for neither
#   DASHBOARD_PORT live k6 dashboard (default 18665)
#   STATS          1 (default) to sample docker stats during each run
#   DB_CPUS        --cpus for the backend container (default: no limit)
#   DISTCACHE_ARGS extra distcache-server flags, e.g. "--net-mode epoll"
#   REDIS_ARGS     extra redis-server flags, e.g. "--io-threads 4"
#   GATEWAY_LOG_LEVEL  (default warn: info logs one line per request)
#   OUT            results directory (default bench/results/k6-showcase-<time>)
#   BUILD          1 to build the images (default), 0 to use existing tags
#   SERVER_IMAGE, JSON_IMAGE, HTMX_IMAGE, GATEWAY_IMAGE  image tags (default
#                  distcache:k6, distcache-fullstack-backend-go:k6,
#                  distcache-fullstack-go-htmx:k6, distcache-gateway:k6)
#   REDIS_IMAGE    (default redis:8.4.8)
#   K6_IMAGE       (default grafana/k6:latest; the version used goes to env.txt)
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
BACKENDS="${BACKENDS:-distcache}"
TARGETS="${TARGETS:-json htmx gateway}"
SPOOF_IP="${SPOOF_IP:-1}"
PUBLISH_ADDR="${PUBLISH_ADDR:-127.0.0.1}"
DB_PORT="${DB_PORT:-18390}"
JSON_PORT="${JSON_PORT:-18081}"
HTMX_PORT="${HTMX_PORT:-18082}"
GATEWAY_PORT="${GATEWAY_PORT:-18443}"
DASHBOARD="${DASHBOARD:-1}"
DASHBOARD_PORT="${DASHBOARD_PORT:-18665}"
STATS="${STATS:-1}"
DB_CPUS="${DB_CPUS:-}"
DISTCACHE_ARGS="${DISTCACHE_ARGS:-}"
REDIS_ARGS="${REDIS_ARGS:-}"
GATEWAY_LOG_LEVEL="${GATEWAY_LOG_LEVEL:-warn}"
OUT="${OUT:-$ROOT/bench/results/k6-showcase-$(date +%Y%m%d-%H%M%S)}"
BUILD="${BUILD:-1}"
SERVER_IMAGE="${SERVER_IMAGE:-distcache:k6}"
JSON_IMAGE="${JSON_IMAGE:-distcache-fullstack-backend-go:k6}"
HTMX_IMAGE="${HTMX_IMAGE:-distcache-fullstack-go-htmx:k6}"
GATEWAY_IMAGE="${GATEWAY_IMAGE:-distcache-gateway:k6}"
REDIS_IMAGE="${REDIS_IMAGE:-redis:8.4.8}"
K6_IMAGE="${K6_IMAGE:-grafana/k6:latest}"

NET=distcache-k6-net
DB=distcache-k6-db
JSON=distcache-k6-json
HTMX=distcache-k6-htmx
GATEWAY=distcache-k6-gateway
RUNNER=distcache-k6-runner
ALL_CONTAINERS=("$DB" "$JSON" "$HTMX" "$GATEWAY" "$RUNNER")

# The same hardening as examples/fullstack/docker-compose.yml.
HARDEN=(--cap-drop ALL --security-opt no-new-privileges:true)

say() { printf '== %s\n' "$*" >&2; }
die() { printf 'k6-showcase: %s\n' "$*" >&2; exit 1; }

has() { # has WORD LIST: is WORD one of the words of LIST?
	case " $2 " in *" $1 "*) return 0 ;; esac
	return 1
}

for b in $BACKENDS; do
	case "$b" in distcache | redis) ;; *) die "BACKENDS: unknown backend $b (distcache or redis)" ;; esac
done
for t in $TARGETS; do
	case "$t" in json | htmx | gateway) ;; *) die "TARGETS: unknown target $t (json, htmx or gateway)" ;; esac
done
[ -n "${BACKENDS// /}" ] || die "BACKENDS is empty"
[ -n "${TARGETS// /}" ] || die "TARGETS is empty"
case "$SPOOF_IP" in 0 | 1) ;; *) die "SPOOF_IP must be 0 or 1" ;; esac
command -v docker >/dev/null || die "docker not found"

created_containers=()
created_network=""
stats_pid=""
WORK=""

remove_containers() {
	local c
	for c in "${created_containers[@]}"; do
		docker rm -f "$c" >/dev/null 2>&1 || true
	done
	created_containers=()
}

stop_stats() {
	if [ -n "$stats_pid" ]; then
		kill "$stats_pid" 2>/dev/null || true
		wait "$stats_pid" 2>/dev/null || true
		stats_pid=""
	fi
}

cleanup() {
	stop_stats
	remove_containers
	if [ -n "$created_network" ]; then
		docker network rm "$created_network" >/dev/null 2>&1 || true
	fi
	if [ -n "$WORK" ]; then
		rm -f "$WORK/tokens.json" "$WORK/redis.conf"
		rmdir "$WORK" 2>/dev/null || true
	fi
}
trap cleanup EXIT
trap 'exit 130' INT TERM

# Refuse to touch anything that was not created here.
for c in "${ALL_CONTAINERS[@]}"; do
	if docker container inspect "$c" >/dev/null 2>&1; then
		die "container $c already exists; remove it first (this script only removes what it created)"
	fi
done
if docker network inspect "$NET" >/dev/null 2>&1; then
	die "network $NET already exists; remove it first (this script only removes what it created)"
fi

# ---- images -----------------------------------------------------------------

if [ "$BUILD" = 1 ]; then
	if has distcache "$BACKENDS"; then
		say "building $SERVER_IMAGE"
		docker build -q -f "$ROOT/deploy/docker/Dockerfile" -t "$SERVER_IMAGE" "$ROOT" >/dev/null
	fi
	# Same Dockerfiles and build context as examples/fullstack/docker-compose.yml.
	if has json "$TARGETS"; then
		say "building $JSON_IMAGE"
		docker build -q -f "$ROOT/examples/fullstack/backend-go/Dockerfile" -t "$JSON_IMAGE" "$ROOT/examples/fullstack" >/dev/null
	fi
	if has htmx "$TARGETS"; then
		say "building $HTMX_IMAGE"
		docker build -q -f "$ROOT/examples/fullstack/go-htmx/Dockerfile" -t "$HTMX_IMAGE" "$ROOT/examples/fullstack" >/dev/null
	fi
	if has gateway "$TARGETS"; then
		say "building $GATEWAY_IMAGE"
		docker build -q -f "$ROOT/deploy/docker/gateway/Dockerfile" --target gateway -t "$GATEWAY_IMAGE" "$ROOT" >/dev/null
	fi
fi
pull_missing() {
	docker image inspect "$1" >/dev/null 2>&1 || docker pull -q "$1" >/dev/null
}
pull_missing "$K6_IMAGE"
if has redis "$BACKENDS"; then
	pull_missing "$REDIS_IMAGE"
fi

# ---- throwaway secrets --------------------------------------------------------

mkdir -p "$OUT"
WORK="$(mktemp -d)"
chmod 755 "$WORK" # the containers run as other users and read these files

PASSWORD="$(head -c 24 /dev/urandom | base64 | tr -d '/+=\n')"
TOKEN="dcg_$(head -c 32 /dev/urandom | base64 | tr -d '/+=\n')"
HASH="$(printf '%s' "$TOKEN" | sha256sum | cut -d' ' -f1)"
# A load-test token: its own prefix, and a rate limit high enough that the
# test measures the gateway rather than the limiter.
cat >"$WORK/tokens.json" <<EOF
{"tokens":[{"name":"k6","sha256":"$HASH","key_prefix":"k6:","ops":["read","write"],"rate":1000000,"burst":1000000}]}
EOF
chmod 644 "$WORK/tokens.json"
# Redis reads its password from a config file, so it stays off the command line.
cat >"$WORK/redis.conf" <<EOF
requirepass $PASSWORD
save ""
appendonly no
dir /data
EOF
chmod 644 "$WORK/redis.conf"

# ---- environment record -------------------------------------------------------

image_id() { docker image inspect -f '{{.Id}}' "$1" 2>/dev/null || echo "?"; }
{
	echo "date: $(date -u +%Y-%m-%dT%H:%M:%SZ)"
	echo "host: $(uname -srm), $(nproc 2>/dev/null || echo '?') CPUs"
	if [ -r /proc/cpuinfo ]; then
		echo "cpu: $(grep -m1 'model name' /proc/cpuinfo | cut -d: -f2- | sed 's/^ *//')"
	fi
	echo "docker: $(docker version -f '{{.Server.Version}}' 2>/dev/null || echo '?')"
	echo "k6: $(docker run --rm --name "$RUNNER" "$K6_IMAGE" version 2>/dev/null | head -n1) ($K6_IMAGE $(image_id "$K6_IMAGE"))"
	has distcache "$BACKENDS" && echo "distcache image: $SERVER_IMAGE $(image_id "$SERVER_IMAGE")"
	has redis "$BACKENDS" && echo "redis image: $REDIS_IMAGE $(image_id "$REDIS_IMAGE")"
	has json "$TARGETS" && echo "backend-go image: $JSON_IMAGE $(image_id "$JSON_IMAGE")"
	has htmx "$TARGETS" && echo "go-htmx image: $HTMX_IMAGE $(image_id "$HTMX_IMAGE")"
	has gateway "$TARGETS" && echo "gateway image: $GATEWAY_IMAGE $(image_id "$GATEWAY_IMAGE")"
	echo "git: $(git -C "$ROOT" rev-parse --short HEAD 2>/dev/null || echo '?')"
	echo "backends: $BACKENDS"
	echo "targets: $TARGETS"
	echo "spoof_ip: $SPOOF_IP"
	echo "db_cpus: ${DB_CPUS:-unlimited}"
	echo "distcache_args: $DISTCACHE_ARGS"
	echo "redis_args: $REDIS_ARGS"
	for v in VUS VIEWERS GATEWAY_VUS RAMP_UP STEADY RAMP_DOWN P95_MS GATEWAY_P95_MS THINK_MIN_MS THINK_MAX_MS \
		VIEWER_THINK_MS WRITE_GAP_MS GET_PCT PUT_PCT INCR_PCT MGET_PCT KEYS VALUE_SIZE MGET_KEYS TTL THINK_MS; do
		if [ -n "${!v:-}" ]; then echo "$v: ${!v}"; fi
	done
} >"$OUT/env.txt"

say "starting network $NET"
docker network create "$NET" >/dev/null
created_network="$NET"

# ---- containers ---------------------------------------------------------------

# wait_for NAME WHAT CMD...: run CMD until it succeeds (30 s), or fail with
# the container's log.
wait_for() {
	local name=$1 what=$2 i
	shift 2
	for i in $(seq 1 60); do
		if "$@" >/dev/null 2>&1; then
			return 0
		fi
		if [ "$(docker inspect -f '{{.State.Running}}' "$name" 2>/dev/null)" != true ]; then
			break
		fi
		sleep 0.5
	done
	docker logs "$name" >&2 || true
	die "$name: $what did not come up"
}

logs_have() { docker logs "$1" 2>&1 | grep -q "$2"; }

# pong CONTAINER CLI: does the server in CONTAINER answer PING (the CLI reads
# REDISCLI_AUTH from the container's environment)?
pong() { docker exec "$1" "$2" PING 2>/dev/null | grep -q PONG; }

start_db() {
	local backend=$1 args
	local cpus=()
	[ -n "$DB_CPUS" ] && cpus=(--cpus "$DB_CPUS")
	created_containers+=("$DB")
	if [ "$backend" = distcache ]; then
		read -ra args <<<"$DISTCACHE_ARGS"
		docker run -d --name "$DB" --network "$NET" "${HARDEN[@]}" "${cpus[@]}" \
			--user 65532:65532 --read-only --tmpfs /data:uid=65532,gid=65532 \
			-p "$PUBLISH_ADDR:$DB_PORT:7390" \
			-e DISTCACHE_PASSWORD="$PASSWORD" -e REDISCLI_AUTH="$PASSWORD" \
			"$SERVER_IMAGE" --dir /data --protected-mode no --web-port 0 --save "" --appendonly no "${args[@]}" >/dev/null
		wait_for "$DB" "DistCache" pong "$DB" /distcache-cli
		DB_ADDR="$DB:7390"
	else
		read -ra args <<<"$REDIS_ARGS"
		# uid 999 is the image's redis user; running as it skips the
		# entrypoint's chown and privilege drop. The root filesystem stays
		# writable (no --read-only): the official image's entrypoint is not
		# audited here for writes, and Redis itself writes nothing (no
		# snapshots, no AOF).
		docker run -d --name "$DB" --network "$NET" "${HARDEN[@]}" "${cpus[@]}" \
			--user 999:999 --tmpfs /data:uid=999,gid=999 \
			-p "$PUBLISH_ADDR:$DB_PORT:6379" \
			-v "$WORK/redis.conf:/usr/local/etc/redis/k6.conf:ro" -e REDISCLI_AUTH="$PASSWORD" \
			"$REDIS_IMAGE" redis-server /usr/local/etc/redis/k6.conf "${args[@]}" >/dev/null
		wait_for "$DB" "Redis" pong "$DB" redis-cli
		DB_ADDR="$DB:6379"
	fi
}

start_app() { # start_app NAME IMAGE HOST_PORT CONTAINER_PORT
	local name=$1 image=$2 hport=$3 cport=$4
	local proxy=()
	[ "$SPOOF_IP" = 1 ] && proxy=(-e TRUST_PROXY=1)
	created_containers+=("$name")
	docker run -d --name "$name" --network "$NET" "${HARDEN[@]}" \
		--user 65532:65532 --read-only --tmpfs /tmp \
		-p "$PUBLISH_ADDR:$hport:$cport" \
		-e DISTCACHE_ADDR="$DB_ADDR" -e DISTCACHE_PASSWORD="$PASSWORD" "${proxy[@]}" \
		"$image" >/dev/null
	wait_for "$name" "the app" logs_have "$name" "listening on"
}

start_gateway() {
	created_containers+=("$GATEWAY")
	docker run -d --name "$GATEWAY" --network "$NET" "${HARDEN[@]}" \
		--user 65532:65532 --read-only \
		-p "$PUBLISH_ADDR:$GATEWAY_PORT:8443/tcp" \
		-e DISTCACHE_GATEWAY_UPSTREAM_PASSWORD="$PASSWORD" \
		-v "$WORK/tokens.json:/etc/distcache-gateway/tokens.json:ro" \
		"$GATEWAY_IMAGE" --upstream "$DB_ADDR" --listen :8443 --dev-self-signed \
		--http3 off --log-level "$GATEWAY_LOG_LEVEL" >/dev/null
	# The certificate warning comes just before the listener is bound.
	wait_for "$GATEWAY" "the gateway" logs_have "$GATEWAY" "self-signed certificate"
	sleep 1
}

# ---- k6 -------------------------------------------------------------------------

# Knobs of the k6 scripts passed through when set (docker -e NAME copies the
# value only if NAME is set here).
PASS_LEADERBOARD=(VIEWERS RAMP_UP STEADY RAMP_DOWN THINK_MIN_MS THINK_MAX_MS VIEWER_THINK_MS WRITE_GAP_MS NAME_TAG)
PASS_GATEWAY=(RAMP_UP STEADY RAMP_DOWN GET_PCT PUT_PCT INCR_PCT MGET_PCT KEYS VALUE_SIZE MGET_KEYS TTL KEY_PREFIX THINK_MS)

# sample_stats FILE CONTAINER...: docker stats every 5 s until stopped.
sample_stats() {
	local file=$1
	shift
	echo "time,container,cpu,mem" >"$file"
	while :; do
		docker stats --no-stream --format "$(date +%H:%M:%S),{{.Name}},{{.CPUPerc}},{{.MemUsage}}" "$@" >>"$file" 2>/dev/null || true
		sleep 5
	done
}

failed_runs=()

# run_k6 BACKEND TARGET APP_CONTAINER SCRIPT_DIR SCRIPT ENV...
run_k6() {
	local backend=$1 target=$2 app=$3 dir=$4 script=$5
	shift 5
	local out="$OUT/$backend"
	mkdir -p "$out"
	local dash=()
	if [ "$DASHBOARD" = 1 ]; then
		dash=(-p "$PUBLISH_ADDR:$DASHBOARD_PORT:5665"
			-e K6_WEB_DASHBOARD=true -e K6_WEB_DASHBOARD_HOST=0.0.0.0 -e K6_WEB_DASHBOARD_PORT=5665
			-e K6_WEB_DASHBOARD_EXPORT="/results/$target.html")
		say "k6 dashboard: http://$PUBLISH_ADDR:$DASHBOARD_PORT"
	fi
	if [ "$STATS" = 1 ]; then
		sample_stats "$out/$target.stats.csv" "$DB" "$app" &
		stats_pid=$!
	fi
	say "$backend / $target: k6 run $script"
	created_containers+=("$RUNNER")
	local status=0
	docker run --rm --name "$RUNNER" --network "$NET" \
		--user "$(id -u):$(id -g)" -e HOME=/tmp \
		-v "$dir:/scripts:ro" -v "$out:/results" \
		"${dash[@]}" "$@" \
		"$K6_IMAGE" run --summary-export "/results/$target.summary.json" "/scripts/$script" \
		2>&1 | tee "$out/$target.log" || status=$?
	stop_stats
	if [ "$status" -ne 0 ]; then
		say "$backend / $target: k6 exited with $status (99 means a threshold failed; see $out/$target.log)"
		failed_runs+=("$backend/$target")
	fi
}

for backend in $BACKENDS; do
	say "backend: $backend"
	start_db "$backend"
	has json "$TARGETS" && start_app "$JSON" "$JSON_IMAGE" "$JSON_PORT" 8081
	has htmx "$TARGETS" && start_app "$HTMX" "$HTMX_IMAGE" "$HTMX_PORT" 8082
	has gateway "$TARGETS" && start_gateway
	has json "$TARGETS" && say "React + Go API: http://$PUBLISH_ADDR:$JSON_PORT"
	has htmx "$TARGETS" && say "Go + htmx:      http://$PUBLISH_ADDR:$HTMX_PORT"

	lb_env=(-e SPOOF_IP="$SPOOF_IP" -e VUS="${VUS:-50}" -e P95_MS="${P95_MS:-250}")
	for v in "${PASS_LEADERBOARD[@]}"; do lb_env+=(-e "$v"); done
	gw_env=(-e GATEWAY_TOKEN="$TOKEN" -e VUS="${GATEWAY_VUS:-32}" -e P95_MS="${GATEWAY_P95_MS:-100}")
	for v in "${PASS_GATEWAY[@]}"; do gw_env+=(-e "$v"); done

	for target in $TARGETS; do
		case "$target" in
		json)
			run_k6 "$backend" json "$JSON" "$ROOT/examples/fullstack/k6" leaderboard.js \
				-e APP=json -e BASE_URL="http://$JSON:8081" "${lb_env[@]}"
			;;
		htmx)
			run_k6 "$backend" htmx "$HTMX" "$ROOT/examples/fullstack/k6" leaderboard.js \
				-e APP=htmx -e BASE_URL="http://$HTMX:8082" "${lb_env[@]}"
			;;
		gateway)
			run_k6 "$backend" gateway "$GATEWAY" "$ROOT/examples/gateway/k6" gateway.js \
				-e BASE_URL="https://$GATEWAY:8443" -e INSECURE=1 "${gw_env[@]}"
			;;
		esac
	done
	say "stopping the $backend stack"
	remove_containers
done

# ---- summary ------------------------------------------------------------------

if command -v python3 >/dev/null; then
	python3 -I - "$OUT" <<'PY' | tee "$OUT/summary.md"
import json, os, sys

out = sys.argv[1]
def ms(v):
    return "-" if v is None else f"{v:.1f}"

rows, actions = [], []
for backend in sorted(os.listdir(out)):
    d = os.path.join(out, backend)
    if not os.path.isdir(d):
        continue
    for f in sorted(os.listdir(d)):
        if not f.endswith(".summary.json"):
            continue
        target = f[: -len(".summary.json")]
        with open(os.path.join(d, f)) as fh:
            m = json.load(fh).get("metrics", {})
        reqs = m.get("http_reqs", {})
        dur = m.get("http_req_duration", {})
        failed = m.get("http_req_failed", {}).get("value")
        checks = m.get("checks", {}).get("value")
        limited = sum(v.get("count", 0) for k, v in m.items() if k.startswith("limited_"))
        rows.append(
            f"| {backend} | {target} | {reqs.get('count', 0)} | {reqs.get('rate', 0):.0f} | "
            f"{ms(dur.get('med'))} | {ms(dur.get('p(95)'))} | {ms(dur.get('p(99)'))} | "
            f"{'-' if failed is None else f'{failed * 100:.2f}%'} | {limited} | "
            f"{'-' if checks is None else f'{checks * 100:.2f}%'} |"
        )
        for k in sorted(m):
            if (k.startswith("action_") or k.startswith("gw_")) and "{" not in k:
                v = m[k]
                actions.append(f"| {backend} | {target} | {k} | {ms(v.get('med'))} | {ms(v.get('p(95)'))} | {ms(v.get('p(99)'))} |")

print("| backend | target | requests | req/s | p50 ms | p95 ms | p99 ms | failed | 429s | checks |")
print("|---|---|---|---|---|---|---|---|---|---|")
print("\n".join(rows))
print()
print("| backend | target | action | p50 ms | p95 ms | p99 ms |")
print("|---|---|---|---|---|---|")
print("\n".join(actions))
PY
else
	say "python3 not found: no summary.md; read the *.summary.json files"
fi

say "results in $OUT"
if [ ${#failed_runs[@]} -gt 0 ]; then
	say "runs with failed thresholds or errors: ${failed_runs[*]}"
	exit 1
fi
