#!/usr/bin/env bash
# Measures distcache-gateway request latency (p50/p90/p99) and throughput
# over HTTP/3, HTTP/2 and HTTP/1.1 under emulated network conditions, on
# Linux with Docker. See docs/guides/09-gateway.md ("Benchmark").
#
#   scripts/gateway-netem.sh
#   CONDITIONS="0:0 100:3" PROTOS="h2 h1" DURATION=30s REPS=3 scripts/gateway-netem.sh
#
# Setup, all on one user-defined bridge network:
#
#   distcache-netem-server   DistCache, with a random password
#   distcache-netem-gateway  the gateway, in the server container's network
#                            namespace (--network container:...), so it
#                            reaches DistCache over loopback and that hop is
#                            never impaired; --dev-self-signed certificate
#   distcache-netem-client   gateway-bench and tc, with NET_ADMIN
#
# Each condition is RTT_MS:LOSS_PCT. netem adds RTT/2 of delay and LOSS% of
# loss to the egress of eth0 on both sides (the client container, and the
# server/gateway namespace through a short-lived distcache-netem-tc helper
# container), so the round trip grows by RTT and each direction loses LOSS%.
# Traffic between the gateway and DistCache stays on loopback.
#
# Every protocol runs in every condition REPS times; the table shows
# medians. HTTP/3 (quic-go) runs over UDP on the same port; should a build
# lack it, its rows are skipped and reported as unavailable. Results (JSON
# lines, the Markdown table and the gateway's log) go to OUT.
#
# QUIC wants 7 MiB UDP socket buffers. net.core.rmem_max and wmem_max are
# host-wide (not per network namespace), so they cannot be set per
# container: raise them on the host first, or HTTP/3 runs with smaller
# buffers (quic-go logs a warning) and its numbers suffer at high rates:
#   sudo sysctl -w net.core.rmem_max=7500000 net.core.wmem_max=7500000
#
# Only containers named distcache-netem-* and the network distcache-netem-net
# are created, and only those are removed on exit; the script refuses to
# start if any of them already exists. Images are built and tagged but never
# removed. The host kernel needs the sch_netem module (modprobe sch_netem).
#
# Environment:
#   CONDITIONS   "0:0 50:0 50:1 100:3" (RTT ms : loss %)
#   PROTOS       "h3 h2 h1"
#   DURATION     per run (default 20s)
#   CLIENTS      concurrent requests (default 16)
#   OP           get, put or mixed (default mixed: 80% GET, 20% PUT)
#   VALUE_SIZE   bytes per value (default 100)
#   REPS         repetitions (default 1)
#   OUT          results directory (default bench/results/gateway-netem-<time>)
#   BUILD        1 to build the images (default), 0 to use existing tags
#   SERVER_IMAGE, GATEWAY_IMAGE, BENCH_IMAGE  image tags
#                (default distcache:netem, distcache-gateway:netem,
#                distcache-gateway-bench:netem)
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
CONDITIONS="${CONDITIONS:-0:0 50:0 50:1 100:3}"
PROTOS="${PROTOS:-h3 h2 h1}"
DURATION="${DURATION:-20s}"
CLIENTS="${CLIENTS:-16}"
OP="${OP:-mixed}"
VALUE_SIZE="${VALUE_SIZE:-100}"
REPS="${REPS:-1}"
OUT="${OUT:-$ROOT/bench/results/gateway-netem-$(date +%Y%m%d-%H%M%S)}"
BUILD="${BUILD:-1}"
SERVER_IMAGE="${SERVER_IMAGE:-distcache:netem}"
GATEWAY_IMAGE="${GATEWAY_IMAGE:-distcache-gateway:netem}"
BENCH_IMAGE="${BENCH_IMAGE:-distcache-gateway-bench:netem}"

NET=distcache-netem-net
SERVER=distcache-netem-server
GATEWAY=distcache-netem-gateway
CLIENT=distcache-netem-client
TC_HELPER=distcache-netem-tc
URL="https://$SERVER:8443"

created_containers=()
created_network=""
WORK=""

