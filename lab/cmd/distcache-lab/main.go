// Command distcache-lab is Bench Lab: a web app that starts Redis and
// DistCache side by side in Docker, runs the same workload against each, and
// stores the results so anyone can reproduce and compare them.
//
//	distcache-lab serve [--listen 127.0.0.1:7480] [--data ./lab-data] ...
//	distcache-lab load vector --addr host:port [--dataset dir|synthetic] [--replicas a,b] ...
//	distcache-lab load kv --primary host:port --replicas a,b -- redis-benchmark ...
//	distcache-lab truth --dir /data/<name> [--n N] [--queries 1000] [--k 100] [--workers n] [--metric m]
//	distcache-lab version
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"syscall"
	"time"

	"github.com/rabbicse/distcache/lab/internal/app"
	"github.com/rabbicse/distcache/lab/internal/config"
	"github.com/rabbicse/distcache/lab/internal/datasets"
	"github.com/rabbicse/distcache/lab/internal/rbench"
	labrun "github.com/rabbicse/distcache/lab/internal/run"
	"github.com/rabbicse/distcache/lab/internal/vector"
)

// Version and GitCommit are set at build time with
// -ldflags "-X main.Version=... -X main.GitCommit=...".
var (
	Version   = "dev"
	GitCommit = ""
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run dispatches the subcommand in args and returns the exit code.
func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		usage(stderr)
		return 2
	}
	switch args[0] {
	case "serve":
		return serve(args[1:], stdout, stderr)
	case "truth":
		return truth(args[1:], stdout, stderr)
	case "load":
		return load(args[1:], stdout, stderr)
	case "version", "--version", "-version":
		fmt.Fprintf(stdout, "distcache-lab %s %s\n", Version, GitCommit)
		return 0
	case "help", "--help", "-help", "-h":
		usage(stdout)
		return 0
	default:
		fmt.Fprintf(stderr, "distcache-lab: unknown command %q\n", args[0])
		usage(stderr)
		return 2
	}
}

// serve runs the web UI: it resolves the password (generating one for a
// non-loopback listen address without one), connects to Docker, removes
// what a previous lab process left behind, and serves until interrupted.
// On SIGINT or SIGTERM it cancels the active run and waits (up to 25s) for
// it to remove its servers before it stops serving.
// Without a usable Docker socket it still serves, with every page saying
// Docker is unavailable and runs disabled. A password is never logged, only
// the path of a generated one.
func serve(args []string, stdout, stderr io.Writer) int {
	cfg, err := config.Parse(args, os.Getenv)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			usage(stdout)
			return 0
		}
		fmt.Fprintln(stderr, "distcache-lab:", err)
		return 2
	}
	logger := log.New(stderr, "distcache-lab: ", log.LstdFlags)

	lab, err := app.New(cfg, labrun.BuildInfo{Version: Version, GitCommit: GitCommit}, logger)
	if err != nil {
		logger.Println(err)
		return 1
	}
	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           lab.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ErrorLog:          logger,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	logger.Printf("listening on http://%s", cfg.Listen)
	select {
	case err := <-errc:
		logger.Println(err)
		return 1
	case <-ctx.Done():
	}
	// Cancel the active run and let it remove its containers before the
	// process exits; the pages keep being served meanwhile, so its live
	// page sees it end.
	logger.Println("shutting down: cancelling the active run, if any")
	rctx, rcancel := context.WithTimeout(context.Background(), runShutdownTimeout)
	if err := lab.Scheduler.Shutdown(rctx); err != nil {
		logger.Printf("the active run did not finish removing its servers within %s: %v", runShutdownTimeout, err)
	}
	rcancel()
	// Event streams stay open until their client leaves, so shutdown waits
	// only a moment before closing them.
	sctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(sctx); err != nil {
		srv.Close()
	}
	return 0
}

// Shutdown timeouts of serve. Together they stay under the 30s
// stop_grace_period of deploy/lab/compose.yaml, so compose does not kill
// the lab while a run is removing its servers.
const (
	// runShutdownTimeout bounds cancelling the active run and waiting for
	// it to remove its servers.
	runShutdownTimeout = 25 * time.Second
	// shutdownTimeout is how long open requests get to finish when serve
	// exits.
	shutdownTimeout = 3 * time.Second
)

