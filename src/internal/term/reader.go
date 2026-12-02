// LineReader connects the Editor to a real terminal: it switches stdin to
// raw mode for the duration of each line, feeds the editor what the
// terminal sends and writes the editor's output. When stdin is not a
// terminal it reads plain lines instead and prints no prompt.

package term

import (
	"bufio"
	"errors"
	"io"
	"os"
	"strings"
)

// ErrInterrupted is returned by ReadLine when Ctrl-C cleared the line.
var ErrInterrupted = errors.New("interrupted")

// LineReader reads lines from stdin.
type LineReader struct {
	// Editor holds the editing configuration (history, completion,
	// hints); its Width is refreshed before every line.
	Editor *Editor

	in       *os.File
	out      *os.File
	terminal bool
	plain    *bufio.Reader
	pending  []byte // read from the terminal but not consumed yet
	buf      []byte
}

// NewLineReader returns a reader on in that echoes to out. The editor is
// used only when in is a terminal.
func NewLineReader(in, out *os.File) *LineReader {
	lr := &LineReader{Editor: &Editor{}, in: in, out: out, terminal: IsTerminal(in.Fd())}
	if lr.terminal {
		_ = EnableVirtualTerminal(out.Fd()) // best effort; output still works without it
	} else {
		lr.plain = bufio.NewReader(in)
	}
	return lr
}

// Terminal reports whether lines are read through the editor.
func (lr *LineReader) Terminal() bool { return lr.terminal }

// ReadLine shows prompt and returns the next line without its newline.
// It returns io.EOF at end of input or on Ctrl-D, and ErrInterrupted when
// Ctrl-C was pressed.
func (lr *LineReader) ReadLine(prompt string) (string, error) {
	if !lr.terminal {
		return lr.readPlain()
	}
	restore, err := MakeRaw(lr.in.Fd())
	if err != nil {
		return lr.readPlainFallback()
	}
	defer func() { _ = restore() }() // nothing to do if restoring fails
	e := lr.Editor
	e.Width = Width(lr.out.Fd())
	if _, err := lr.out.Write(e.Start(prompt)); err != nil {
		return "", err
	}
	if lr.buf == nil {
		lr.buf = make([]byte, 1024)
	}
	for {
		if len(lr.pending) == 0 {
			n, err := lr.in.Read(lr.buf)
			if n == 0 && err != nil {
				return "", err
			}
			lr.pending = append(lr.pending, lr.buf[:n]...)
		}
		for len(lr.pending) > 0 {
			b := lr.pending[0]
			lr.pending = lr.pending[1:]
			res := e.Feed(b)
			if len(res.Output) > 0 {
				if _, err := lr.out.Write(res.Output); err != nil {
					return "", err
				}
			}
			switch {
			case res.Done:
				return res.Line, nil
			case res.EOF:
				return "", io.EOF
			case res.Interrupted:
				return "", ErrInterrupted
			}
		}
	}
}

// readPlain reads one line from a non-terminal stdin.
func (lr *LineReader) readPlain() (string, error) {
	line, err := lr.plain.ReadString('\n')
	if err != nil && line == "" {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}

// readPlainFallback is used when raw mode cannot be enabled.
func (lr *LineReader) readPlainFallback() (string, error) {
	if lr.plain == nil {
		lr.plain = bufio.NewReader(lr.in)
	}
	return lr.readPlain()
}
