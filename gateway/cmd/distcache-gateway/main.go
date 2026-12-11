// Command distcache-gateway is an HTTP gateway that lets browsers and
// mobile apps use DistCache through a small JSON API over TLS (HTTP/2 and
// HTTP/1.1; HTTP/3 when compiled in), authorized by bearer tokens that each
// confine a client to a key prefix.
//
//	distcache-gateway --tokens tokens.json --tls-cert cert.pem --tls-key key.pem --upstream 127.0.0.1:7390
//	distcache-gateway --tokens tokens.json --dev-self-signed     # local testing only
//	distcache-gateway gen-token                                  # new token and its hash
//	distcache-gateway hash-token < token.txt                     # hash of an existing token
//
// SIGHUP reloads the token file and the certificate; SIGINT and SIGTERM
// shut down gracefully.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/rabbicse/distcache/gateway/internal/auth"
	"github.com/rabbicse/distcache/gateway/internal/config"
	"github.com/rabbicse/distcache/gateway/internal/gateway"
)

// Version is set at build time with -ldflags "-X main.Version=...".
var Version = "dev"

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) > 0 {
		switch args[0] {
		case "gen-token":
			return genToken()
		case "hash-token":
			return hashToken()
		case "version", "--version", "-version":
			fmt.Println("distcache-gateway", Version)
			return 0
		case "help", "--help", "-help", "-h":
			usage()
			return 0
		}
	}
	cfg, err := config.Load(args, os.Getenv)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			usage()
			return 0
		}
		fmt.Fprintln(os.Stderr, "distcache-gateway:", err)
		fmt.Fprintln(os.Stderr, "run 'distcache-gateway help' for the settings")
		return 2
	}
	log := newLogger(cfg)
	gw, err := gateway.New(cfg, log)
	if err != nil {
		log.Error("startup failed", "err", err)
		return 1
	}

	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	errc := make(chan error, 1)
	go func() { errc <- gw.Serve() }()
	for {
		select {
		case err := <-errc:
			if err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Error("serve failed", "err", err)
				return 1
			}
			return 0
		case sig := <-sigs:
			if sig == syscall.SIGHUP {
				if err := gw.Reload(); err != nil {
					log.Error("reload failed; keeping the previous tokens and certificate", "err", err)
				}
				continue
			}
			log.Info("shutting down", "signal", sig.String())
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			err := gw.Shutdown(ctx)
			cancel()
			if err != nil {
				log.Warn("shutdown", "err", err)
			}
			return 0
		}
	}
}

// newLogger builds the slog logger from log-level and log-format.
func newLogger(cfg *config.Config) *slog.Logger {
	var lvl slog.Level
	_ = lvl.UnmarshalText([]byte(cfg.LogLevel)) // validated by config
	opts := &slog.HandlerOptions{Level: lvl}
	if cfg.LogFormat == "json" {
		return slog.New(slog.NewJSONHandler(os.Stderr, opts))
	}
	return slog.New(slog.NewTextHandler(os.Stderr, opts))
}

// genToken prints a new token, its hash and a token file entry to start
// from. The token is shown once; only the hash goes in the token file.
func genToken() int {
	tok, hash := auth.NewToken()
	entry, _ := json.MarshalIndent(auth.Entry{
		Name:          "CHANGE-ME",
		SHA256:        hash,
		Subject:       "CHANGE-ME",
		KeyPrefix:     "app:{sub}:",
		ChannelPrefix: "app:{sub}:",
		Ops:           []string{"read", "write", "publish", "subscribe"},
		Rate:          20,
		Burst:         40,
	}, "", "  ")
	fmt.Printf("token:  %s\nsha256: %s\n\ntoken file entry (put it in \"tokens\": [...]):\n%s\n", tok, hash, entry)
	return 0
}

// hashToken reads a token from the first line of standard input and prints
// its SHA-256.
func hashToken() int {
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	tok := strings.TrimSpace(line)
	if tok == "" {
		if err != nil {
			fmt.Fprintln(os.Stderr, "distcache-gateway hash-token: read a token from standard input:", err)
		} else {
			fmt.Fprintln(os.Stderr, "distcache-gateway hash-token: empty token")
		}
		return 2
	}
	fmt.Println(auth.HashToken(tok))
	return 0
}

func usage() {
	fmt.Fprintf(os.Stderr, `distcache-gateway %s: HTTP gateway to DistCache for browsers and mobile apps

usage:
  distcache-gateway [--config file] [settings]
  distcache-gateway gen-token     print a new token, its sha256 and a token file entry
  distcache-gateway hash-token    print the sha256 of a token read from standard input
  distcache-gateway version

Settings (flags; also "name value" lines in --config, and DISTCACHE_GATEWAY_<NAME> variables):
`, Version)
	config.Usage(os.Stderr)
	fmt.Fprintln(os.Stderr, `
The upstream password comes from upstream-password-file, DISTCACHE_GATEWAY_UPSTREAM_PASSWORD
or /run/secrets/distcache_password. SIGHUP reloads the tokens and the certificate.`)
}
