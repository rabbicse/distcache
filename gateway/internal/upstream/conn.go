// One upstream connection: dialing (TCP or Unix socket), authentication and
// pipelined request/reply exchange bounded by a context.

package upstream

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"
)

// Credentials are what a connection authenticates with. An empty Password
// means no AUTH; an empty User with a password means AUTH <password>, the
// default user.
type Credentials struct {
	User     string
	Password string
}

// String names the user without the password, for logs.
func (c Credentials) String() string {
	if c.User == "" {
		return "default"
	}
	return c.User
}

// conn is one connection to a node. It is used by one goroutine at a time.
type conn struct {
	nc     net.Conn
	br     *bufio.Reader
	addr   string
	buf    []byte
	broken bool
	used   time.Time
}

// dial connects to addr ("host:port", or "unix:/path" for a Unix socket) and
// authenticates with cred.
func dial(ctx context.Context, addr string, cred Credentials, timeout time.Duration) (*conn, error) {
	d := net.Dialer{Timeout: timeout, KeepAlive: 30 * time.Second}
	network, address := "tcp", addr
	if p, ok := strings.CutPrefix(addr, "unix:"); ok {
		network, address = "unix", p
	}
	nc, err := d.DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	c := &conn{nc: nc, br: bufio.NewReaderSize(nc, 16<<10), addr: addr, used: time.Now()}
	if cred.Password != "" {
		args := [][]byte{[]byte("AUTH"), []byte(cred.Password)}
		if cred.User != "" {
			args = [][]byte{[]byte("AUTH"), []byte(cred.User), []byte(cred.Password)}
		}
		dctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		v, err := c.do(dctx, args)
		if err != nil {
			c.close()
			return nil, err
		}
		if v[0].Kind == KindError {
			c.close()
			// The reply names no secret; say which user failed.
			return nil, fmt.Errorf("upstream %s: AUTH as %s: %w", addr, cred, Error(v[0].Str))
		}
	}
	return c, nil
}

// close closes the network connection.
func (c *conn) close() { _ = c.nc.Close() } // best-effort: the conn is discarded either way

// do writes every command in one batch and reads one reply per command.
// Error replies are returned as values; the error result is for I/O and
// protocol failures, after which the connection is marked broken.
func (c *conn) do(ctx context.Context, cmds ...[][]byte) ([]Value, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(30 * time.Second)
	}
	_ = c.nc.SetDeadline(deadline) // an error surfaces on the read or write below
	stop := context.AfterFunc(ctx, func() { _ = c.nc.SetDeadline(time.Unix(1, 0)) })
	defer func() {
		if !stop() {
			// The cancellation hook ran or is running: the deadline may be
			// in the past, so the connection must not be reused.
			c.broken = true
		}
	}()

	c.buf = c.buf[:0]
	for _, args := range cmds {
		c.buf = appendCommand(c.buf, args)
	}
	if _, err := c.nc.Write(c.buf); err != nil {
		c.broken = true
		return nil, c.wrap(ctx, err)
	}
	if cap(c.buf) > 1<<20 {
		c.buf = nil // do not keep a large value's buffer in the pool
	}
	out := make([]Value, len(cmds))
	for i := range out {
		v, err := readValue(c.br)
		if err != nil {
			c.broken = true
			return nil, c.wrap(ctx, err)
		}
		out[i] = v
	}
	c.used = time.Now()
	return out, nil
}

// wrap prefers the context's error when the context ended the exchange.
func (c *conn) wrap(ctx context.Context, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return fmt.Errorf("upstream %s: %w", c.addr, context.DeadlineExceeded)
	}
	return fmt.Errorf("upstream %s: %w", c.addr, err)
}
