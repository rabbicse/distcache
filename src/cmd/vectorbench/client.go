// This file holds vectorbench's minimal RESP2 client. It speaks only what
// the benchmark needs (VADD, VSIM, VCARD, INFO, DEL, AUTH) so the tool runs
// unchanged against DistCache and Redis 8.4.

package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"strconv"
	"strings"
)

// conn is a minimal RESP2 client connection.
type conn struct {
	c net.Conn
	r *bufio.Reader
	w *bufio.Writer
}

// dial connects to addr and authenticates when password is set. Any failure
// ends the program: a benchmark cannot continue without its connections.
func dial(addr, user, password string) *conn {
	nc, err := net.Dial("tcp", addr)
	if err != nil {
		log.Fatal(err)
	}
	c := &conn{c: nc, r: bufio.NewReaderSize(nc, 1<<16), w: bufio.NewWriterSize(nc, 1<<16)}
	if password != "" {
		if user != "" {
			c.do(words("AUTH", user, password)...)
		} else {
			c.do(words("AUTH", password)...)
		}
	}
	return c
}

// close closes the connection; the error is ignored because the benchmark
// is done with the connection either way.
func (c *conn) close() {
	_ = c.c.Close() // best-effort: nothing is pending on the connection
}

// send buffers one command. Write errors stick in the bufio.Writer and
// surface from the next flush.
func (c *conn) send(args ...[]byte) {
	_, _ = fmt.Fprintf(c.w, "*%d\r\n", len(args))
	for _, a := range args {
		_, _ = fmt.Fprintf(c.w, "$%d\r\n", len(a))
		_, _ = c.w.Write(a)
		_, _ = c.w.WriteString("\r\n")
	}
}

// flush writes the buffered commands, ending the program on failure.
func (c *conn) flush() {
	if err := c.w.Flush(); err != nil {
		log.Fatal(err)
	}
}

// reply reads one reply and returns its strings, flattening arrays. A null
// reply is an empty slice.
func (c *conn) reply() ([]string, error) {
	line, err := c.r.ReadString('\n')
	if err != nil {
		return nil, err
	}
	line = strings.TrimSuffix(line, "\r\n")
	if line == "" {
		return nil, errors.New("empty reply line")
	}
	switch line[0] {
	case '+', ':':
		return []string{line[1:]}, nil
	case '-':
		return nil, errors.New(line[1:])
	case '$':
		n, err := strconv.Atoi(line[1:])
		if err != nil {
			return nil, fmt.Errorf("bad bulk length %q", line)
		}
		if n < 0 {
			return nil, nil
		}
		b := make([]byte, n+2)
		if _, err := io.ReadFull(c.r, b); err != nil {
			return nil, err
		}
		return []string{string(b[:n])}, nil
	case '*':
		n, err := strconv.Atoi(line[1:])
		if err != nil {
			return nil, fmt.Errorf("bad array length %q", line)
		}
		var out []string
		for range n {
			s, err := c.reply()
			if err != nil {
				return nil, err
			}
			out = append(out, s...)
		}
		return out, nil
	}
	return nil, fmt.Errorf("unexpected reply %q", line)
}

// mustReply reads one reply and ends the program on an error, naming the
// command that caused it.
func (c *conn) mustReply(cmd []byte) []string {
	r, err := c.reply()
	if err != nil {
		log.Fatalf("%s: %v", cmd, err)
	}
	return r
}

// do sends one command and returns its reply, ending the program on error.
func (c *conn) do(args ...[]byte) []string {
	c.send(args...)
	c.flush()
	return c.mustReply(args[0])
}

// words turns strings into command arguments.
func words(s ...string) [][]byte {
	out := make([][]byte, len(s))
	for i, w := range s {
		out[i] = []byte(w)
	}
	return out
}
