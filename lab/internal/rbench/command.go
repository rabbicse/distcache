// The "load kv" subcommand: redis-benchmark run as a child of the lab's
// binary inside the load container, so the replicas' catch-up is measured
// over RESP the moment redis-benchmark's writes end, from the run's
// network, instead of through docker exec after the container is gone.

package rbench

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"

	"github.com/rabbicse/distcache/lab/internal/loadproto"
	"github.com/rabbicse/distcache/lab/internal/repl"
)

// WrapArgs returns the load command that runs bench (a redis-benchmark
// command line, program first) and then measures the catch-up of replicas
// (host:port each) with primary (host:port).
func WrapArgs(primary string, replicas []string, bench []string) []string {
	args := []string{"distcache-lab", "load", "kv", "--primary", primary, "--replicas", strings.Join(replicas, ","), "--"}
	return append(args, bench...)
}

// Command is the "load kv" subcommand: it connects to the primary and the
// replicas, runs the redis-benchmark command after "--" with its standard
// output and error passed through unchanged, and as soon as it exits waits
// for the replicas to catch up (package repl), timing from the exit. It
// then writes one loadproto line, a result of phase catchup with
// CatchUpMs, after the CSV. It returns the exit code: 2 for bad arguments,
// 1 after a failure (the error on stderr, and as an error message on
// stdout once redis-benchmark has run), else 0.
func Command(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("load kv", flag.ContinueOnError)
	fs.SetOutput(stderr)
	primary := fs.String("primary", "", "primary host:port")
	replicas := fs.String("replicas", "", "comma-separated replica host:port list")
	timeout := fs.Duration("timeout", repl.DefaultTimeout, "how long the replicas may take to catch up")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	var addrs []string
	for a := range strings.SplitSeq(*replicas, ",") {
		if a = strings.TrimSpace(a); a != "" {
			addrs = append(addrs, a)
		}
	}
	bench := fs.Args()
	if *primary == "" || len(addrs) == 0 || len(bench) == 0 {
		fmt.Fprintln(stderr, "distcache-lab load kv: --primary, --replicas and a command after -- are required")
		return 2
	}

	w, err := repl.Dial(*primary, addrs)
	if err != nil {
		fmt.Fprintln(stderr, "distcache-lab load kv:", err)
		return 1
	}
	defer w.Close()
	cmd := exec.Command(bench[0], bench[1:]...)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	err = cmd.Run()
	ended := time.Now()
	if err != nil {
		fmt.Fprintf(stderr, "distcache-lab load kv: %s: %v\n", bench[0], err)
		return 1
	}
	took, err := w.Wait(context.Background(), ended, repl.DefaultPoll, *timeout)
	if err != nil {
		fmt.Fprintln(stderr, "distcache-lab load kv:", err)
		_ = loadproto.Encode(stdout, loadproto.Message{Type: loadproto.TypeError, Err: err.Error()})
		return 1
	}
	_ = loadproto.Encode(stdout, loadproto.Message{
		Type: loadproto.TypeResult, Phase: loadproto.PhaseCatchUp,
		CatchUpMs: float64(took) / float64(time.Millisecond),
	})
	return 0
}

// SplitOutput separates the output of a load kv command: lines starting
// with '{' are loadproto messages, passed to fn in order, and every other
// line is redis-benchmark's own output, returned for ParseCSV.
func SplitOutput(out string, fn func(loadproto.Message) error) (csv string, err error) {
	var b strings.Builder
	for line := range strings.Lines(out) {
		if strings.HasPrefix(line, "{") {
			if err := loadproto.Decode(strings.NewReader(line), fn); err != nil {
				return "", err
			}
			continue
		}
		b.WriteString(line)
	}
	return b.String(), nil
}
