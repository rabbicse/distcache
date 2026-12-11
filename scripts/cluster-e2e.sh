#!/usr/bin/env bash
# End-to-end test of cluster mode with the redis-cli cluster tools.
#
#   make build && scripts/cluster-e2e.sh [--compare] [--variants "plain auth"]
#
# Starts DistCache nodes as host processes on 127.0.0.1 (ports 7400-7407,
# buses 17400-17407) and drives them with redis-cli from the redis:8.4.8
# image, run with --network host. Each variant (plain: no password; auth:
# requirepass and masterauth on every node, redis-cli -a) goes through:
#
#   create      redis-cli --cluster create, 3 primaries and 3 replicas
#   check       --cluster check: [OK], all 16384 slots covered
#   rw          redis-cli -c SET and GET across slots
#   reshard     --cluster reshard of 1000 slots with data while a writer runs;
#               every acknowledged write and every preloaded key must survive
#   add-node    a new primary on 7406, then 7407 with --cluster-slave
#   rebalance   --cluster rebalance --cluster-use-empty-masters
#   del-node    empty 7406 (rebalance with weight 0), then --cluster del-node
#   failover    kill -9 a primary; prints FAILOVER_SECONDS=<n> and requires
#               it under 2 x cluster-node-timeout + 2 s
#   rejoin      restart the killed node; it must come back as a replica
#   fix-info    --cluster fix and --cluster info
#
# --compare then starts a Redis 8.4.8 cluster (3 primaries in Docker on
# 7500-7502) and a fresh DistCache one (7420-7422), built the same way, and
# compares CLUSTER HELP, a list of error replies, CLUSTER SLOTS and CLUSTER
# SHARDS with node IDs and ports normalised.
#
# Prints PASS or FAIL per step and exits nonzero on any failure, after
# printing the last 50 log lines of every node. Linux only (host network).
#
# Environment:
#   DISTCACHE_BIN  server binary (default ./bin/distcache-server)
#   REDIS_IMAGE    image with redis-cli and redis-server (default redis:8.4.8)
#   NODE_TIMEOUT   cluster-node-timeout in ms (default 2000)
#   KEEP_WORK      set to keep the temp dir (node dirs and logs)
set -uo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
BIN="${DISTCACHE_BIN:-$ROOT/bin/distcache-server}"
IMAGE="${REDIS_IMAGE:-redis:8.4.8}"
NODE_TIMEOUT="${NODE_TIMEOUT:-2000}"
VARIANTS="plain auth"
COMPARE=0
PASSWORD="e2e-cluster-secret"
while [ $# -gt 0 ]; do
	case "$1" in
	--compare) COMPARE=1 ;;
	--variants) VARIANTS="$2"; shift ;;
	*) echo "unknown argument: $1" >&2; exit 2 ;;
	esac
	shift
done

[ -x "$BIN" ] || { echo "no server binary at $BIN (run make build)" >&2; exit 2; }
docker image inspect "$IMAGE" >/dev/null 2>&1 || docker pull -q "$IMAGE" >/dev/null || exit 2

WORK="$(mktemp -d -t distcache-cluster-e2e.XXXXXX)"
TAG="distcache-e2e-$$"     # prefix of every container this script starts
CONTAINERS=()              # long-lived containers to remove at exit
FAILED=0
AUTH=()                    # redis-cli auth arguments of the current variant
SERVER_AUTH=()             # server auth arguments of the current variant

# ---- process and container bookkeeping ----

# stop_node PORT stops the node on PORT that this script started.
stop_node() {
	local pidfile="$WORK/$1/pid"
	[ -f "$pidfile" ] || return 0
	local pid
	pid="$(cat "$pidfile")"
	if kill -0 "$pid" 2>/dev/null; then
		kill "$pid" 2>/dev/null
		for _ in $(seq 50); do kill -0 "$pid" 2>/dev/null || break; sleep 0.1; done
		kill -9 "$pid" 2>/dev/null
	fi
	wait "$pid" 2>/dev/null
	rm -f "$pidfile"
}