// truth computes the exact cosine ground truth of a prepared dataset and
// records it in the dataset's manifest.
func truth(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("truth", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dir := fs.String("dir", "", "dataset directory with base.fvecs and query.fvecs")
	n := fs.Int("n", 0, "base vectors to use, the first ones (0 = all)")
	queries := fs.Int("queries", 1000, "queries to use, the first ones")
	k := fs.Int("k", 100, "neighbours per query")
	workers := fs.Int("workers", runtime.NumCPU(), "goroutines computing the truth")
	metric := fs.String("metric", "", `metric of the shipped ground truth ("angular" records the agreement with it); default from the catalog`)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *dir == "" || fs.NArg() > 0 {
		fmt.Fprintln(stderr, "distcache-lab truth: --dir is required and takes no arguments")
		return 2
	}
	tf, err := datasets.RunTruth(datasets.TruthOptions{
		Dir: *dir, N: *n, Queries: *queries, K: *k, Source: datasets.CPUTruth(*workers), Metric: *metric,
	})
	if err != nil {
		fmt.Fprintln(stderr, "distcache-lab:", err)
		return 1
	}
	fmt.Fprintf(stdout, "wrote %s: n=%d queries=%d k=%d", tf.File, tf.N, tf.Queries, tf.K)
	if tf.ShippedAgreement != 0 {
		fmt.Fprintf(stdout, " shipped-agreement@%d=%g", datasets.AgreementK, tf.ShippedAgreement)
	}
	fmt.Fprintln(stdout)
	return 0
}

// load runs a load engine inside a load container; its messages go to
// stdout as JSON lines (after redis-benchmark's CSV for kv).
func load(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		switch args[0] {
		case "vector":
			return vector.Command(args[1:], stdout, stderr)
		case "kv":
			return rbench.Command(args[1:], stdout, stderr)
		}
	}
	fmt.Fprintln(stderr, "distcache-lab load: want a workload: vector or kv")
	return 2
}

// usage writes the command summary to w.
func usage(w io.Writer) {
	fmt.Fprint(w, `usage: distcache-lab <command> [flags]

commands:
  serve     run the web UI
            --listen host:port     (DISTCACHE_LAB_LISTEN, default 127.0.0.1:7480)
            --data dir             (DISTCACHE_LAB_DATA, default ./lab-data)
            --docker-socket path   (DISTCACHE_LAB_DOCKER_SOCKET, default /var/run/docker.sock)
            --bin-dir dir          (DISTCACHE_LAB_BIN_DIR, default /usr/local/lib/distcache-lab)
            --redis-image image    (DISTCACHE_LAB_REDIS_IMAGE, default redis:8.12.2)
            --server-cpus set      (DISTCACHE_LAB_SERVER_CPUS, default 0-3)
            --load-cpus set        (DISTCACHE_LAB_LOAD_CPUS, default 4-7)
            --password-file path   (DISTCACHE_LAB_PASSWORD_FILE; or DISTCACHE_LAB_PASSWORD)
  load vector  run the vector workload, writing JSON lines to stdout
            --addr host:port       server address (required)
            --key key              vector set key (default lab-vectors)
            --dataset dir          dataset directory or "synthetic" (default)
            --n N --dims D --seed S   vectors, synthetic dimensions and seed
            --k K --quant Q8|BIN|NOQUANT --m M --ef-build E --ef-search E
            --loaders L --clients 1,8,50 --duration 10s --recall-queries 1000
            --replicas a,b         replicas whose catch-up after the ingest is measured
  load kv   run redis-benchmark, then measure the replicas' catch-up
            --primary host:port --replicas a,b [--timeout 60s] -- redis-benchmark args...
  truth     compute exact cosine ground truth for a prepared dataset
            --dir dir              dataset directory (base.fvecs, query.fvecs)
            --n N                  base vectors, the first N (default 0 = all)
            --queries Q            queries, the first Q (default 1000)
            --k K                  neighbours per query (default 100)
            --workers W            goroutines (default one per CPU)
            --metric M             shipped truth's metric; "angular" records agreement (default from the catalog)
  version   print the version and git commit
`)
}
