// Command benchreport turns what DistCache's benchmark scripts print into a
// Markdown report with SVG bar charts that GitHub shows without any script.
//
//	go run ./src/cmd/benchreport -o bench/report run1.txt [run2.txt ...]
//
// It reads, from files or standard input ("-"):
//
//   - the table scripts/bench-compare.sh prints, and the per-run CSV it
//     writes when BENCH_CSV names a file (preferred: full precision and the
//     machine it ran on);
//   - the output of scripts/bench-cluster.sh (the lines after "raw:");
//   - the table of scripts/bench-slow-command.sh;
//   - the result files of scripts/bench.sh (make bench), and Markdown files
//     that paste any of the above under headings, such as bench/results/*.md.
//
// The same table found in several inputs (same kind and title) is pooled,
// so three runs of a script that has no REPS setting give medians of three.
// It writes report.md and one chart-NN-<unit>.svg per section and unit into
// the output directory. Standard library only, like the rest of the module.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// main runs run and exits non-zero on error.
func main() {
	if err := run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "benchreport:", err)
		os.Exit(1)
	}
}

// run parses the flags, reads every input and writes the report.
func run(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("benchreport", flag.ContinueOnError)
	fs.SetOutput(stderr)
	out := fs.String("o", "bench-report", "output directory for report.md and the charts")
	title := fs.String("title", "DistCache benchmark report", "report title")
	baseline := fs.String("baseline", "", "variant the verdicts compare against (default: redis-io, else redis, else the first other variant)")
	level := fs.Float64("level", 0.02, "differences within this fraction, or within the spread of the runs, count as level")
	noisy := fs.Float64("noisy", 0.05, "mark rows whose runs spread by more than this fraction of the median")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(stderr, "usage: benchreport [flags] file... (- for standard input)")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() == 0 {
		fs.Usage()
		return errors.New("no input files")
	}

	rep := &Report{Title: *title}
	var inputs []string
	for _, name := range fs.Args() {
		source := filepath.Base(name)
		if name == "-" {
			source = "stdin"
			if err := rep.parse(source, stdin); err != nil {
				return fmt.Errorf("standard input: %w", err)
			}
		} else if err := parseFile(rep, name, source); err != nil {
			return err
		}
		inputs = append(inputs, source)
	}
	if len(rep.Sections) == 0 {
		return errors.New("no benchmark tables found in the input")
	}

	md, charts := rep.render(renderOptions{Baseline: *baseline, Level: *level, Noisy: *noisy, Inputs: inputs})
	if err := os.MkdirAll(*out, 0o755); err != nil {
		return err
	}
	for _, c := range charts {
		if err := os.WriteFile(filepath.Join(*out, c.Name), c.SVG, 0o644); err != nil {
			return err
		}
	}
	path := filepath.Join(*out, "report.md")
	if err := os.WriteFile(path, md, 0o644); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(stdout, "wrote %s and %d charts\n", path, len(charts))
	return nil
}

// parseFile reads one input file into the report.
func parseFile(rep *Report, name, source string) error {
	f, err := os.Open(name)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if err := rep.parse(source, f); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}