stop_all_nodes() {
	local d
	for d in "$WORK"/*/; do
		[ -f "$d/pid" ] && stop_node "$(basename "$d")"
	done
}

cleanup() {
	stop_all_nodes
	local c
	for c in "${CONTAINERS[@]}"; do docker rm -f "$c" >/dev/null 2>&1; done
	if [ -n "${KEEP_WORK:-}" ]; then
		echo "work dir kept: $WORK"
	else
		rm -rf "$WORK"
	fi
}
trap cleanup EXIT

# dump_logs prints the end of every node's log.
dump_logs() {
	local d
	for d in "$WORK"/*/; do
		[ -f "$d/log" ] || continue
		echo "----- last 50 log lines of node $(basename "$d") -----"
		tail -n 50 "$d/log"
	done
	for c in "${CONTAINERS[@]}"; do
		echo "----- last 50 log lines of container $c -----"
		docker logs --tail 50 "$c" 2>&1
	done
}

pass() { echo "PASS $VARIANT $1"; }
fail() {
	echo "FAIL $VARIANT $1: $2"
	FAILED=1
}

# ---- redis-cli ----

# rcli runs redis-cli with the variant's password.
rcli() { docker run --rm --network host "$IMAGE" redis-cli "${AUTH[@]}" "$@"; }

# rcli_in runs redis-cli reading commands from standard input, one reply
# per line. Reading stdin is redis-cli's interactive mode, which announces
# every redirection on standard output; those lines are dropped.
rcli_in() {
	docker run --rm -i --network host "$IMAGE" redis-cli "${AUTH[@]}" "$@" |
		sed '/^-> Redirected to slot /d'
}

# start_node PORT starts a cluster node on PORT in its own dir.
start_node() {
	local port="$1" dir="$WORK/$1"
	mkdir -p "$dir"
	"$BIN" --port "$port" --bind 127.0.0.1 --cluster-enabled yes \
		--cluster-node-timeout "$NODE_TIMEOUT" --dir "$dir" --web-port 0 \
		--appendonly yes --save "" "${SERVER_AUTH[@]}" >>"$dir/log" 2>&1 &
	echo $! >"$dir/pid"
}

# wait_ping PORT waits up to 10 s for the node on PORT to answer.
wait_ping() {
	for _ in $(seq 100); do
		[ "$(rcli -p "$1" ping 2>/dev/null)" = PONG ] && return 0
		sleep 0.1
	done
	return 1
}

# check_ok PORT runs --cluster check once; 0 when it reports no problem.
check_ok() {
	local out
	out="$(rcli --cluster check "127.0.0.1:$1" 2>&1)"
	CHECK_OUT="$out"
	grep -q '\[OK\] All nodes agree about slots configuration.' <<<"$out" &&
		grep -q '\[OK\] All 16384 slots covered.' <<<"$out" &&
		! grep -q '\[ERR\]\|\[WARNING\]' <<<"$out"
}

# wait_check PORT retries check_ok for up to 30 s.
wait_check() {
	for _ in $(seq 30); do
		check_ok "$1" && return 0
		sleep 1
	done
	return 1
}

# node_id PORT prints the ID of the node on PORT.
node_id() { rcli -p "$1" cluster myid 2>/dev/null; }

# role PORT prints master or slave.
role() { rcli -p "$1" role 2>/dev/null | head -n 1; }

# link_up PORT reports whether the replica on PORT has its link up.
link_up() { rcli -p "$1" info replication 2>/dev/null | grep -q 'master_link_status:up'; }

