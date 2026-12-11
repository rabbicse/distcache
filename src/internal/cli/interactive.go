// The interactive prompt: reading lines (through the line editor when
// stdin is a terminal), the built-in commands (help, quit, exit, clear,
// connect, :set hints) and running everything else against the server with
// redis-cli's reconnect-and-retry, repeat prefix, timing and Ctrl-C
// behaviour.

package cli

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/rabbicse/distcache/src/internal/resp"
	"github.com/rabbicse/distcache/src/internal/term"
)

// historyFileName is the default history file in the home directory.
const historyFileName = ".distcachecli_history"

// lineSource abstracts the line editor and plain line reading.
type lineSource interface {
	ReadLine(prompt string) (string, error)
}

// plainLines reads lines from a non-terminal stdin, without a prompt.
type plainLines struct{ r *bufio.Reader }

// ReadLine returns the next line without its line ending.
func (p plainLines) ReadLine(string) (string, error) {
	line, err := p.r.ReadString('\n')
	if err != nil && line == "" {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}

// interactive runs the prompt until quit, exit or end of input.
func (c *CLI) interactive() int {
	if c.env.CatchInterrupts != nil {
		c.interrupts = c.env.CatchInterrupts()
	}
	var lines lineSource = plainLines{bufio.NewReader(c.env.Stdin)}
	var history *term.History
	hints := true
	stdin, isFile := c.env.Stdin.(*os.File)
	if isFile && c.env.StdinIsTerminal {
		lr := term.NewLineReader(stdin, stdoutFile(c.env.Stdout))
		if lr.Terminal() {
			history = term.NewHistory(c.historyPath())
			history.Private = isPrivateCommand
			_ = history.Load() // an unreadable history file only loses history
			lr.Editor.History = history
			lr.Editor.Complete = func(line string) []string { return c.helpIndex().Complete(line) }
			lr.Editor.Hint = func(line string) string {
				if !hints {
					return ""
				}
				return c.helpIndex().Hint(line)
			}
			lines = lr
		}
	}

	if err := c.conn.Connect(); err != nil {
		_, _ = fmt.Fprintln(c.env.Stderr, err)
	} else if history != nil {
		c.loadHelp()
	}
	defer c.conn.Close()

	for {
		line, err := lines.ReadLine(c.prompt())
		if errors.Is(err, term.ErrInterrupted) {
			continue
		}
		if err != nil {
			return 0
		}
		if strings.TrimSpace(line) == "" {
			continue
		}
		args, ok := resp.SplitArgs(line)
		if !ok {
			_, _ = fmt.Fprintln(c.env.Stdout, "Invalid argument(s)")
			continue
		}
		if history != nil {
			history.Add(line)
			_ = history.Save() // best effort, like redis-cli
		}
		if len(args) == 0 {
			continue
		}
		switch name := strings.ToLower(args[0]); {
		case name == "quit" || name == "exit":
			return 0
		case name == ":set" && len(args) == 2:
			switch strings.ToLower(args[1]) {
			case "hints":
				hints = true
			case "nohints":
				hints = false
			default:
				_, _ = fmt.Fprintf(c.env.Stdout, "unknown distcache-cli preference '%s'\n", args[1])
			}
		case name == "connect" && (len(args) == 2 || len(args) == 3):
			c.reconnectTo(args[1:])
		case name == "clear" && len(args) == 1:
			io.WriteString(c.env.Stdout, "\x1b[H\x1b[2J") //nolint:errcheck // terminal output
		default:
			c.runInteractive(args)
		}
	}
}

// historyPath returns the history file: DISTCACHECLI_HISTFILE, else
// ~/.distcachecli_history.
func (c *CLI) historyPath() string {
	if p := c.env.Getenv("DISTCACHECLI_HISTFILE"); p != "" {
		if strings.HasPrefix(p, "~/") {
			if home, err := os.UserHomeDir(); err == nil {
				p = filepath.Join(home, p[2:])
			}
		}
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, historyFileName)
}

// prompt builds redis-cli's prompt: "127.0.0.1:7390> ", with "[db]" when
// the database is not 0, "(TX)" inside MULTI, and "not connected> ".
func (c *CLI) prompt() string {
	if !c.conn.Connected() {
		return "not connected> "
	}
	p := c.opts.Address()
	if c.opts.Socket != "" {
		p = "distcache " + c.opts.Socket
	}
	if c.conn.DB != 0 {
		p += "[" + strconv.Itoa(c.conn.DB) + "]"
	}
	if c.conn.InMulti {
		p += "(TX)"
	}
	return p + "> "
}

// reconnectTo handles "connect <host> [port]".
func (c *CLI) reconnectTo(args []string) {
	c.opts.Host, c.opts.Socket = args[0], ""
	if len(args) == 2 {
		port, err := parsePort(args[1])
		if err != nil {
			_, _ = fmt.Fprintln(c.env.Stderr, err)
			return
		}
		c.opts.Port = port
	}
	c.conn.DB = c.opts.DB
	if err := c.conn.Connect(); err != nil {
		_, _ = fmt.Fprintln(c.env.Stderr, err)
		return
	}
	c.help = nil
	c.loadHelp()
}

// runInteractive runs one command line: an optional repeat count, help,
// or a server command with reconnect-and-retry on a lost connection.
func (c *CLI) runInteractive(args []string) {
	repeat := int64(1)
	if len(args) > 1 {
		if n, err := strconv.ParseInt(args[0], 10, 64); err == nil {
			if n <= 0 {
				_, _ = fmt.Fprintln(c.env.Stdout, "Invalid redis-cli repeat command option value.")
				return
			}
			repeat, args = n, args[1:]
		}
	}
	if name := strings.ToLower(args[0]); name == "help" || name == "?" {
		c.loadHelp()
		c.helpIndex().WriteHelp(c.env.Stdout, args[1:])
		return
	}
	if !c.conn.Connected() {
		if err := c.conn.Connect(); err != nil {
			_, _ = fmt.Fprintln(c.env.Stderr, err)
			return
		}
		c.loadHelp()
	}
	start := time.Now()
	interrupted, err := c.runInterruptible(args, repeat)
	if err != nil && !interrupted {
		// Like redis-cli: reconnect once and try again, so a restarted
		// server is picked up transparently.
		c.conn.Close()
		if cerr := c.conn.Connect(); cerr != nil {
			_, _ = fmt.Fprintln(c.env.Stderr, cerr)
			return
		}
		start = time.Now()
		interrupted, err = c.runInterruptible(args, repeat)
		if err != nil && !interrupted {
			_, _ = fmt.Fprintf(c.env.Stderr, "Error: %s\n", describeNetError(err))
			c.conn.Close()
			return
		}
	}
	if elapsed := time.Since(start); c.env.StdoutIsTerminal && c.opts.Output == OutputStandard && elapsed >= 500*time.Millisecond {
		_, _ = fmt.Fprintf(c.env.Stdout, "(%.2fs)\n", elapsed.Seconds())
	}
	if interrupted {
		// The connection was closed to stop the command; open a fresh
		// one so the prompt is ready again.
		c.conn.Close()
		if err := c.conn.Connect(); err != nil {
			_, _ = fmt.Fprintln(c.env.Stderr, err)
		}
	}
}

// runInterruptible runs the command while Ctrl-C closes the socket to stop
// a blocking command or a stream. It reports whether Ctrl-C was pressed.
func (c *CLI) runInterruptible(args []string, repeat int64) (bool, error) {
	var interrupted atomic.Bool
	done := make(chan struct{})
	if c.interrupts != nil {
		drainSignals(c.interrupts)
		netc := c.conn.NetConn()
		go func() {
			select {
			case <-c.interrupts:
				interrupted.Store(true)
				_ = netc.Close() // unblocks the pending read
			case <-done:
			}
		}()
	}
	_, err := c.runRepeated(args, repeat, true)
	close(done)
	return interrupted.Load(), err
}

// drainSignals discards interrupts that arrived while no command ran.
func drainSignals(ch <-chan os.Signal) {
	for {
		select {
		case <-ch:
		default:
			return
		}
	}
}

// loadHelp fetches COMMAND DOCS once per connection, unless a MULTI is
// open (the request would be queued instead of answered).
func (c *CLI) loadHelp() {
	if (c.help != nil && c.help.Len() > 0) || !c.conn.Connected() || c.conn.InMulti {
		return
	}
	v, err := c.conn.Do("COMMAND", "DOCS")
	if err != nil || v.Type == '-' {
		return
	}
	c.help = ParseCommandDocs(v)
}

// helpIndex returns the loaded index, or an empty one.
func (c *CLI) helpIndex() *HelpIndex {
	if c.help == nil {
		return &HelpIndex{byName: map[string]*helpEntry{}}
	}
	return c.help
}

// isPrivateCommand reports lines that carry a password; they are kept in
// the session's history but never written to the history file.
func isPrivateCommand(line string) bool {
	args, ok := resp.SplitArgs(line)
	if !ok || len(args) == 0 {
		return false
	}
	if n, err := strconv.Atoi(args[0]); err == nil && n > 0 && len(args) > 1 {
		args = args[1:] // repeat prefix
	}
	switch strings.ToLower(args[0]) {
	case "auth":
		return true
	case "hello", "migrate":
		for _, a := range args[1:] {
			if strings.EqualFold(a, "auth") || strings.EqualFold(a, "auth2") {
				return true
			}
		}
	case "acl":
		return len(args) > 1 && strings.EqualFold(args[1], "setuser")
	case "config":
		if len(args) > 2 && strings.EqualFold(args[1], "set") {
			switch strings.ToLower(args[2]) {
			case "masterauth", "masteruser", "requirepass", "tls-key-file-pass", "tls-client-key-file-pass":
				return true
			}
		}
	}
	return false
}
