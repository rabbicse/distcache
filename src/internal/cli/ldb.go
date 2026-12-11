// --ldb and --ldb-sync-mode: the Lua script debugger client. It runs the
// --eval script in a SCRIPT DEBUG session and offers the "lua debugger> "
// prompt; each line typed is sent to the server as a command, and the
// status lines the server answers with are printed. See the server's
// script_debug.go for the commands the debugger understands.

package cli

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/rabbicse/distcache/src/internal/resp"
	"github.com/rabbicse/distcache/src/internal/term"
)

// ldbBanner is printed when a session starts.
const ldbBanner = "Lua debugging session started, please use:\n" +
	"quit    -- End the session.\n" +
	"restart -- Restart the script in debug mode again.\n" +
	"help    -- Show Lua script debugging commands.\n\n"

// ldbEndMark is the status line the server sends as the last debugger
// output of a session.
const ldbEndMark = "<endsession>"

// ldbPrompt is the prompt of the debugger.
const ldbPrompt = "lua debugger> "

// isLdbEnd reports whether v is a debugger reply that ends the session.
func isLdbEnd(v resp.Value) bool {
	if v.Type != '*' {
		return false
	}
	for _, e := range v.Elems {
		if string(e.Str) == ldbEndMark {
			return true
		}
	}
	return false
}

// ldbLines returns the prompt's line source: the line editor on a terminal
// (without history or hints), plain lines otherwise.
func (c *CLI) ldbLines() lineSource {
	if f, ok := c.env.Stdin.(*os.File); ok && c.env.StdinIsTerminal {
		lr := term.NewLineReader(f, stdoutFile(c.env.Stdout))
		if lr.Terminal() {
			return lr
		}
	}
	return plainLines{bufio.NewReader(c.env.Stdin)}
}

// ldb runs --ldb: sessions follow one another (the script is restarted
// after it finishes, or on "restart") until "quit" or the end of input.
func (c *CLI) ldb() int {
	if c.opts.EvalFile == "" {
		_, _ = fmt.Fprintln(c.env.Stderr, "Please specify the script to debug with --eval <file>.")
		return 1
	}
	c.format = NewFormatter(OutputRaw)
	lines := c.ldbLines()
	for {
		args, status := c.commandArgs()
		if status != 0 {
			return status
		}
		_, _ = io.WriteString(c.env.Stdout, ldbBanner)
		status, again := c.ldbSession(args, lines)
		if !again {
			return status
		}
		_, _ = io.WriteString(c.env.Stdout, "\n")
	}
}

// ldbSession runs one debugging session. It returns the exit status and
// whether the caller should start a new session.
func (c *CLI) ldbSession(evalArgs []string, lines lineSource) (int, bool) {
	if err := c.conn.Connect(); err != nil {
		_, _ = fmt.Fprintln(c.env.Stderr, err)
		return 1, false
	}
	defer c.conn.Close()
	mode := "YES"
	if c.opts.LDBSync {
		mode = "SYNC"
	}
	v, err := c.conn.Do("SCRIPT", "DEBUG", mode)
	if err != nil {
		_, _ = fmt.Fprintf(c.env.Stderr, "Error: %s\n", describeNetError(err))
		return 1, false
	}
	if v.Type == '-' {
		_, _ = fmt.Fprintf(c.env.Stderr, "SCRIPT DEBUG %s failed: %s\n", mode, v.Str)
		return 1, false
	}
	b := make([][]byte, len(evalArgs))
	for i, a := range evalArgs {
		b[i] = []byte(a)
	}
	if err := c.conn.Send(b); err != nil {
		_, _ = fmt.Fprintf(c.env.Stderr, "Error: %s\n", describeNetError(err))
		return 1, false
	}
	v, err = c.conn.Read()
	if err != nil {
		_, _ = fmt.Fprintf(c.env.Stderr, "Error: %s\n", describeNetError(err))
		return 1, false
	}
	if isLdbEnd(v) || v.Type != '*' {
		// The session ended before it began: the script did not compile.
		_, _ = io.WriteString(c.env.Stdout, "Eval debugging session can't start:\n")
		c.print(nil, v)
		if isLdbEnd(v) {
			if v, err = c.conn.Read(); err == nil {
				c.print(nil, v)
			}
		}
		return 1, false
	}
	c.print(nil, v)

	for {
		line, err := lines.ReadLine(ldbPrompt)
		if errors.Is(err, term.ErrInterrupted) {
			continue
		}
		if err != nil {
			return 0, false
		}
		args, ok := resp.SplitArgs(line)
		if !ok {
			_, _ = fmt.Fprintln(c.env.Stdout, "Invalid argument(s)")
			continue
		}
		if len(args) == 0 {
			continue
		}
		switch strings.ToLower(args[0]) {
		case "quit", "exit":
			return 0, false
		case "restart":
			return 0, true
		}
		b := make([][]byte, len(args))
		for i, a := range args {
			b[i] = []byte(a)
		}
		if err := c.conn.Send(b); err != nil {
			_, _ = fmt.Fprintf(c.env.Stderr, "Error: %s\n", describeNetError(err))
			return 1, false
		}
		v, err := c.conn.Read()
		if err != nil {
			_, _ = fmt.Fprintf(c.env.Stderr, "Error: %s\n", describeNetError(err))
			return 1, false
		}
		c.print(nil, v)
		if isLdbEnd(v) {
			// The script's own reply follows the final debugger output.
			if v, err = c.conn.Read(); err == nil {
				c.print(nil, v)
			}
			return 0, true
		}
	}
}