# slot_count PORT prints how many slots the node on PORT serves.
slot_count() {
	local id
	id="$(node_id "$1")"
	rcli -p "$1" cluster nodes 2>/dev/null | awk -v id="$id" '
		$1 == id { n = 0
			for (i = 9; i <= NF; i++) {
				if ($i ~ /^\[/) continue
				split($i, r, "-"); n += (r[2] == "" ? 1 : r[2] - r[1] + 1)
			}
			print n }'
}

now() { date +%s.%N; }

# ---- the steps ----

step_create() {
	local p
	for p in 7400 7401 7402 7403 7404 7405; do start_node "$p"; done
	for p in 7400 7401 7402 7403 7404 7405; do
		wait_ping "$p" || { fail create "node $p did not start"; return 1; }
	done
	if ! out="$(rcli --cluster create 127.0.0.1:7400 127.0.0.1:7401 127.0.0.1:7402 \
		127.0.0.1:7403 127.0.0.1:7404 127.0.0.1:7405 --cluster-replicas 1 --cluster-yes 2>&1)"; then
		echo "$out"
		fail create "redis-cli --cluster create failed"
		return 1
	fi
	pass create
}

step_check() {
	if wait_check 7400; then
		pass check
	else
		echo "$CHECK_OUT"
		fail check "--cluster check reports problems"
		return 1
	fi
	for p in 7403 7404 7405; do
		for _ in $(seq 30); do link_up "$p" && break; sleep 1; done
		link_up "$p" || { fail check "replica $p has no link to its primary"; return 1; }
	done
}

step_rw() {
	local cmds="" want="" got i
	for i in $(seq 1 50); do
		cmds+="SET rw:$i v$i"$'\n'"GET rw:$i"$'\n'
		want+="OK"$'\n'"v$i"$'\n'
	done
	got="$(printf '%s' "$cmds" | rcli_in -c -p 7400 2>&1)"
	if [ "$got"$'\n' != "$want" ]; then
		diff <(printf '%s' "$want") <(printf '%s\n' "$got") | head -n 20
		fail rw "redis-cli -c replies differ"
		return 1
	fi
	# The keys landed on more than one primary.
	local holders=0 p
	for p in 7400 7401 7402 7403 7404 7405; do
		[ "$(role "$p")" = master ] && [ "$(rcli -p "$p" dbsize)" -gt 0 ] && holders=$((holders + 1))
	done
	[ "$holders" -ge 2 ] || { fail rw "keys on $holders primaries"; return 1; }
	pass rw
}

# verify_keys PREFIX FILE checks that GET PREFIX:n returns n for every n in
# FILE, through redis-cli -c. Prints how many are wrong.
verify_keys() {
	local prefix="$1" file="$2"
	sed "s/^/GET $prefix:/" "$file" | rcli_in -c -p 7400 2>&1 |
		paste -d ' ' "$file" - | awk '$1 != $2 { bad++ } END { print bad + 0 }'
}

step_reshard() {
	local n=10000 from to
	seq 1 "$n" >"$WORK/preload"
	sed 's/.*/SET p:& &/' "$WORK/preload" | rcli_in -c -p 7400 >"$WORK/preload.out" 2>&1
	if [ "$(grep -c '^OK$' "$WORK/preload.out")" != "$n" ]; then
		fail reshard "preloading $n keys failed"
		return 1
	fi
	# The writer prints the number of every acknowledged SET w:n n.
	local writer="$TAG-writer"
	docker run -d --name "$writer" --network host -e "RCLI_AUTH=${AUTH[*]}" "$IMAGE" sh -c '
		i=0
		while :; do
			i=$((i + 1))
			r=$(redis-cli $RCLI_AUTH -c -p 7401 set w:$i $i 2>&1)
			[ "$r" = OK ] && echo $i
		done' >/dev/null || { fail reshard "cannot start the writer"; return 1; }
	CONTAINERS+=("$writer")
	sleep 2
	from="$(node_id 7400)"
	to="$(node_id 7401)"
	local out ok=1
	if ! out="$(rcli --cluster reshard 127.0.0.1:7400 --cluster-from "$from" --cluster-to "$to" \
		--cluster-slots 1000 --cluster-yes 2>&1)"; then
		echo "$out" | tail -n 30
		ok=0
	fi
	sleep 2
	docker kill "$writer" >/dev/null 2>&1
	docker logs "$writer" >"$WORK/acked" 2>/dev/null
	docker rm -f "$writer" >/dev/null 2>&1
	[ "$ok" = 1 ] || { fail reshard "redis-cli --cluster reshard failed"; return 1; }
	local acked lost lostp
	acked="$(wc -l <"$WORK/acked")"
	[ "$acked" -gt 0 ] || { fail reshard "the writer had no acknowledged writes"; return 1; }
	lost="$(verify_keys w "$WORK/acked")"
	lostp="$(verify_keys p "$WORK/preload")"
	echo "reshard: $acked acknowledged writes during the move, $lost lost; $lostp of $n preloaded keys wrong"
	[ "$lost" = 0 ] && [ "$lostp" = 0 ] || { fail reshard "writes lost"; return 1; }
	local moved
	moved="$(slot_count 7401)"
	[ "$moved" -ge 6462 ] || { fail reshard "7401 serves $moved slots, want 5462 + 1000"; return 1; }
	wait_check 7400 || { echo "$CHECK_OUT"; fail reshard "--cluster check after the move"; return 1; }
	pass reshard
}

step_add_node() {
	start_node 7406
	start_node 7407
	wait_ping 7406 && wait_ping 7407 || { fail add-node "nodes 7406/7407 did not start"; return 1; }
	local out
	if ! out="$(rcli --cluster add-node 127.0.0.1:7406 127.0.0.1:7400 2>&1)"; then
		echo "$out" | tail -n 20
		fail add-node "add-node 7406"
		return 1
	fi
	wait_check 7400 || { echo "$CHECK_OUT"; fail add-node "check after adding 7406"; return 1; }
	if ! out="$(rcli --cluster add-node 127.0.0.1:7407 127.0.0.1:7400 --cluster-slave \
		--cluster-master-id "$(node_id 7406)" 2>&1)"; then
		echo "$out" | tail -n 20
		fail add-node "add-node 7407 --cluster-slave"
		return 1
	fi
	for _ in $(seq 30); do link_up 7407 && break; sleep 1; done
	[ "$(role 7407)" = slave ] && link_up 7407 || { fail add-node "7407 is not a linked replica"; return 1; }
	wait_check 7400 || { echo "$CHECK_OUT"; fail add-node "check after adding 7407"; return 1; }
	pass add-node
}

step_rebalance() {
	local out
	if ! out="$(rcli --cluster rebalance 127.0.0.1:7400 --cluster-use-empty-masters 2>&1)"; then
		echo "$out" | tail -n 30
		fail rebalance "redis-cli --cluster rebalance failed"
		return 1
	fi
	local got
	got="$(slot_count 7406)"
	[ "${got:-0}" -gt 3000 ] || { fail rebalance "7406 serves ${got:-0} slots after rebalancing"; return 1; }
	wait_check 7400 || { echo "$CHECK_OUT"; fail rebalance "check after rebalancing"; return 1; }
	[ "$(verify_keys p "$WORK/preload")" = 0 ] || { fail rebalance "keys lost"; return 1; }
	pass rebalance
}

step_del_node() {
	local id out
	id="$(node_id 7406)"
	if ! out="$(rcli --cluster rebalance 127.0.0.1:7400 --cluster-weight "$id=0" 2>&1)"; then
		echo "$out" | tail -n 30
		fail del-node "emptying 7406 failed"
		return 1
	fi
	[ "$(slot_count 7406)" = 0 ] || { fail del-node "7406 still serves slots"; return 1; }
	wait_check 7400 || { echo "$CHECK_OUT"; fail del-node "check before del-node"; return 1; }
	# DistCache has no automatic replica migration: move 7406's replica to
	# a primary with slots first, or del-node might hand it back to 7406.
	rcli -p 7407 cluster replicate "$(node_id 7400)" >/dev/null
	for _ in $(seq 30); do link_up 7407 && break; sleep 1; done
	if ! out="$(rcli --cluster del-node 127.0.0.1:7400 "$id" 2>&1)"; then
		echo "$out" | tail -n 20
		fail del-node "redis-cli --cluster del-node failed"
		return 1
	fi
	stop_node 7406
	if rcli -p 7400 cluster nodes | grep -q "^$id "; then
		fail del-node "7400 still knows 7406"
		return 1
	fi
	wait_check 7400 || { echo "$CHECK_OUT"; fail del-node "check after del-node"; return 1; }
	[ "$(role 7407)" = slave ] || { fail del-node "7407 lost its primary"; return 1; }
	[ "$(verify_keys p "$WORK/preload")" = 0 ] || { fail del-node "keys lost"; return 1; }
	pass del-node
}

step_failover() {
	# The victim: a primary with slots other than the entry node 7400.
	VICTIM="$(rcli -p 7400 cluster nodes | awk '$3 ~ /master/ && $3 !~ /fail/ && NF >= 9 {
		split($2, a, "[:@]"); if (a[2] != 7400) { print a[2]; exit } }')"
	[ -n "$VICTIM" ] || { fail failover "no primary to kill"; return 1; }
	local key
	key="$(rcli -p "$VICTIM" randomkey)"
	[ -n "$key" ] || { fail failover "primary $VICTIM has no keys"; return 1; }
	local pid t0 t1 secs limit
	pid="$(cat "$WORK/$VICTIM/pid")"
	kill -9 "$pid"
	wait "$pid" 2>/dev/null
	rm -f "$WORK/$VICTIM/pid"
	t0="$(now)"
	# One container polls, so docker start-up is paid once.
	docker run --rm --network host -e "RCLI_AUTH=${AUTH[*]}" "$IMAGE" sh -c '
		end=$(( $(date +%s) + 60 ))
		while [ "$(date +%s)" -lt "$end" ]; do
			[ "$(redis-cli $RCLI_AUTH -c -p 7400 set "$1" after 2>&1)" = OK ] && exit 0
			sleep 0.05
		done
		exit 1' sh "$key"
	local rc=$?
	t1="$(now)"
	secs="$(awk -v a="$t0" -v b="$t1" 'BEGIN { printf "%.2f", b - a }')"
	limit="$(awk -v t="$NODE_TIMEOUT" 'BEGIN { printf "%.2f", 2 * t / 1000 + 2 }')"
	echo "FAILOVER_SECONDS=$secs"
	[ "$rc" = 0 ] || { fail failover "writes to $key never succeeded"; return 1; }
	awk -v s="$secs" -v l="$limit" 'BEGIN { exit !(s < l) }' ||
		{ fail failover "writes resumed after $secs s, limit $limit s"; return 1; }
	pass failover
}

