// Command distcache-cli is the DistCache command-line client. It behaves
// like redis-cli 8.4 for everything DistCache supports; see
// docs/guides/04-cli.md. This file only wires the process (arguments,
// standard streams, terminal detection, Ctrl-C) to internal/cli.
package main

import (
	"os"
	"os/signal"

	"github.com/rabbicse/distcache/src/internal/cli"
	"github.com/rabbicse/distcache/src/internal/term"
)

// main runs the client and exits with its status.
func main() {
	os.Exit(cli.Main(os.Args[1:], cli.Env{
		Stdin:            os.Stdin,
		Stdout:           os.Stdout,
		Stderr:           os.Stderr,
		Getenv:           os.Getenv,
		StdinIsTerminal:  term.IsTerminal(os.Stdin.Fd()),
		StdoutIsTerminal: term.IsTerminal(os.Stdout.Fd()),
		CatchInterrupts: func() <-chan os.Signal {
			ch := make(chan os.Signal, 1)
			signal.Notify(ch, os.Interrupt)
			return ch
		},
	}))
}
