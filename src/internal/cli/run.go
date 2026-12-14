// The program flow: parse the command line, pick the mode (a tool, a
// one-shot command or the interactive prompt) and run it, returning the
// process exit status.

package cli

import (
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/rabbicse/distcache/src/internal/resp"
	"github.com/rabbicse/distcache/src/internal/term"
)

// Env is the process environment Main runs in; tests substitute pipes and
// buffers.
type Env struct {
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
	// Getenv reads environment variables (os.Getenv in the real program).
	Getenv func(string) string
	// StdinIsTerminal and StdoutIsTerminal select interactive editing and
	// the default output mode.
	StdinIsTerminal  bool
	StdoutIsTerminal bool
	// CatchInterrupts, when set, is called on entering interactive mode
	// and returns the channel that delivers Ctrl-C (SIGINT) from then on.
	// Elsewhere Ctrl-C keeps its default effect of ending the program.
	CatchInterrupts func() <-chan os.Signal
}

// CLI is one run of distcache-cli.
type CLI struct {
	opts   *Options
	env    Env
	conn   *Conn
	format *Formatter
	help   *HelpIndex
	// interrupts delivers Ctrl-C in interactive mode; nil elsewhere.
	interrupts <-chan os.Signal
}

// authWarning is printed when a password is given on the command line.
const authWarning = "Warning: Using a password with '-a' or '-u' option on the command line interface may not be safe."

// Main runs distcache-cli with args (without the program name) and returns
// the exit status.
func Main(args []string, env Env) int {
	if env.Getenv == nil {
		env.Getenv = func(string) string { return "" }
	}
	opts, err := ParseArgs(args, env.Getenv, env.StdoutIsTerminal)
	if err != nil {
		_, _ = fmt.Fprintln(env.Stderr, err)
		return 1
	}
	if opts.ShowHelp {
		writeUsage(env.Stdout)
		return 0
	}
	if opts.ShowVersion {
		_, _ = fmt.Fprintf(env.Stdout, "distcache-cli %s\n", Version)
		return 0
	}
	c := &CLI{opts: opts, env: env, format: NewFormatter(opts.Output)}
	c.format.BulkDelimiter, c.format.ReplyDelimiter = opts.BulkDelimiter, opts.ReplyDelimiter

	if opts.IntrinsicLatency > 0 {
		return c.intrinsicLatency(time.Duration(opts.IntrinsicLatency) * time.Second)
	}
	if opts.PasswordOnCommandLine && !opts.NoAuthWarning {
		_, _ = fmt.Fprintln(env.Stderr, authWarning)
	}
	if opts.AskPassword {
		pw, err := c.askPassword()
		if err != nil {
			return 1
		}
		opts.Password, opts.HasPassword = pw, true
	}
	c.conn = NewConn(opts, env.Stderr)

	switch {
	case opts.ClusterManager.Name != "":
		return c.clusterManagerMode()
	case opts.LDB:
		return c.ldb()
	case opts.RDBFile != "" || opts.FunctionsRDBFile != "":
		return c.getRDB()
	case opts.Latency:
		return c.withConnection(c.latency)
	case opts.Pipe:
		return c.withConnection(c.pipe)
	case opts.BigKeys, opts.MemKeys:
		return c.withConnection(c.findBigKeys)
	case opts.KeyStats:
		return c.withConnection(c.keyStats)
	case opts.Stat:
		return c.withConnection(c.stat)
	case opts.HotKeys:
		return c.withConnection(c.hotKeys)
	case opts.Scan:
		return c.withConnection(c.scan)
	case opts.LRUTest:
		return c.withConnection(c.lruTest)
	case opts.Replica:
		return c.replica()
	case len(opts.Command) == 0 && opts.EvalFile == "":
		return c.interactive()
	}
	return c.oneShot()
}

// withConnection connects, reporting a failure, and then runs tool.
func (c *CLI) withConnection(tool func() int) int {
	if err := c.conn.Connect(); err != nil {
		_, _ = fmt.Fprintln(c.env.Stderr, err)
		return 1
	}
	defer c.conn.Close()
	return tool()
}

// askPassword prompts on stdin with the input masked by '*'.
func (c *CLI) askPassword() (string, error) {
	if f, ok := c.env.Stdin.(*os.File); ok && c.env.StdinIsTerminal {
		lr := term.NewLineReader(f, stdoutFile(c.env.Stdout))
		lr.Editor.Mask = true
		return lr.ReadLine("Please input password: ")
	}
	_, _ = fmt.Fprint(c.env.Stdout, "Please input password: ")
	var sb strings.Builder
	buf := make([]byte, 1)
	for {
		n, err := c.env.Stdin.Read(buf)
		if n == 1 && buf[0] != '\n' {
			sb.WriteByte(buf[0])
			continue
		}
		if n == 1 || err != nil {
			_, _ = fmt.Fprintln(c.env.Stdout)
			return strings.TrimRight(sb.String(), "\r"), nil
		}
	}
}

// stdoutFile returns w as a file for terminal output, or os.Stdout.
func stdoutFile(w io.Writer) *os.File {
	if f, ok := w.(*os.File); ok {
		return f
	}
	return os.Stdout
}

// oneShot runs the command from the command line (or --eval), honouring
// -r, -i, -x, -X and -e.
func (c *CLI) oneShot() int {
	args, status := c.commandArgs()
	if status != 0 {
		return status
	}
	if err := c.conn.Connect(); err != nil {
		_, _ = fmt.Fprintln(c.env.Stderr, err)
		return 1
	}
	defer c.conn.Close()
	status, err := c.runRepeated(args, c.opts.Repeat, false)
	if err != nil {
		_, _ = fmt.Fprintf(c.env.Stderr, "Error: %s\n", describeNetError(err))
		return 1
	}
	return status
}

