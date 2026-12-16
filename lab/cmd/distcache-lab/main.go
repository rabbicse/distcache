// Command distcache-lab is Bench Lab: a web app that starts Redis and
// DistCache side by side in Docker, runs the same workload against each, and
// stores the results so anyone can reproduce and compare them.
//
//	distcache-lab serve [--listen 127.0.0.1:7480] [--data ./lab-data] ...
//	distcache-lab load vector --addr host:port [--dataset dir|synthetic] ...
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

	"github.com/rabbicse/distcache/lab/internal/auth"
	"github.com/rabbicse/distcache/lab/internal/config"
	"github.com/rabbicse/distcache/lab/internal/datasets"
	"github.com/rabbicse/distcache/lab/internal/deploy"
	"github.com/rabbicse/distcache/lab/internal/docker"
	labrun "github.com/rabbicse/distcache/lab/internal/run"
	"github.com/rabbicse/distcache/lab/internal/vector"
	"github.com/rabbicse/distcache/lab/internal/web"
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

	generated, err := auth.EnsurePassword(&cfg)
	if err != nil {
		logger.Println(err)
		return 1
	}
	if generated != "" {
		logger.Printf("the login password is in %s", generated)
	}

	store, err := labrun.OpenStore(cfg.DataDir)
	if err != nil {
		logger.Println(err)
		return 1
	}

	// A nil interface, not a nil *deploy.Docker, when Docker is
	// unavailable: the scheduler and the UI test for nil.
	var (
		deployer deploy.Deployer
		preparer deploy.Preparer
	)
	client := docker.New(cfg.DockerSocket)
	vctx, cancel := context.WithTimeout(context.Background(), dockerProbeTimeout)
	_, dockerErr := client.Negotiate(vctx)
	cancel()
	if dockerErr != nil {
		logger.Printf("Docker unavailable at %s: %v; serving without runs", cfg.DockerSocket, dockerErr)
	} else {
		d := deploy.NewDocker(client, cfg)
		deployer, preparer = d, d
	}

	sched := labrun.NewScheduler(deployer, preparer, store, cfg, labrun.BuildInfo{Version: Version, GitCommit: GitCommit}, nil)
	rctx, cancel := context.WithTimeout(context.Background(), recoverTimeout)
	if err := sched.Recover(rctx); err != nil {
		logger.Printf("recovering after the last run: %v", err)
	}
	cancel()

	guard := &auth.Guard{Password: cfg.Password, Sessions: auth.NewSessions(nil), Loopback: cfg.Loopback()}
	srv := &http.Server{
		Addr: cfg.Listen,
		Handler: web.New(web.Deps{
			Guard:     guard,
			Scheduler: sched,
			Store:     store,
			Deployer:  deployer,
			DockerErr: dockerErr,
			Config:    cfg,
			Version:   Version,
		}),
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
	// Event streams stay open until their client leaves, so shutdown waits
	// only a moment before closing them.
	sctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(sctx); err != nil {
		srv.Close()
	}
	return 0
}

// Timeouts of serve.
const (
	// dockerProbeTimeout bounds the first call to the Docker socket.
	dockerProbeTimeout = 5 * time.Second
	// recoverTimeout bounds removing what a previous lab process left.
	recoverTimeout = 2 * time.Minute
	// shutdownTimeout is how long open requests get to finish on exit.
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
// stdout as JSON lines.
func load(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "vector" {
		fmt.Fprintln(stderr, "distcache-lab load: want a workload: vector")
		return 2
	}
	return vector.Command(args[1:], stdout, stderr)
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
            --redis-image image    (DISTCACHE_LAB_REDIS_IMAGE, default redis:8.4)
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
