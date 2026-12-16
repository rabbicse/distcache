// Command distcache-lab is Bench Lab: a web app that starts Redis and
// DistCache side by side in Docker, runs the same workload against each, and
// stores the results so anyone can reproduce and compare them.
//
//	distcache-lab serve [--listen 127.0.0.1:7480] [--data ./lab-data] ...
//	distcache-lab version
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/rabbicse/distcache/lab/internal/config"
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

// serve parses the configuration and reports the listen address. The web UI
// is added by later work.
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
	fmt.Fprintln(stdout, "distcache-lab listening on", cfg.Listen)
	return 0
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
  version   print the version and git commit
`)
}