// commandArgs builds the command to send: the --eval script call or the
// command words, with stdin substituted for -x or -X.
func (c *CLI) commandArgs() ([]string, int) {
	args := append([]string(nil), c.opts.Command...)
	if c.opts.EvalFile != "" {
		script, err := os.ReadFile(c.opts.EvalFile)
		if err != nil {
			_, _ = fmt.Fprintf(c.env.Stderr, "Can't open file '%s': %s\n", c.opts.EvalFile, describeNetError(err))
			return nil, 1
		}
		args = evalArgs(string(script), args)
	}
	if c.opts.StdinLastArg || c.opts.StdinTag != "" {
		data, err := io.ReadAll(c.env.Stdin)
		if err != nil {
			_, _ = fmt.Fprintf(c.env.Stderr, "Reading from standard input failed: %s\n", err)
			return nil, 1
		}
		if c.opts.StdinTag != "" {
			found := false
			for i, a := range args {
				if a == c.opts.StdinTag {
					args[i], found = string(data), true
					break
				}
			}
			if !found {
				_, _ = fmt.Fprintf(c.env.Stderr, "Could not find the -X tag '%s' in the command arguments.\n", c.opts.StdinTag)
				return nil, 1
			}
		} else {
			args = append(args, string(data))
		}
	}
	return args, 0
}

// evalArgs turns "--eval file key1 key2 , arg1 arg2" into an EVAL call.
func evalArgs(script string, words []string) []string {
	keys, argv := words, []string(nil)
	for i, w := range words {
		if w == "," {
			keys, argv = words[:i], words[i+1:]
			break
		}
	}
	out := []string{"EVAL", script, fmt.Sprint(len(keys))}
	out = append(out, keys...)
	return append(out, argv...)
}

// runRepeated sends args repeat times (forever when negative), waiting
// -i between runs, and prints the replies. It returns the exit status
// (1 when -e saw an error reply) or an I/O error.
func (c *CLI) runRepeated(args []string, repeat int64, interactive bool) (int, error) {
	for i := int64(0); repeat < 0 || i < repeat; i++ {
		if i > 0 && c.opts.Interval > 0 {
			time.Sleep(c.opts.Interval)
		}
		status, err := c.runOnce(args, interactive)
		if err != nil || status != 0 {
			return status, err
		}
	}
	return 0, nil
}

// streamingCommands keep the connection busy delivering messages after
// their first reply; distcache-cli prints them until Ctrl-C.
var streamingCommands = map[string]bool{
	"subscribe": true, "psubscribe": true, "ssubscribe": true, "monitor": true,
}

// pubsubReplies are the commands whose replies arrive as RESP3 pushes.
var pubsubReplies = map[string]bool{
	"subscribe": true, "psubscribe": true, "ssubscribe": true,
	"unsubscribe": true, "punsubscribe": true, "sunsubscribe": true,
}

// runOnce sends one command and prints its reply (and, for streaming
// commands, everything that follows).
func (c *CLI) runOnce(args []string, interactive bool) (int, error) {
	if len(args) == 0 {
		return 0, nil
	}
	b := make([][]byte, len(args))
	for i, a := range args {
		b[i] = []byte(a)
	}
	name := strings.ToLower(args[0])
	for redirects := 0; ; {
		if err := c.conn.Send(b); err != nil {
			return 0, err
		}
		v, err := c.readReply(name)
		if err != nil {
			return 0, err
		}
		if c.opts.Cluster && redirects < maxRedirects {
			if r, ok := parseRedirect(v); ok {
				redirects++
				if err := c.follow(r, interactive); err != nil {
					return 0, err
				}
				continue
			}
		}
		c.conn.Track(args, v)
		if v.Type == '-' && c.opts.ExitOnError && !interactive {
			_, _ = fmt.Fprintf(c.env.Stderr, "%s\n", v.Str)
			return 1, nil
		}
		c.print(args, v)
		if streamingCommands[name] && v.Type != '-' {
			return 0, c.stream(interactive)
		}
		return 0, nil
	}
}

// readReply reads the reply to the command called name. A RESP3 push that
// is not this command's reply (a client-tracking invalidation, say) is shown
// and the real reply is still awaited.
func (c *CLI) readReply(name string) (resp.Value, error) {
	for {
		v, err := c.conn.Read()
		if err != nil {
			return v, err
		}
		if v.Type == '>' && !pubsubReplies[name] && name != "monitor" {
			c.print(nil, v)
			continue
		}
		return v, nil
	}
}

// print writes one reply in the selected output mode.
func (c *CLI) print(args []string, v resp.Value) {
	io.WriteString(c.env.Stdout, c.format.FormatForCommand(args, v)) //nolint:errcheck // a broken stdout ends the program anyway
}

// readingMessages is shown below the stream in an interactive session.
const readingMessages = "Reading messages... (press Ctrl-C to quit)"

// stream prints every further reply until the connection fails, which is
// how Ctrl-C ends it (the interrupt handler closes the socket).
func (c *CLI) stream(interactive bool) error {
	banner := interactive && c.env.StdoutIsTerminal && c.opts.Output == OutputStandard
	for {
		if banner {
			io.WriteString(c.env.Stdout, readingMessages+"\r") //nolint:errcheck // terminal output
		}
		v, err := c.conn.Read()
		if banner {
			io.WriteString(c.env.Stdout, "\x1b[K") //nolint:errcheck // terminal output
		}
		if err != nil {
			return err
		}
		c.print(nil, v)
	}
}
