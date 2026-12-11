// Publish and subscribe. Each subscription gets its own connection, outside
// the pools, since a subscribed connection cannot run other commands.

package upstream

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// Publish publishes msg on channel and returns the number of subscribers
// that received it on the node that took it. PUBLISH reaches every node of
// a cluster; it is sent to the channel's slot owner to spread the load.
func (c *Client) Publish(ctx context.Context, cred Credentials, channel, msg []byte) (int64, error) {
	v, err := c.Do(ctx, cred, channel, []byte("PUBLISH"), channel, msg)
	if err != nil {
		return 0, err
	}
	if err := v.Err(); err != nil {
		return 0, err
	}
	if v.Kind != KindInt {
		return 0, fmt.Errorf("%w: PUBLISH reply", errProtocol)
	}
	return v.Int, nil
}

// Message is one published message.
type Message struct {
	Channel []byte
	Payload []byte
}

// Subscription is one channel subscription on a dedicated connection.
type Subscription struct {
	c    *conn
	ch   chan Message
	done chan struct{}
	once sync.Once
	mu   sync.Mutex
	err  error
}

// Subscribe opens a connection to the node that serves channel's slot (any
// node would do; this spreads subscribers), subscribes and waits for the
// confirmation. ctx bounds only the setup.
func (c *Client) Subscribe(ctx context.Context, cred Credentials, channel []byte) (*Subscription, error) {
	if c.closed.Load() {
		return nil, ErrClosed
	}
	c.ensureTopology(ctx)
	cn, err := dial(ctx, c.nodeFor(channel), cred, c.opts.DialTimeout)
	if err != nil {
		return nil, err
	}
	out, err := cn.do(ctx, [][]byte{[]byte("SUBSCRIBE"), channel})
	if err == nil && cn.broken {
		err = ctx.Err() // canceled as the reply arrived
	}
	if err != nil {
		cn.close()
		return nil, err
	}
	v := out[0]
	if err := v.Err(); err != nil {
		cn.close()
		return nil, err
	}
	if v.Kind != KindArray || len(v.Array) < 1 || string(v.Array[0].Str) != "subscribe" {
		cn.close()
		return nil, fmt.Errorf("%w: SUBSCRIBE reply", errProtocol)
	}
	_ = cn.nc.SetDeadline(time.Time{}) // messages may be hours apart
	s := &Subscription{c: cn, ch: make(chan Message, 64), done: make(chan struct{})}
	go s.read()
	return s, nil
}

// Messages returns the channel that delivers messages. It is closed when
// the subscription ends; Err then says why.
func (s *Subscription) Messages() <-chan Message { return s.ch }

// Err returns why the subscription ended, or nil while it runs or after
// Close.
func (s *Subscription) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

// Close ends the subscription and closes its connection.
func (s *Subscription) Close() error {
	s.once.Do(func() {
		close(s.done)
		s.c.close()
	})
	return nil
}

// read delivers messages until the connection fails or Close is called.
func (s *Subscription) read() {
	defer close(s.ch)
	for {
		v, err := readValue(s.c.br)
		if err != nil {
			select {
			case <-s.done:
			default:
				s.mu.Lock()
				s.err = fmt.Errorf("upstream %s: subscription: %w", s.c.addr, err)
				s.mu.Unlock()
			}
			return
		}
		if v.Kind != KindArray || len(v.Array) != 3 || string(v.Array[0].Str) != "message" {
			continue // subscribe confirmations, pongs
		}
		select {
		case s.ch <- Message{Channel: v.Array[1].Str, Payload: v.Array[2].Str}:
		case <-s.done:
			return
		}
	}
}
