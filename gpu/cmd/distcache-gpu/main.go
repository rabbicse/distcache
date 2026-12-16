// Command distcache-gpu is the GPU helper for DistCache vector sets. The
// server connects to it over a unix socket, mirrors large vector sets into
// device memory and sends it VSIM searches, which it batches per set and runs
// on the GPU (or, with --backend cpu, on the host CPU).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"runtime"
	"syscall"
	"time"

	"github.com/rabbicse/distcache/gpu/internal/backend"
	"github.com/rabbicse/distcache/gpu/internal/helper"
	"github.com/rabbicse/distcache/gpu/internal/store"
)

// main runs the helper and exits with its status.
func main() {
	os.Exit(run(os.Args[1:]))
}

// run parses args, serves until SIGTERM or SIGINT, and returns the exit code.
func run(args []string) int {
	fs := flag.NewFlagSet("distcache-gpu", flag.ContinueOnError)
	socket := fs.String("socket", "", "unix socket path to listen on (required)")
	backendName := fs.String("backend", defaultBackend, "search backend: cuda or cpu")
	memLimit := fs.String("gpu-mem-limit", "", "device memory budget: bytes (3gb, 512mb) or a percentage of free memory (80%); default 90% of free memory, unlimited for the cpu backend")
	batchWait := fs.Duration("batch-wait", 200*time.Microsecond, "how long a batch waits for more searches after its first")
	batchMax := fs.Int("batch-max", 256, "most searches in one batch")
	threads := fs.Int("threads", runtime.GOMAXPROCS(0), "goroutines the cpu backend searches with")
	logLevel := fs.String("log-level", "info", "log level: debug, info, warn or error")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(os.Stderr, "distcache-gpu: unexpected argument %q\n", fs.Arg(0))
		return 2
	}

	var level slog.Level
	if err := level.UnmarshalText([]byte(*logLevel)); err != nil {
		fmt.Fprintf(os.Stderr, "distcache-gpu: bad --log-level %q\n", *logLevel)
		return 2
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))

	if err := checkFlags(*socket, *batchWait, *batchMax, *threads); err != nil {
		log.Error("bad flags", "err", err)
		return 2
	}

	var b backend.Backend
	switch *backendName {
	case "cpu":
		b = backend.NewCPU(*threads)
	case "cuda":
		var err error
		if b, err = newCUDA(); err != nil {
			log.Warn("cuda backend unavailable, using the cpu backend", "err", err)
			b = backend.NewCPU(*threads)
		}
	default:
		log.Error("bad flags", "err", fmt.Errorf("--backend %q: want cuda or cpu", *backendName))
		return 2
	}

	name, cc, total, free := b.Device()
	limit, err := helper.ParseMemLimit(*memLimit, total, free)
	if err != nil {
		log.Error("bad flags", "err", err)
		return 2
	}
	log.Info("device", "backend", b.Name(), "name", name, "compute_capability", cc,
		"mem_total", total, "mem_free", free, "mem_limit", limit)

	st := store.New(b, limit)
	h := helper.New(helper.Config{Socket: *socket, BatchWait: *batchWait, BatchMax: *batchMax}, st, b, log)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	err = h.Serve(ctx)
	st.DropAll()
	if err != nil {
		log.Error("helper stopped", "err", err)
		return 1
	}
	log.Info("helper stopped")
	return 0
}

// checkFlags validates the flags that have no parser of their own.
func checkFlags(socket string, batchWait time.Duration, batchMax, threads int) error {
	switch {
	case socket == "":
		return errors.New("--socket is required")
	case batchWait < 0:
		return errors.New("--batch-wait must not be negative")
	case batchMax < 1:
		return errors.New("--batch-max must be at least 1")
	case threads < 1:
		return errors.New("--threads must be at least 1")
	}
	return nil
}
