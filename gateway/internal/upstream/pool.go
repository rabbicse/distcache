// A bounded connection pool for one node and one set of credentials.

package upstream

import (
	"context"
	"sync/atomic"
	"time"
)

// pool hands out connections to one node, all authenticated as one user.
// At most size connections are in use at once; up to size more wait idle.
type pool struct {
	addr        string
	cred        Credentials
	dialTimeout time.Duration
	idleTimeout time.Duration
	sem         chan struct{} // one token per connection in use
	idle        chan *conn
	closed      atomic.Bool
}

func newPool(addr string, cred Credentials, size int, dialTimeout, idleTimeout time.Duration) *pool {
	return &pool{
		addr:        addr,
		cred:        cred,
		dialTimeout: dialTimeout,
		idleTimeout: idleTimeout,
		sem:         make(chan struct{}, size),
		idle:        make(chan *conn, size),
	}
}

// get returns a connection, waiting for one to be free when size are in
// use. reused reports whether it came from the idle list (and so may have
// been closed by the server since).
func (p *pool) get(ctx context.Context) (c *conn, reused bool, err error) {
	select {
	case p.sem <- struct{}{}:
	case <-ctx.Done():
		return nil, false, ctx.Err()
	}
	for {
		select {
		case c := <-p.idle:
			if p.idleTimeout > 0 && time.Since(c.used) > p.idleTimeout {
				c.close()
				continue
			}
			return c, true, nil
		default:
		}
		break
	}
	c, err = dial(ctx, p.addr, p.cred, p.dialTimeout)
	if err != nil {
		<-p.sem
		return nil, false, err
	}
	return c, false, nil
}

// put returns c to the pool, or closes it when it is broken or the idle
// list is full.
func (p *pool) put(c *conn) {
	if c.broken || p.closed.Load() {
		c.close()
	} else {
		select {
		case p.idle <- c:
		default:
			c.close()
		}
	}
	<-p.sem
}

// close closes the idle connections; connections in use are closed when
// they are put back.
func (p *pool) close() {
	p.closed.Store(true)
	for {
		select {
		case c := <-p.idle:
			c.close()
		default:
			return
		}
	}
}