step_rejoin() {
	start_node "$VICTIM"
	wait_ping "$VICTIM" || { fail rejoin "node $VICTIM did not restart"; return 1; }
	for _ in $(seq 30); do
		[ "$(role "$VICTIM")" = slave ] && link_up "$VICTIM" && break
		sleep 1
	done
	[ "$(role "$VICTIM")" = slave ] && link_up "$VICTIM" ||
		{ fail rejoin "node $VICTIM is $(role "$VICTIM"), not a linked replica"; return 1; }
	wait_check 7400 || { echo "$CHECK_OUT"; fail rejoin "check after the rejoin"; return 1; }
	pass rejoin
}

step_fix_info() {
	local out
	if ! out="$(rcli --cluster fix 127.0.0.1:7400 2>&1)" || grep -q '\[ERR\]' <<<"$out"; then
		echo "$out" | tail -n 30
		fail fix-info "redis-cli --cluster fix"
		return 1
	fi
	if ! out="$(rcli --cluster info 127.0.0.1:7400 2>&1)" ||
		! grep -q '\[OK\] [0-9]* keys in 3 masters.' <<<"$out"; then
		echo "$out"
		fail fix-info "redis-cli --cluster info"
		return 1
	fi
	echo "$out"
	pass fix-info
}

run_variant() {
	VARIANT="$1"
	case "$VARIANT" in
	plain) AUTH=(); SERVER_AUTH=() ;;
	auth)
		AUTH=(-a "$PASSWORD" --no-auth-warning)
		SERVER_AUTH=(--requirepass "$PASSWORD" --masterauth "$PASSWORD")
		;;
	*) echo "unknown variant $VARIANT" >&2; exit 2 ;;
	esac
	local s
	for s in create check rw reshard add_node rebalance del_node failover rejoin fix_info; do
		if ! "step_$s"; then
			dump_logs
			break
		fi
	done
	stop_all_nodes
	local p
	for p in 7400 7401 7402 7403 7404 7405 7406 7407; do rm -rf "${WORK:?}/$p"; done
}

