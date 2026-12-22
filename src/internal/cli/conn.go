// The server connection: dialing over TCP or a Unix socket, the handshake
// redis-cli performs after connecting (AUTH, SELECT, HELLO 3, and our
// CLIENT SETNAME), and request/reply exchange on top of the resp package.

package cli

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/rabbicse/distcache/src/internal/resp"
)

// Conn is one connection to the server and the session state redis-cli
// tracks for it: the selected database, the protocol and whether a MULTI is
// open.
type Conn struct {
	opts   *Options
	netc   net.Conn
	reader *resp.Reader
	writer *bufio.Writer
	stderr io.Writer

	// DB is the database currently selected on the connection.
	DB int
	// Protocol is the RESP version negotiated (2 or 3).
	Protocol int
	// InMulti is true between MULTI and EXEC/DISCARD.
	InMulti bool
	// user and password are the credentials used on (re)connect; a
	// successful AUTH in the session replaces them.
	user, password string
	hasPassword    bool
}

// NewConn returns an unconnected Conn for opts. Handshake failures are
// reported on stderr, like redis-cli does.
func NewConn(opts *Options, stderr io.Writer) *Conn {
	return &Conn{
		opts:        opts,
		stderr:      stderr,
		DB:          opts.DB,
		Protocol:    opts.Protocol,
		user:        opts.User,
		password:    opts.Password,
		hasPassword: opts.HasPassword,
	}
}

// Connected reports whether the connection is open.
func (c *Conn) Connected() bool { return c.netc != nil }

// Close closes the connection; it is safe to call when not connected.
func (c *Conn) Close() {
	if c.netc != nil {
		_ = c.netc.Close() // nothing useful to do with a close error
		c.netc = nil
	}
	c.InMulti = false
}

// NetConn exposes the socket so a Ctrl-C handler can interrupt a blocked
// read by closing it.
func (c *Conn) NetConn() net.Conn { return c.netc }

// Connect dials the server and runs the handshake. A dial failure is
// returned as a *ConnectError; handshake errors (a wrong password, a bad
// database) are printed and do not fail the connection.
func (c *Conn) Connect() error {
	c.Close()
	network, addr := c.opts.Network, net.JoinHostPort(c.opts.Host, strconv.Itoa(c.opts.Port))
	if c.opts.Socket != "" {
		network, addr = "unix", c.opts.Socket
	}
	d := net.Dialer{Timeout: c.opts.ConnectTimeout}
	netc, err := d.Dial(network, addr)
	if err != nil {
		return &ConnectError{Addr: c.opts.Address(), Err: err}
	}
	if tcp, ok := netc.(*net.TCPConn); ok {
		_ = tcp.SetKeepAlive(true) // best effort, as redis-cli does
	}
	if c.opts.TLS {
		tc, err := c.opts.startTLS(netc, c.opts.Host)
		if err != nil {
			_ = netc.Close()
			return err
		}
		netc = tc
	}
	c.netc = netc
	c.reader = resp.NewReader(netc, 64*1024)
	c.reader.MaxBulkLen = resp.Unlimited
	c.reader.MaxMultiBulk = resp.Unlimited
	c.writer = bufio.NewWriterSize(netc, 64*1024)
	return c.handshake()
}

// handshake authenticates, selects the database, switches protocol and
// names the connection. Only I/O errors are returned.
func (c *Conn) handshake() error {
	if c.hasPassword {
		args := []string{"AUTH", c.password}
		if c.user != "" {
			args = []string{"AUTH", c.user, c.password}
		}
		v, err := c.Do(args...)
		if err != nil {
			return err
		}
		if v.Type == '-' {
			_, _ = fmt.Fprintf(c.stderr, "AUTH failed: %s\n", v.Str)
		}
	}
	if c.DB != 0 {
		v, err := c.Do("SELECT", strconv.Itoa(c.DB))
		if err != nil {
			return err
		}
		if v.Type == '-' {
			_, _ = fmt.Fprintf(c.stderr, "SELECT %d failed: %s\n", c.DB, v.Str)
			c.DB = 0
		}
	}
	if c.Protocol == 3 {
		v, err := c.Do("HELLO", "3")
		if err != nil {
			return err
		}
		if v.Type == '-' {
			_, _ = fmt.Fprintf(c.stderr, "HELLO 3 failed: %s\n", v.Str)
			c.Protocol = 2
		}
	}
	if c.opts.ClientName != "" {
		v, err := c.Do("CLIENT", "SETNAME", c.opts.ClientName)
		if err != nil {
			return err
		}
		if v.Type == '-' {
			_, _ = fmt.Fprintf(c.stderr, "CLIENT SETNAME failed: %s\n", v.Str)
		}
	}
	return nil
}

