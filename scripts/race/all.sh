#!/usr/bin/env bash
# Runs every race scenario REPS times and prints the median of each.
#
#   scripts/race/all.sh [race.sh options, e.g. --pipeline 1]
#
# The scenarios take turns (single, iothreads, replication, cluster, then
# again), so slow drift of the machine hits Redis and DistCache alike. The
# server is built once from this tree unless DISTCACHE_BIN names one. Every
# run is appended to RACE_CSV under one run id; the summary takes the median
# wall time of each scenario and server (the middle of the sorted runs) from
# that file and the ratio redis / distcache (above 1: DistCache finished
# first).
#
# Environment:
#   REPS        rounds (default 3)
#   SCENARIOS   default "single iothreads replication cluster"
#   RACE_CSV    results file (default ./race-results.csv)
#   everything race.sh reads (DISTCACHE_BIN, SERVER_CPUS, CLIENT_CPUS, ...)
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
REPS="${REPS:-3}"
SCENARIOS="${SCENARIOS:-single iothreads replication cluster}"
export RACE_CSV="${RACE_CSV:-$PWD/race-results.csv}"
export RACE_RUN="${RACE_RUN:-all-$(date -u +%Y%m%dT%H%M%SZ)}"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

if [ -z "${DISTCACHE_BIN:-}" ]; then
  "$HERE/race.sh" build "$TMP/distcache-server"
  export DISTCACHE_BIN="$TMP/distcache-server"
fi

failed=()
for rep in $(seq 1 "$REPS"); do
  for s in $SCENARIOS; do
    echo
    echo "##### round $rep of $REPS: $s"
    header=""
    [ "$rep" -eq 1 ] || header=1
    if ! RACE_REP="$rep" RACE_NO_HEADER="$header" "$HERE/race.sh" "$s" "$@"; then
      failed+=("$s#$rep")
    fi
  done
done

echo
echo "=== median of $REPS rounds (run $RACE_RUN, every run in $RACE_CSV) ==="
awk -F, -v run="$RACE_RUN" -v order="$SCENARIOS" '
  function median(key,   n, i, j, t, a) {
    n = split(vals[key], a, " ")
    for (i = 2; i <= n; i++) { t = a[i]; for (j = i - 1; j >= 1 && a[j] + 0 > t + 0; j--) a[j + 1] = a[j]; a[j + 1] = t }
    return n ? a[int((n + 1) / 2)] : 0
  }
  function row(label, s, metric,   r, d) {
    if (!((s, metric, "redis") in vals) && !((s, metric, "distcache") in vals)) return
    r = median(s SUBSEP metric SUBSEP "redis"); d = median(s SUBSEP metric SUBSEP "distcache")
    printf "%-24s %10.2f %13.2f %8.2fx   %s | %s\n", label, r, d, (d > 0 ? r / d : 0),
      runs[s, metric, "redis"], runs[s, metric, "distcache"]
  }
  $2 == run && ($10 == "wall_s" || $10 == "catchup_s") {
    k = $4 SUBSEP $10 SUBSEP $5
    if (k in vals) { vals[k] = vals[k] " " $11; runs[k] = runs[k] "/" $11 }
    else { vals[k] = $11; runs[k] = $11 }
  }
  END {
    printf "%-24s %10s %13s %9s   %s\n", "scenario", "redis s", "distcache s", "ratio", "runs redis | distcache"
    n = split(order, S, " ")
    for (i = 1; i <= n; i++) {
      row(S[i], S[i], "wall_s")
      if (S[i] == "replication") row("  of which catch-up", S[i], "catchup_s")
    }
  }' "$RACE_CSV"

if [ "${#failed[@]}" -gt 0 ]; then
  echo "failed runs: ${failed[*]}" >&2
  exit 1
fi