cleanup() {
	local c
	if [ -n "$OUT" ] && [ -d "$OUT" ] && [ ${#created_containers[@]} -gt 0 ]; then
		docker logs "$GATEWAY" >"$OUT/gateway.log" 2>&1 || true
	fi
	for c in "${created_containers[@]}"; do
		docker rm -f "$c" >/dev/null 2>&1 || true
	done
	if [ -n "$created_network" ]; then
		docker network rm "$created_network" >/dev/null 2>&1 || true
	fi
	if [ -n "$WORK" ]; then
		rm -f "$WORK/tokens.json"
		rmdir "$WORK" 2>/dev/null || true
	fi
}
trap cleanup EXIT

say() { printf '== %s\n' "$*" >&2; }

# Refuse to touch anything that was not created here.
for c in "$SERVER" "$GATEWAY" "$CLIENT" "$TC_HELPER"; do
	if docker container inspect "$c" >/dev/null 2>&1; then
		echo "container $c already exists; remove it first (this script only removes what it created)" >&2
		exit 1
	fi
done
if docker network inspect "$NET" >/dev/null 2>&1; then
	echo "network $NET already exists; remove it first (this script only removes what it created)" >&2
	exit 1
fi

if [ "$BUILD" = 1 ]; then
	say "building images"
	docker build -q -f "$ROOT/deploy/docker/Dockerfile" -t "$SERVER_IMAGE" "$ROOT" >/dev/null
	docker build -q -f "$ROOT/deploy/docker/gateway/Dockerfile" --target gateway -t "$GATEWAY_IMAGE" "$ROOT" >/dev/null
	docker build -q -f "$ROOT/deploy/docker/gateway/Dockerfile" --target bench -t "$BENCH_IMAGE" "$ROOT" >/dev/null
fi

if [ -r /proc/sys/net/core/rmem_max ] && [ "$(cat /proc/sys/net/core/rmem_max)" -lt 7340032 ]; then
	say "net.core.rmem_max is $(cat /proc/sys/net/core/rmem_max): below the 7 MiB quic-go wants; HTTP/3 rows will run with smaller UDP buffers (see the header)"
fi

mkdir -p "$OUT"
WORK="$(mktemp -d)"
chmod 755 "$WORK"

# A throwaway token (high rate limit, its own prefix) and upstream password.
TOKEN="dcg_$(head -c 32 /dev/urandom | base64 | tr -d '/+=\n')"
HASH="$(printf '%s' "$TOKEN" | sha256sum | cut -d' ' -f1)"
cat >"$WORK/tokens.json" <<EOF
{"tokens":[{"name":"bench","sha256":"$HASH","key_prefix":"bench:","ops":["read","write"],"rate":1000000,"burst":1000000}]}
EOF
chmod 644 "$WORK/tokens.json"
PASSWORD="$(head -c 24 /dev/urandom | base64 | tr -d '/+=\n')"

say "starting containers"
docker network create "$NET" >/dev/null
created_network="$NET"

created_containers+=("$SERVER")
docker run -d --name "$SERVER" --network "$NET" \
	-e DISTCACHE_PASSWORD="$PASSWORD" \
	"$SERVER_IMAGE" --dir /data --protected-mode no --web-port 0 --save "" >/dev/null

created_containers+=("$GATEWAY")
docker run -d --name "$GATEWAY" --network "container:$SERVER" \
	-e DISTCACHE_GATEWAY_UPSTREAM_PASSWORD="$PASSWORD" \
	-v "$WORK/tokens.json:/etc/distcache-gateway/tokens.json:ro" \
	"$GATEWAY_IMAGE" --upstream 127.0.0.1:7390 --listen :8443 --dev-self-signed --log-level warn >/dev/null

created_containers+=("$CLIENT")
docker run -d --name "$CLIENT" --network "$NET" --cap-add NET_ADMIN "$BENCH_IMAGE" >/dev/null

docker exec "$CLIENT" gateway-bench -url "$URL" -insecure -proto h2 -wait 30s

# netem RTT LOSS: impair eth0 egress of the client and of the server's
# namespace; 0 0 removes the impairment.
netem() {
	local rtt=$1 loss=$2 args
	if [ "$rtt" = 0 ] && [ "$loss" = 0 ]; then
		docker exec "$CLIENT" tc qdisc del dev eth0 root 2>/dev/null || true
		created_containers+=("$TC_HELPER")
		docker run --rm --name "$TC_HELPER" --network "container:$SERVER" --cap-add NET_ADMIN \
			--entrypoint tc "$BENCH_IMAGE" qdisc del dev eth0 root 2>/dev/null || true
		return
	fi
	args="delay $((rtt / 2))ms"
	if [ "$loss" != 0 ]; then
		args="$args loss ${loss}%"
	fi
	# shellcheck disable=SC2086 # args is a word list on purpose
	docker exec "$CLIENT" tc qdisc replace dev eth0 root netem $args
	created_containers+=("$TC_HELPER")
	# shellcheck disable=SC2086
	docker run --rm --name "$TC_HELPER" --network "container:$SERVER" --cap-add NET_ADMIN \
		--entrypoint tc "$BENCH_IMAGE" qdisc replace dev eth0 root netem $args
}

RESULTS="$OUT/results.jsonl"
: >"$RESULTS"
h3=1
for rep in $(seq 1 "$REPS"); do
	for cond in $CONDITIONS; do
		rtt="${cond%%:*}"
		loss="${cond##*:}"
		label="${rtt}ms/${loss}%"
		netem "$rtt" "$loss"
		for proto in $PROTOS; do
			if [ "$proto" = h3 ] && [ "$h3" = 0 ]; then
				continue
			fi
			say "run $rep/$REPS: $label $proto"
			if ! line="$(docker exec -e GATEWAY_TOKEN="$TOKEN" "$CLIENT" gateway-bench -url "$URL" -insecure \
				-proto "$proto" -c "$CLIENTS" -d "$DURATION" -op "$OP" -value-size "$VALUE_SIZE" \
				-label "$label" -json 2>&1)"; then
				if [ "$proto" = h3 ] && printf '%s' "$line" | grep -q "not available"; then
					say "HTTP/3 is not available in this gateway build: skipping h3"
					h3=0
					continue
				fi
				echo "gateway-bench failed: $line" >&2
				exit 1
			fi
			printf '%s\n' "$line" >>"$RESULTS"
		done
	done
done
netem 0 0

{
	echo "Clients: $CLIENTS, op: $OP, value: $VALUE_SIZE bytes, duration: $DURATION, repetitions: $REPS."
	echo "Delay RTT/2 and loss on each direction between client and gateway; gateway to DistCache over loopback."
	if [ "$h3" = 0 ]; then
		echo "HTTP/3: not available in this gateway build."
	fi
	if [ -r /proc/sys/net/core/rmem_max ]; then
		echo "Host net.core.rmem_max: $(cat /proc/sys/net/core/rmem_max), wmem_max: $(cat /proc/sys/net/core/wmem_max)."
	fi
	echo
	docker exec -i "$CLIENT" gateway-bench -summarize - <"$RESULTS"
} | tee "$OUT/summary.md"
say "results in $OUT"
