//go:build load

// Package load is DistCache's load-test suite. Unlike the micro-benchmarks
// (src/cmd/distcache-bench, scripts/bench-compare.sh) it does not hunt for the
// highest number: it runs sustained concurrent workloads for a fixed duration
// and checks that the server stays correct (zero errors, exact invariants) and
// responsive (bounded latency), while reporting throughput and latency
// percentiles.
//
// Every file carries the "load" build tag, so a plain "go test ./..." skips the
// suite. Run it with:
//
//	go test -tags load -count=1 ./src/test/load/...
//	LOAD_DURATION=2s go test -tags load -race -count=1 ./src/test/load/...
//	LOAD_ADDR=127.0.0.1:7390 go test -tags load -count=1 -v ./src/test/load/...
//
// Without LOAD_ADDR each scenario boots a fresh in-process DistCache. The load
// generator then shares the CPU with the server, so in-process numbers
// understate what the server can do; use LOAD_ADDR against a separate process
// for realistic figures. The suite is server-agnostic and also runs against a
// real Redis.
//
// Environment variables:
//
//	LOAD_ADDR      host:port of an already running server (DistCache or Redis).
//	               Unset: boot an in-process server per scenario.
//	LOAD_PASSWORD  if set, AUTH <password> is sent on every connection.
//	LOAD_DURATION  duration of each scenario's load phase (default 5s).
//	LOAD_CLIENTS   concurrent client connections (default 50).
//	LOAD_PIPELINE  pipeline depth for the pipelined scenario (default 16).
//	LOAD_P99_MAX   if set (e.g. 50ms), a scenario whose p99 latency exceeds it
//	               fails. Unset: latency is reported only.
//	LOAD_REPORT    if set, a JSON array with one result per scenario (name,
//	               clients, duration_sec, ops, ops_per_sec, errors, p50_us,
//	               p95_us, p99_us, max_us) is written to this path.
//
// Safety on shared servers: with LOAD_ADDR every scenario uses a unique random
// key prefix ("load:<random>:"), removes its keys when done (SCAN MATCH +
// UNLINK), and never issues FLUSHALL, FLUSHDB, CONFIG SET, SHUTDOWN or DEBUG.
// The eviction scenario needs CONFIG SET and therefore runs in-process only.
//
// All network operations carry deadlines and each scenario has a watchdog, so
// a hung server fails a test instead of hanging the run. Latency is measured
// per round trip (per batch in the pipelined scenario, per connect/close cycle
// in the churn scenario).
package load
