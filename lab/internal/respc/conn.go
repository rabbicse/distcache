// Package respc is a minimal RESP2 client: it sends one command, flushes and
// reads one reply, flattening arrays into a list of strings. It is copied from
// src/cmd/vectorbench/main.go (conn, send, reply, words), with fatal exits
// replaced by returned errors, because the lab module may not import the
// server's packages.
package respc

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"
)

// Error is an error reply from the server, without its leading '-', such as
// "ERR unknown command".
type Error string

// Error returns the server's error text.
func (e Error) Error() string { return string(e) }

// Conn is one RESP2 client connection. It is not safe for concurrent use.
type Conn struct {
	c net.Conn
	r *bufio.Reader
	w *bufio.Writer
}

// Dial connects to addr (host:port) over TCP, giving up after timeout.
func Dial(addr string, timeout time.Duration) (*Conn, error) {
	c, err := net.DialTimeout("tcp", addr, timeout)
	if err != nil {
		return nil, err
	}
	return &Conn{c: c, r: bufio.NewReaderSize(c, 1<<16), w: bufio.NewWriterSize(c, 1<<16)}, nil
}

// Do sends one command, flushes it and reads one reply. Arrays are flattened
// into a single list; a null bulk or null array gives an empty list. An error
// reply is returned as an Error, after the whole reply has been read so the
// connection stays usable.
func (c *Conn) Do(args ...[]byte) ([]string, error) {
	c.send(args...)
	if err := c.w.Flush(); err != nil {
		return nil, err
	}
	out := []string{}
	var replyErr error
	if err := c.reply(&out, &replyErr); err != nil {
		return nil, err
	}
	if replyErr != nil {
		return nil, replyErr
	}
	return out, nil
}

// Close closes the connection.
func (c *Conn) Close() error { return c.c.Close() }

// SetDeadline sets the read and write deadline of the connection; a Do
// that passes it fails with a timeout. The zero time means no deadline.
func (c *Conn) SetDeadline(t time.Time) error { return c.c.SetDeadline(t) }

// send buffers one command. Write errors stick in the bufio.Writer and
// surface from the Flush in Do.
func (c *Conn) send(args ...[]byte) {
	_, _ = fmt.Fprintf(c.w, "*%d\r\n", len(args))
	for _, a := range args {
		_, _ = fmt.Fprintf(c.w, "$%d\r\n", len(a))
		_, _ = c.w.Write(a)
		_, _ = c.w.WriteString("\r\n")
	}
}

// Limits on what a reply may announce, so a bad peer cannot make the lab
// allocate or loop without bound.
const (
	// maxBulk is the largest bulk string accepted (Redis's own limit).
	maxBulk = 512 << 20
	// maxElements is the largest array or map accepted.
	maxElements = 1 << 24
)

// reply reads one reply, appending its strings to out. The first error reply
// met (at any depth) is stored in replyErr; the returned error is for
// transport and protocol failures only.
func (c *Conn) reply(out *[]string, replyErr *error) error {
	line, err := c.r.ReadString('\n')
	if err != nil {
		return err
	}
	line = strings.TrimSuffix(line, "\r\n")
	if line == "" {
		return errors.New("respc: empty reply line")
	}
	switch line[0] {
	case '+', ':':
		*out = append(*out, line[1:])
		return nil
	case '-':
		if *replyErr == nil {
			*replyErr = Error(line[1:])
		}
		return nil
	case '$':
		n, err := strconv.Atoi(line[1:])
		if err != nil {
			return fmt.Errorf("respc: bad bulk length %q", line)
		}
		if n == -1 {
			return nil
		}
		if n < 0 || n > maxBulk {
			return fmt.Errorf("respc: bulk length %d out of range", n)
		}
		b := make([]byte, n+2)
		if _, err := io.ReadFull(c.r, b); err != nil {
			return err
		}
		if b[n] != '\r' || b[n+1] != '\n' {
			return errors.New("respc: bulk string not followed by CRLF")
		}
		*out = append(*out, string(b[:n]))
		return nil
	case '*':
		n, err := strconv.Atoi(line[1:])
		if err != nil {
			return fmt.Errorf("respc: bad array length %q", line)
		}
		if n == -1 {
			return nil
		}
		if n < 0 || n > maxElements {
			return fmt.Errorf("respc: array length %d out of range", n)
		}
		for range n {
			if err := c.reply(out, replyErr); err != nil {
				return err
			}
		}
		return nil
	}
	return fmt.Errorf("respc: unexpected reply %q", line)
}

// Words turns strings into command arguments.
func Words(s ...string) [][]byte {
	out := make([][]byte, len(s))
	for i, w := range s {
		out[i] = []byte(w)
	}
	return out
}
