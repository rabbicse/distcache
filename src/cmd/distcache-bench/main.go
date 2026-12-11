// Entry point for distcache-bench: flag parsing and wiring to the runner.

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

// main runs realMain and exits non-zero on error.
func main() {
	if err := realMain(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "distcache-bench:", err)
		os.Exit(1)
	}
}

// realMain parses redis-benchmark-compatible flags, runs the benchmark and
// prints results to stdout.
func realMain(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("distcache-bench", flag.ContinueOnError)
	fs.SetOutput(stderr)
	host := fs.String("h", "127.0.0.1", "server hostname")
	port := fs.Int("p", 7390, "server port")
	clients := fs.Int("c", 50, "number of parallel connections")
	requests := fs.Int("n", 100000, "total number of requests per test")
	pipeline := fs.Int("P", 1, "pipeline <numreq> requests")
	dataSize := fs.Int("d", 3, "value size in bytes, for every test that writes or prefills values")
	payloadKind := fs.String("payload", "x", "value bytes: x (repeated, like redis-benchmark), json (JSON-like text) or random (incompressible)")
	tests := fs.String("t", strings.Join(DefaultTests, ","), "comma-separated tests")
	keySpace := fs.Int("r", 0, "use random keys in the range [0, r)")
	spread := fs.Bool("spread", false, "list, set, hash, sorted-set and stream tests use one collection per random key (needs -r) instead of a single shared key")
	quiet := fs.Bool("q", false, "quiet: one line per test")
	csv := fs.Bool("csv", false, "output CSV: test,ops_per_sec,p50_us,p95_us,p99_us")
	duration := fs.Duration("duration", 0, "run each test for this long instead of -n requests")
	nullReplica := fs.Int("null-replica", 0, "attach N replicas that discard the stream and ACK every second, then wait")
	replicaApply := fs.Int("replica-apply", 0, "make the target a replica of a fake master and time how fast it applies N SETs")
	replicaApplyListen := fs.String("replica-apply-listen", "127.0.0.1:0", "listen address of the fake master for --replica-apply")
	snapshotFormat := fs.String("snapshot-format", "auto", "full-sync payload for --replica-apply: auto, dcsnap or rdb")
	protobuf := fs.Bool("protobuf", false, "speak protobuf; -p is the server's protobuf-port (tests: "+strings.Join(protobufTests, ", ")+")")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *protobuf && (*replicaApply > 0 || *nullReplica > 0) {
		return errors.New("--protobuf cannot be used with --replica-apply or --null-replica: replication is RESP only")
	}
	testNames := strings.Split(*tests, ",")
	if *protobuf {
		// The default list has tests protobuf cannot run: unless -t chose,
		// leave the list to Run.
		chosen := false
		fs.Visit(func(f *flag.Flag) { chosen = chosen || f.Name == "t" })
		if !chosen {
			testNames = nil
		}
	}

	if *replicaApply > 0 {
		res, err := RunReplicaApply(ReplicaApplyConfig{
			Addr:     fmt.Sprintf("%s:%d", *host, *port),
			Listen:   *replicaApplyListen,
			Commands: *replicaApply,
			KeySpace: *keySpace,
			DataSize: *dataSize,
			Format:   *snapshotFormat,
		})
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(stdout, "replica-apply,%.2f,%.6f,%d\n", res.CommandsPerSec, res.Seconds, res.Bytes)
		return nil
	}

	if *nullReplica > 0 {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		stats, err := RunNullReplicas(ctx, NullReplicaConfig{
			Addr:     fmt.Sprintf("%s:%d", *host, *port),
			Replicas: *nullReplica,
			Duration: *duration,
		}, stderr)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(stdout, "null-replica,%d\n", stats.Bytes)
		return nil
	}

	results, err := Run(Config{
		Addr:     fmt.Sprintf("%s:%d", *host, *port),
		Clients:  *clients,
		Requests: *requests,
		Pipeline: *pipeline,
		DataSize: *dataSize,
		Payload:  *payloadKind,
		Tests:    testNames,
		KeySpace: *keySpace,
		Spread:   *spread,
		Duration: *duration,
		Protobuf: *protobuf,
	})
	if err != nil {
		return err
	}
	for _, r := range results {
		switch {
		case *csv:
			_, _ = fmt.Fprintf(stdout, "%s,%.2f,%d,%d,%d\n", r.Test, r.OpsPerSec, r.P50.Microseconds(), r.P95.Microseconds(), r.P99.Microseconds())
		case *quiet:
			_, _ = fmt.Fprintf(stdout, "%s: %.2f requests per second, p50=%s\n", strings.ToUpper(r.Test), r.OpsPerSec, r.P50.Round(time.Microsecond))
		default:
			_, _ = fmt.Fprintf(stdout, "====== %s ======\n  %d requests in %.2f seconds\n  %.2f requests per second\n  latency per batch p50=%s p95=%s p99=%s\n\n",
				strings.ToUpper(r.Test), r.Requests, r.Seconds, r.OpsPerSec,
				r.P50.Round(time.Microsecond), r.P95.Round(time.Microsecond), r.P99.Round(time.Microsecond))
		}
	}
	return nil
}
