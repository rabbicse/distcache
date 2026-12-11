// --replica (--slave), --rdb and --functions-rdb: talking to the server as
// a replica. All three send SYNC and read the full-sync payload; --replica
// discards it and prints the command stream that follows, --rdb saves it to
// a file.
//
// The payload is DistCache's own DCSNAP snapshot format, not an RDB file:
// it is saved byte for byte, and the file cannot be loaded by Redis.

package cli

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// eofMarkSize is the length of the end-of-payload marker of a diskless
// transfer ("$EOF:<40 bytes>"), which DistCache's server does not use but
// Redis does.
const eofMarkSize = 40

// syncPayload describes the full-sync payload announced by the master:
// length bytes, or everything up to the marker when mark is set.
type syncPayload struct {
	length int64
	mark   []byte
}

// sendReplconf sends one REPLCONF option, as redis-cli does before SYNC. An
// error reply is not fatal: old servers do not know the option.
func (c *CLI) sendReplconf(arg1, arg2 string) error {
	_, _ = fmt.Fprintf(c.env.Stderr, "sending REPLCONF %s %s\n", arg1, arg2)
	v, err := c.conn.Do("REPLCONF", arg1, arg2)
	if err != nil {
		return err
	}
	if v.Type == '-' {
		_, _ = fmt.Fprintf(c.env.Stderr, "REPLCONF %s error: %s\n", arg1, v.Str)
	}
	return nil
}

// sendSync writes SYNC and reads the "$<length>" header (blank keepalive
// lines before it are skipped). The caller then reads the payload from the
// connection's buffered reader.
func (c *CLI) sendSync() (syncPayload, error) {
	if _, err := c.conn.Writer().WriteString("SYNC\r\n"); err != nil {
		return syncPayload{}, fmt.Errorf("Error writing to master")
	}
	if err := c.conn.Writer().Flush(); err != nil {
		return syncPayload{}, fmt.Errorf("Error writing to master")
	}
	br := c.conn.Raw()
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return syncPayload{}, fmt.Errorf("Error reading bulk length while SYNCing")
		}
		line = strings.TrimRight(line, "\r\n")
		switch {
		case line == "":
			continue
		case line[0] == '-':
			return syncPayload{}, fmt.Errorf("SYNC with master failed: %s", line)
		case strings.HasPrefix(line, "$EOF:") && len(line) >= 5+eofMarkSize:
			return syncPayload{mark: []byte(line[5 : 5+eofMarkSize])}, nil
		case line[0] == '$':
			n, err := strconv.ParseInt(line[1:], 10, 64)
			if err != nil || n < 0 {
				return syncPayload{}, fmt.Errorf("SYNC with master failed: bad payload length %q", line)
			}
			return syncPayload{length: n}, nil
		default:
			return syncPayload{}, fmt.Errorf("SYNC with master failed: %s", line)
		}
	}
}

// copyPayload moves the payload from br to w and returns the byte count.
// With an end marker it copies until the marker and drops it.
func copyPayload(w io.Writer, br *bufio.Reader, p syncPayload) (int64, error) {
	if p.mark == nil {
		return io.CopyN(w, br, p.length)
	}
	// Hold back the last eofMarkSize bytes until they are known not to be
	// the marker.
	var total int64
	tail := make([]byte, 0, eofMarkSize*2)
	buf := make([]byte, 32*1024)
	for {
		n, err := br.Read(buf)
		tail = append(tail, buf[:n]...)
		if len(tail) > eofMarkSize {
			out := tail[:len(tail)-eofMarkSize]
			if _, werr := w.Write(out); werr != nil {
				return total, werr
			}
			total += int64(len(out))
			tail = append(tail[:0], tail[len(tail)-eofMarkSize:]...)
		}
		if len(tail) == eofMarkSize && string(tail) == string(p.mark) {
			return total, nil
		}
		if err != nil {
			return total, err
		}
	}
}

// startSync connects, announces capabilities and sends SYNC.
func (c *CLI) startSync(rdbOnly, functionsOnly bool) (syncPayload, error) {
	if err := c.conn.Connect(); err != nil {
		return syncPayload{}, err
	}
	if err := c.sendReplconf("capa", "eof"); err != nil {
		return syncPayload{}, err
	}
	if rdbOnly {
		if err := c.sendReplconf("rdb-only", "1"); err != nil {
			return syncPayload{}, err
		}
	}
	if functionsOnly {
		if err := c.sendReplconf("rdb-filter-only", "functions"); err != nil {
			return syncPayload{}, err
		}
	}
	return c.sendSync()
}