// Do sends one command and reads its reply.
func (c *Conn) Do(args ...string) (resp.Value, error) {
	b := make([][]byte, len(args))
	for i, a := range args {
		b[i] = []byte(a)
	}
	if err := c.Send(b); err != nil {
		return resp.Value{}, err
	}
	return c.Read()
}

// Send writes one command and flushes it.
func (c *Conn) Send(args [][]byte) error {
	if c.netc == nil {
		return errNotConnected
	}
	if _, err := c.writer.Write(resp.AppendCommand(nil, args...)); err != nil {
		return err
	}
	return c.writer.Flush()
}

// Read reads one reply. RESP3 attributes are skipped by the reader.
func (c *Conn) Read() (resp.Value, error) {
	if c.netc == nil {
		return resp.Value{}, errNotConnected
	}
	return c.reader.ReadValue()
}

// SetReadDeadline bounds the next reads; the zero time removes the bound.
func (c *Conn) SetReadDeadline(t time.Time) {
	if c.netc != nil {
		_ = c.netc.SetReadDeadline(t) // fails only on a closed socket, which Read reports
	}
}

// Raw exposes the buffered reader under the RESP reader, for the SYNC
// transfer, which is not RESP.
func (c *Conn) Raw() *bufio.Reader { return c.reader.Underlying() }

// Writer exposes the buffered writer for --pipe, which streams raw bytes.
func (c *Conn) Writer() *bufio.Writer { return c.writer }

// Track updates the session state after a successful command, the way
// redis-cli follows SELECT, MULTI/EXEC, HELLO and AUTH so that the prompt
// and later reconnects stay right.
func (c *Conn) Track(args []string, v resp.Value) {
	if len(args) == 0 {
		return
	}
	name := strings.ToLower(args[0])
	if v.Type == '-' {
		if name == "exec" || name == "discard" {
			c.InMulti = false
		}
		return
	}
	switch name {
	case "select":
		if len(args) == 2 {
			if n, err := strconv.Atoi(args[1]); err == nil {
				c.DB = n
			}
		}
	case "multi":
		c.InMulti = true
	case "exec", "discard":
		c.InMulti = false
	case "auth":
		switch len(args) {
		case 2:
			c.user, c.password, c.hasPassword = "", args[1], true
		case 3:
			c.user, c.password, c.hasPassword = args[1], args[2], true
		}
	case "hello":
		if len(args) >= 2 {
			if p, err := strconv.Atoi(args[1]); err == nil && (p == 2 || p == 3) {
				c.Protocol = p
			}
		}
		for i := 2; i+2 < len(args); i++ {
			if strings.EqualFold(args[i], "auth") {
				c.user, c.password, c.hasPassword = args[i+1], args[i+2], true
				break
			}
		}
	}
}

// errNotConnected is returned when a command is attempted without a
// connection.
var errNotConnected = errors.New("not connected")

// ConnectError is a failed dial, printed as redis-cli prints it:
// "Could not connect to DistCache at 127.0.0.1:7390: Connection refused".
type ConnectError struct {
	Addr string
	Err  error
}

// Error formats the message.
func (e *ConnectError) Error() string {
	return fmt.Sprintf("Could not connect to DistCache at %s: %s", e.Addr, describeNetError(e.Err))
}

// Unwrap returns the dial error.
func (e *ConnectError) Unwrap() error { return e.Err }

// describeNetError renders a dial or I/O error the way the C library
// would: "Connection refused", "Name or service not known".
func describeNetError(err error) string {
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		if dnsErr.IsNotFound {
			return "Name or service not known"
		}
		return capitalize(dnsErr.Err)
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return "Connection timed out"
	}
	if errors.Is(err, io.EOF) {
		return "Server closed the connection"
	}
	if errors.Is(err, fs.ErrNotExist) {
		return "No such file or directory" // ENOENT's text, on Windows too
	}
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return errnoText(errno)
	}
	var pathErr *os.PathError
	if errors.As(err, &pathErr) {
		return capitalize(pathErr.Err.Error())
	}
	return capitalize(err.Error())
}

// capitalize upper-cases the first letter of s.
func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