# ---- --compare: Redis 8.4.8 and DistCache side by side ----

# normalise IDS... rewrites the given node IDs to N0, N1, ... and the ports
# of both clusters (750x and 742x) to Px; reads standard input.
normalise() {
	local script="" i=0 id
	for id in "$@"; do script+="s/$id/N$i/g;"; i=$((i + 1)); done
	sed -E "$script"'s/750([0-2])/P\1/g; s/742([0-2])/P\1/g'
}

compare_one() {
	local what="$1" r d
	r="$(cat "$WORK/cmp.redis")"
	d="$(cat "$WORK/cmp.distcache")"
	if [ "$r" = "$d" ]; then
		pass "compare $what"
	else
		diff <(echo "$r") <(echo "$d") | head -n 30
		fail "compare $what" "DistCache differs from Redis"
	fi
}

run_compare() {
	VARIANT=compare
	AUTH=(); SERVER_AUTH=()
	local p c
	for p in 7500 7501 7502; do
		c="$TAG-redis-$p"
		docker run -d --name "$c" --network host "$IMAGE" redis-server --port "$p" \
			--bind 127.0.0.1 --cluster-enabled yes --cluster-node-timeout "$NODE_TIMEOUT" \
			--save "" --appendonly no >/dev/null || { fail compare "cannot start Redis on $p"; return 1; }
		CONTAINERS+=("$c")
	done
	for p in 7420 7421 7422; do start_node "$p"; done
	for p in 7500 7501 7502 7420 7421 7422; do wait_ping "$p" || { fail compare "node $p did not start"; return 1; }; done
	rcli --cluster create 127.0.0.1:7500 127.0.0.1:7501 127.0.0.1:7502 --cluster-yes >/dev/null 2>&1 &&
		rcli --cluster create 127.0.0.1:7420 127.0.0.1:7421 127.0.0.1:7422 --cluster-yes >/dev/null 2>&1 ||
		{ fail compare "cluster create"; return 1; }
	wait_check 7500 && wait_check 7420 || { echo "$CHECK_OUT"; fail compare "check"; return 1; }
	local rids=() dids=()
	for p in 7500 7501 7502; do rids+=("$(node_id "$p")"); done
	for p in 7420 7421 7422; do dids+=("$(node_id "$p")"); done

	# cmp_run NAME ARGS... runs one command on node 0 of each cluster.
	cmp_run() {
		local name="$1"; shift
		rcli -p 7500 "$@" 2>&1 | normalise "${rids[@]}" >"$WORK/cmp.redis"
		rcli -p 7420 "$@" 2>&1 | normalise "${dids[@]}" >"$WORK/cmp.distcache"
		compare_one "$name"
	}
	cmp_run "CLUSTER HELP" cluster help
	cmp_run "CLUSTER SLOTS" --no-raw cluster slots
	# Shard order is not defined; compare the shards' lines sorted, with the
	# replication offsets blanked.
	for p in 7500 7420; do
		rcli -p "$p" cluster shards 2>&1 |
			awk 'blank { print "OFFSET"; blank = 0; next } { print } /^replication-offset$/ { blank = 1 }' |
			if [ "$p" = 7500 ]; then normalise "${rids[@]}"; else normalise "${dids[@]}"; fi |
			sort >"$WORK/cmp.$([ "$p" = 7500 ] && echo redis || echo distcache)"
	done
	compare_one "CLUSTER SHARDS"
	for p in 7500 7420; do
		rcli -p "$p" cluster info 2>&1 | tr -d '\r' | cut -d: -f1 | grep -v '^cluster_stats_messages' | sort \
			>"$WORK/cmp.$([ "$p" = 7500 ] && echo redis || echo distcache)"
	done
	compare_one "CLUSTER INFO fields"

	local nl=$'\n'
	cmp_run "unknown subcommand" cluster nope
	cmp_run "KEYSLOT arity" cluster keyslot
	cmp_run "KEYSLOT" cluster keyslot "{user:1}:name"
	cmp_run "ADDSLOTS out of range" cluster addslots 16384
	cmp_run "ADDSLOTS not a number" cluster addslots x
	cmp_run "ADDSLOTS busy" cluster addslots 0
	cmp_run "ADDSLOTSRANGE arity" cluster addslotsrange 1 2 3
	cmp_run "DELSLOTSRANGE reversed" cluster delslotsrange 5 1
	cmp_run "COUNTKEYSINSLOT range" cluster countkeysinslot 16384
	cmp_run "COUNTKEYSINSLOT not a number" cluster countkeysinslot x
	cmp_run "GETKEYSINSLOT count" cluster getkeysinslot 0 -1
	cmp_run "FORGET unknown" cluster forget nosuchnode
	cmp_run "REPLICATE unknown" cluster replicate nosuchnode
	cmp_run "REPLICAS unknown" cluster replicas nosuchnode
	cmp_run "COUNT-FAILURE-REPORTS unknown" cluster count-failure-reports nosuchnode
	cmp_run "MEET bad port" cluster meet 127.0.0.1 x
	cmp_run "MEET bad bus port" cluster meet 127.0.0.1 7999 x
	cmp_run "MEET bad address" cluster meet 1.2.3 7999
	cmp_run "MEET port 0" cluster meet 127.0.0.1 0
	cmp_run "SETSLOT bad action" cluster setslot 1 blah
	cmp_run "SETSLOT bad slot" cluster setslot 99999 stable
	cmp_run "SETSLOT MIGRATING unknown" cluster setslot 0 migrating nosuchnode
	cmp_run "SETSLOT IMPORTING owned" cluster setslot 0 importing nosuchnode
	cmp_run "SETSLOT MIGRATING not owner" cluster setslot 16000 migrating nosuchnode
	cmp_run "FAILOVER on a primary" cluster failover
	cmp_run "SET-CONFIG-EPOCH" cluster set-config-epoch 5
	cmp_run "SET-CONFIG-EPOCH negative" cluster set-config-epoch -1
	cmp_run "RESET bad mode" cluster reset middle
	cmp_run "SELECT 1" select 1
	cmp_run "MOVE" move foo 1
	cmp_run "SWAPDB" swapdb 0 1
	cmp_run "COPY DB" copy "{t}a" "{t}b" db 1
	cmp_run "REPLICAOF" replicaof 127.0.0.1 1
	cmp_run "FAILOVER" failover
	cmp_run "MOVED" get foo
	cmp_run "local key" get "{t}a"
	cmp_run "CROSSSLOT" mget "{t}a" foo
	cmp_run "COUNTKEYSINSLOT" cluster countkeysinslot 0
	cmp_run "script no-cluster" eval "#!lua flags=no-cluster${nl}return 1" 0
	cmp_run "script non-local key" eval "return redis.call('get', 'foo')" 0
	cmp_run "script cross-slot command" eval "return redis.call('mget', '{t}a', '{u}b')" 0
	cmp_run "script undeclared second slot" eval "redis.call('get', '{t}a'); return redis.call('get', '{u}c')" 0
	cmp_run "script declared cross-slot" eval "return 1" 2 "{t}a" foo
	cmp_run "READONLY" readonly
	cmp_run "READWRITE" readwrite
	cmp_run "ASKING" asking
}

for v in $VARIANTS; do run_variant "$v"; done
if [ "$COMPARE" = 1 ]; then
	run_compare || dump_logs
	stop_all_nodes
fi

if [ "$FAILED" = 0 ]; then
	echo "ALL PASS"
else
	echo "SOME STEPS FAILED"
	exit 1
fi
