//go:build load

package load

import (
	"bufio"
	"bytes"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/rabbicse/distcache/src/internal/resp"
)

// ioTimeout bounds every network read and write so a hung server fails the
// scenario instead of hanging it.
const ioTimeout = 15 * time.Second

// replyError is a RESP error reply (-ERR ...).
type replyError struct{ msg string }

func (e *replyError) Error() string { return "server error: " + e.msg }

// conn is a small RESP client that supports pipelining: send queues a command,
// flush writes the queue, read returns one reply.
type conn struct {
	nc          net.Conn
	r           *resp.Reader
	w           *bufio.Writer
	buf         []byte
	readTimeout time.Duration
	owner       *scenario // when set, close untracks the connection
}

// dialConn connects to addr and authenticates when password is non-empty.
func dialConn(addr, password string) (*conn, error) {
	nc, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		return nil, err
	}
	c := &conn{nc: nc, r: resp.NewReader(nc, 64*1024), w: bufio.NewWriterSize(nc, 64*1024), readTimeout: ioTimeout}
	if password != "" {
		if err := c.ok("AUTH", password); err != nil {
			_ = nc.Close()
			return nil, fmt.Errorf("auth: %w", err)
		}
	}
	return c, nil
}

// close closes the connection with an RST so that thousands of short-lived
// connections do not pile up in TIME_WAIT and exhaust ephemeral ports.
func (c *conn) close() {
	if tc, ok := c.nc.(*net.TCPConn); ok {
		_ = tc.SetLinger(0)
	}
	_ = c.nc.Close()
	if c.owner != nil {
		c.owner.untrack(c)
	}
}

// send queues a command without flushing.
func (c *conn) send(args ...string) error {
	c.buf = resp.AppendCommandStrings(c.buf[:0], args...)
	_ = c.nc.SetWriteDeadline(time.Now().Add(ioTimeout))
	_, err := c.w.Write(c.buf)
	return err
}

// flush writes all queued commands.
func (c *conn) flush() error {
	_ = c.nc.SetWriteDeadline(time.Now().Add(ioTimeout))
	return c.w.Flush()
}

// read returns the next reply; an error reply is returned as *replyError.
func (c *conn) read() (resp.Value, error) {
	_ = c.nc.SetReadDeadline(time.Now().Add(c.readTimeout))
	v, err := c.r.ReadValue()
	if err != nil {
		return v, err
	}
	if v.Type == '-' {
		return v, &replyError{string(v.Str)}
	}
	return v, nil
}

// do sends one command and reads its reply.
func (c *conn) do(args ...string) (resp.Value, error) {
	if err := c.send(args...); err != nil {
		return resp.Value{}, err
	}
	if err := c.flush(); err != nil {
		return resp.Value{}, err
	}
	return c.read()
}

// ok runs a command whose reply must be a simple string +OK.
func (c *conn) ok(args ...string) error {
	v, err := c.do(args...)
	if err != nil {
		return err
	}
	return wantOK(v)
}

// wantOK checks that v is +OK.
func wantOK(v resp.Value) error {
	if v.Type != '+' || string(v.Str) != "OK" {
		return fmt.Errorf("want +OK, got %q (type %c)", v.Str, v.Type)
	}
	return nil
}

// wantInt checks that v is an integer reply and returns it.
func wantInt(v resp.Value) (int64, error) {
	if v.Type != ':' {
		return 0, fmt.Errorf("want integer reply, got %q (type %c)", v.Str, v.Type)
	}
	return v.Int, nil
}

// infoField returns one field of an INFO section, e.g. ("clients",
// "connected_clients").
func (c *conn) infoField(section, field string) (string, error) {
	v, err := c.do("INFO", section)
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(v.Str), "\n") {
		if k, val, ok := strings.Cut(strings.TrimSpace(line), ":"); ok && k == field {
			return val, nil
		}
	}
	return "", fmt.Errorf("INFO %s has no field %q", section, field)
}

// infoInt is infoField parsed as an integer.
func (c *conn) infoInt(section, field string) (int64, error) {
	s, err := c.infoField(section, field)
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(s, 10, 64)
}

// scanDelete removes every key starting with prefix using SCAN and UNLINK.
func (c *conn) scanDelete(prefix string) error {
	cursor := "0"
	for {
		v, err := c.do("SCAN", cursor, "MATCH", prefix+"*", "COUNT", "1000")
		if err != nil {
			return err
		}
		if len(v.Elems) != 2 {
			return fmt.Errorf("unexpected SCAN reply type %c", v.Type)
		}
		cursor = string(v.Elems[0].Str)
		if keys := v.Elems[1].Elems; len(keys) > 0 {
			args := make([]string, 0, len(keys)+1)
			args = append(args, "UNLINK")
			for _, k := range keys {
				args = append(args, string(k.Str))
			}
			if _, err := c.do(args...); err != nil {
				return err
			}
		}
		if cursor == "0" {
			return nil
		}
	}
}

// sameBytes reports whether a and b are equal.
func sameBytes(a []byte, b string) bool { return bytes.Equal(a, []byte(b)) }