// replica runs --replica: sync, discard the payload, then print every
// command the server propagates as a CSV line until the link closes.
func (c *CLI) replica() int {
	p, err := c.startSync(false, false)
	if err != nil {
		_, _ = fmt.Fprintln(c.env.Stderr, err)
		return 1
	}
	defer c.conn.Close()
	if p.mark != nil {
		_, _ = fmt.Fprintln(c.env.Stderr, "SYNC with master, discarding bytes of bulk transfer until EOF marker...")
	} else {
		_, _ = fmt.Fprintf(c.env.Stderr, "SYNC with master, discarding %d bytes of bulk transfer...\n", p.length)
	}
	if _, err := copyPayload(io.Discard, c.conn.Raw(), p); err != nil {
		_, _ = fmt.Fprintln(c.env.Stderr, "Error reading RDB payload while SYNCing")
		return 1
	}
	_, _ = fmt.Fprintln(c.env.Stderr, "SYNC done. Logging commands from master.")
	csv := NewFormatter(OutputCSV)
	for {
		v, err := c.conn.Read()
		if err != nil {
			_, _ = fmt.Fprintf(c.env.Stderr, "Error: %s\n", describeNetError(err))
			return 1
		}
		_, _ = io.WriteString(c.env.Stdout, csv.Format(v))
	}
}

// getRDB runs --rdb and --functions-rdb: sync and save the payload to the
// file ("-" is standard output).
func (c *CLI) getRDB() int {
	file, functions := c.opts.RDBFile, false
	if c.opts.FunctionsRDBFile != "" {
		file, functions = c.opts.FunctionsRDBFile, true
	}
	p, err := c.startSync(true, functions)
	if err != nil {
		_, _ = fmt.Fprintln(c.env.Stderr, err)
		return 1
	}
	defer c.conn.Close()
	if functions {
		_, _ = fmt.Fprintln(c.env.Stderr, "Note: DistCache cannot send only the functions; the payload is the whole dataset in DCSNAP format.")
	}
	if p.mark != nil {
		_, _ = fmt.Fprintf(c.env.Stderr, "SYNC sent to master, writing bytes of bulk transfer until EOF marker to '%s'\n", file)
	} else {
		_, _ = fmt.Fprintf(c.env.Stderr, "SYNC sent to master, writing %d bytes to '%s'\n", p.length, file)
	}

	var out io.Writer = c.env.Stdout
	var tmp *os.File
	if file != "-" {
		tmp, err = createTemp(filepath.Dir(file))
		if err != nil {
			_, _ = fmt.Fprintf(c.env.Stderr, "Error opening '%s': %s\n", file, describeNetError(err))
			return 1
		}
		out = tmp
		defer func() {
			if tmp != nil { // not renamed: a failed transfer leaves nothing behind
				_ = tmp.Close()
				_ = os.Remove(tmp.Name())
			}
		}()
	}
	if _, err := copyPayload(out, c.conn.Raw(), p); err != nil {
		_, _ = fmt.Fprintln(c.env.Stderr, "Error reading RDB payload while SYNCing")
		return 1
	}
	if tmp != nil {
		if err := tmp.Close(); err != nil {
			_, _ = fmt.Fprintf(c.env.Stderr, "Error writing '%s': %s\n", file, describeNetError(err))
			return 1
		}
		if err := os.Rename(tmp.Name(), file); err != nil {
			_, _ = fmt.Fprintf(c.env.Stderr, "Error moving temp DB file %s on the final destination %s (%s)\n", tmp.Name(), file, describeNetError(err))
			return 1
		}
		tmp = nil
	}
	_, _ = fmt.Fprintln(c.env.Stderr, "Transfer finished with success.")
	return 0
}

// createTemp opens a new temp file in dir, readable per the umask.
func createTemp(dir string) (*os.File, error) {
	for i := 0; ; i++ {
		name := filepath.Join(dir, fmt.Sprintf("temp-%d.%d.rdb", os.Getpid(), i))
		f, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o666)
		if err == nil || !os.IsExist(err) || i > 100 {
			return f, err
		}
	}
}
