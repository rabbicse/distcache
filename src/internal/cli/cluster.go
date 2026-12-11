// Cluster mode (-c): following -MOVED and -ASK redirections the way
// redis-cli does. The client keeps no slot map: like redis-cli it simply
// reconnects to the node a redirection names, stays there, and reissues the
// command (after an ASKING for -ASK).

package cli

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/rabbicse/distcache/src/internal/resp"
)

// maxRedirects bounds the redirections followed for one command. redis-cli
// has no bound and would loop for ever between two nodes that keep
// redirecting to each other; this is a deliberate difference.
const maxRedirects = 16

// redirect is a parsed -MOVED or -ASK error.
type redirect struct {
	ask  bool
	slot int
	host string
	port int
}

// parseRedirect recognises "MOVED <slot> <host:port>" and
// "ASK <slot> <host:port>" error replies.
func parseRedirect(v resp.Value) (redirect, bool) {
	if v.Type != '-' {
		return redirect{}, false
	}
	msg := string(v.Str)
	var r redirect
	switch {
	case strings.HasPrefix(msg, "MOVED "):
	case strings.HasPrefix(msg, "ASK "):
		r.ask = true
	default:
		return redirect{}, false
	}
	fields := strings.Fields(msg)
	if len(fields) != 3 {
		return redirect{}, false
	}
	slot, err := strconv.Atoi(fields[1])
	if err != nil {
		return redirect{}, false
	}
	i := strings.LastIndexByte(fields[2], ':')
	if i < 0 {
		return redirect{}, false
	}
	port, err := strconv.Atoi(fields[2][i+1:])
	if err != nil {
		return redirect{}, false
	}
	r.slot, r.port = slot, port
	r.host = strings.TrimSuffix(strings.TrimPrefix(fields[2][:i], "["), "]")
	return r, true
}

// follow points the connection at the node r names and, for -ASK, sends
// ASKING there. A message is printed when interactive, as redis-cli does.
func (c *CLI) follow(r redirect, interactive bool) error {
	if r.host != "" { // an empty host means "the node you asked"
		c.opts.Host = r.host
	}
	c.opts.Socket = ""
	c.opts.Port = r.port
	if interactive {
		_, _ = fmt.Fprintf(c.env.Stdout, "-> Redirected to slot [%d] located at %s:%d\n", r.slot, c.opts.Host, r.port)
	}
	if err := c.conn.Connect(); err != nil {
		return err
	}
	if r.ask {
		v, err := c.conn.Do("ASKING")
		if err != nil {
			return err
		}
		if v.Type == '-' {
			_, _ = fmt.Fprintf(c.env.Stderr, "ASKING failed: %s\n", v.Str)
		}
	}
	return nil
}
