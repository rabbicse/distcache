// Command distcache-server runs a DistCache node.
//
// Usage mirrors redis-server:
//
//	distcache-server [/path/to/distcache.conf] [--port 7390] [--appendonly yes] ...
package main

import (
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"runtime"
	"sync"
	"syscall"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/gcfloor"
	"github.com/rabbicse/distcache/src/internal/logger"
	"github.com/rabbicse/distcache/src/internal/server"
	"github.com/rabbicse/distcache/src/internal/web"
)

func main() {
	args := os.Args[1:]
	if len(args) == 1 && (args[0] == "-v" || args[0] == "--version") {
		fmt.Printf("DistCache server v=%s redis-compat=%s go=%s\n", server.Version, server.RedisVersion, runtime.Version())
		return
	}
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		fmt.Println("Usage: distcache-server [/path/to/distcache.conf] [--<option> <value> ...]")
		fmt.Println("Examples:")
		fmt.Println("  distcache-server --port 6380 --appendonly yes")
		fmt.Println("  distcache-server /etc/distcache.conf --maxmemory 2gb --maxmemory-policy allkeys-lru")
		return
	}
	cfg := config.Default()
	err := cfg.ParseArgsEnv(args, os.LookupEnv)
	unsetSecretEnv()
	if err != nil {
		fmt.Fprintln(os.Stderr, "*** FATAL CONFIG ERROR ***")
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := cfg.Validate(); err != nil {
		fmt.Fprintln(os.Stderr, "*** FATAL CONFIG ERROR ***")
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	log, closer, err := logger.New(cfg.LogLevel, cfg.LogFile, false)
	if err != nil {
		fmt.Fprintln(os.Stderr, "cannot open log file:", err)
		os.Exit(1)
	}
	defer func() { _ = closer.Close() }() // best-effort: read-only or teardown
	logStartupNotes(log, cfg.StartupNotes())
	// threads 0 leaves Go's automatic sizing (affinity mask, cgroup limit).
	cfg.ApplyThreads()
	log.Info(fmt.Sprintf("running with %d threads (threads %d, 0 = automatic)", runtime.GOMAXPROCS(0), cfg.Threads()))
	// An explicit GOGC is the operator's own tuning and is left alone.
	if os.Getenv("GOGC") == "" {
		// The memory limit is read once: gc-heap-floor auto sizes from it.
		limit := gcfloor.MemoryLimit()
		defer gcfloor.StartPolicy(gcfloor.Policy{
			Floor: cfg.GCHeapFloor.Load, MaxMemory: cfg.MaxMemory.Load, Limit: limit,
		})()
		log.Info(fmt.Sprintf("gc-heap-floor %s (memory limit %d MB, auto headroom %d MB)",
			cfg.GCHeapFloorString(), limit>>20, gcfloor.AutoBase(cfg.MaxMemory.Load(), limit)>>20))
	}
	srv := server.New(cfg, log)
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	var (
		consoleMu sync.Mutex
		console   *web.Console
	)
	go func() {
		s := <-sig
		log.Info("received signal, scheduling shutdown", "signal", s.String())
		consoleMu.Lock()
		if console != nil {
			_ = console.Close() // best-effort: the server shutdown follows
		}
		consoleMu.Unlock()
		save := len(cfg.Save) > 0 && !cfg.AppendOnly.Load()
		_ = srv.Shutdown(save)
	}()
	go func() {
		<-srv.Ready()
		c := startConsole(cfg, srv, log)
		consoleMu.Lock()
		console = c
		consoleMu.Unlock()
	}()
	if err := srv.Start(); err != nil {
		log.Error("server error", "err", err)
		os.Exit(1)
	}
}

// unsetSecretEnv removes the secret environment variables and their _FILE
// forms, so nothing the server starts inherits them.
func unsetSecretEnv() {
	for _, name := range config.SecretEnvVars {
		_ = os.Unsetenv(name)           // best-effort: the variable may be absent
		_ = os.Unsetenv(name + "_FILE") // best-effort: the variable may be absent
	}
}

// logStartupNotes logs what config parsing noted about credential sources:
// the command-line password warning at warning level, the rest at notice.
func logStartupNotes(log *slog.Logger, notes []string) {
	for _, n := range notes {
		if config.IsWarningNote(n) {
			log.Warn(n)
		} else {
			log.Info(n)
		}
	}
}

// startConsole starts the web console once the server is ready. A console
// that cannot start is logged and skipped; it never stops the server. It
// returns nil when the console is off.
func startConsole(cfg *config.Config, srv *server.Server, log *slog.Logger) *web.Console {
	if cfg.WebPort == 0 {
		return nil
	}
	if cfg.WebPortCollides() {
		log.Warn(fmt.Sprintf("web console disabled: port %d is also the Redis port; set --web-port to another port", cfg.WebPort))
		return nil
	}
	console, err := web.New(web.Options{Server: srv, Config: cfg, Log: log})
	if err == nil {
		err = console.Start()
	}
	if err != nil {
		log.Warn(fmt.Sprintf("web console disabled: %v", err))
		return nil
	}
	log.Info(fmt.Sprintf("web console at %s://%s", console.Scheme(), console.Addr()))
	return console
}
