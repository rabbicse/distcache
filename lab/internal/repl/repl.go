// Package repl measures how long replicas take to catch up with their
// primary once the writes of a step have finished. It runs inside the load
// container, on the run's network, over plain RESP connections opened before
// the writes start: when the writes end it reads master_repl_offset from the
// primary and polls INFO replication on every replica each millisecond until
// the replica's slave_repl_offset reaches that offset. The time from the end
// of the writes to the last replica reaching it is the catch-up time.
package repl

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/rabbicse/distcache/lab/internal/respc"
)

// Defaults of Wait.
const (
	// DefaultPoll is how often each replica's offset is read.
	DefaultPoll = time.Millisecond
	// DefaultTimeout bounds how long the replicas may take to catch up.
	DefaultTimeout = 60 * time.Second
	// dialTimeout bounds each connection attempt.
	dialTimeout = 5 * time.Second
)

// Watcher holds a connection to a primary and to each of its replicas.
// It is not safe for concurrent use.
type Watcher struct {
	primaryAddr string
	primary     *respc.Conn
	addrs       []string
	replicas    []*respc.Conn
}

// Dial connects to the primary and every replica, each a host:port.
// Connecting before the writes start keeps the connection setup out of the
// measured time.
func Dial(primary string, replicas []string) (*Watcher, error) {
	if primary == "" {
		return nil, errors.New("repl: no primary address")
	}
	if len(replicas) == 0 {
		return nil, errors.New("repl: no replica addresses")
	}
	w := &Watcher{primaryAddr: primary, addrs: replicas}
	c, err := respc.Dial(primary, dialTimeout)
	if err != nil {
		return nil, fmt.Errorf("repl: connecting to the primary %s: %w", primary, err)
	}
	w.primary = c
	for _, a := range replicas {
		c, err := respc.Dial(a, dialTimeout)
		if err != nil {
			w.Close()
			return nil, fmt.Errorf("repl: connecting to the replica %s: %w", a, err)
		}
		w.replicas = append(w.replicas, c)
	}
	return w, nil
}

// Close closes every connection.
func (w *Watcher) Close() {
	if w.primary != nil {
		_ = w.primary.Close()
	}
	for _, c := range w.replicas {
		_ = c.Close()
	}
}

// Wait reads master_repl_offset from the primary, then reads INFO
// replication on every replica that has not caught up yet each poll, until
// every replica's slave_repl_offset is at least that offset. It returns the
// time from since (when the writes finished) until the last replica got
// there. When timeout passes first, or ctx ends, it fails; the timeout error
// names the offsets last read. A poll of 0 means DefaultPoll and a timeout
// of 0 DefaultTimeout. The result's resolution is the poll plus one round
// trip. Wait is called once per Watcher.
func (w *Watcher) Wait(ctx context.Context, since time.Time, poll, timeout time.Duration) (time.Duration, error) {
	if poll <= 0 {
		poll = DefaultPoll
	}
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	deadline := time.Now().Add(timeout)
	// Closing the connections makes a blocked read return when ctx ends;
	// the deadline does the same when timeout passes.
	stop := context.AfterFunc(ctx, w.Close)
	defer stop()
	for _, c := range append([]*respc.Conn{w.primary}, w.replicas...) {
		_ = c.SetDeadline(deadline)
	}

	target, err := offset(w.primary, "master_repl_offset")
	if err != nil {
		return 0, ctxErr(ctx, fmt.Errorf("repl: INFO replication of the primary %s: %w", w.primaryAddr, err))
	}
	last := make([]int64, len(w.replicas))
	caught := make([]bool, len(w.replicas))
	left := len(w.replicas)
	// timedOut is the error once timeout has passed, naming the offsets last
	// read; a read cut off by the connection deadline reports it too.
	timedOut := func() error {
		var lag []string
		for i, a := range w.addrs {
			if !caught[i] {
				lag = append(lag, fmt.Sprintf("%s slave_repl_offset %d", a, last[i]))
			}
		}
		return fmt.Errorf("repl: replicas did not catch up within %s: primary %s master_repl_offset %d, %s",
			timeout, w.primaryAddr, target, strings.Join(lag, ", "))
	}
	var done time.Time
	for {
		for i, c := range w.replicas {
			if caught[i] {
				continue
			}
			off, err := offset(c, "slave_repl_offset")
			if err != nil {
				if ctx.Err() == nil && !time.Now().Before(deadline) {
					return 0, timedOut()
				}
				return 0, ctxErr(ctx, fmt.Errorf("repl: INFO replication of the replica %s: %w", w.addrs[i], err))
			}
			last[i] = off
			if off >= target {
				caught[i] = true
				left--
				done = time.Now()
			}
		}
		if left == 0 {
			return done.Sub(since), nil
		}
		if time.Now().After(deadline) {
			return 0, timedOut()
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(poll):
		}
	}
}

// offset runs INFO replication on c and returns the integer field name.
func offset(c *respc.Conn, name string) (int64, error) {
	reply, err := c.Do(respc.Words("INFO", "replication")...)
	if err != nil {
		return 0, err
	}
	if len(reply) != 1 {
		return 0, fmt.Errorf("INFO replication answered %d strings, want 1", len(reply))
	}
	v := Field(reply[0], name)
	if v == "" {
		return 0, fmt.Errorf("no %s field", name)
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", name, err)
	}
	return n, nil
}

// Field returns the value of name in an INFO reply, or "" when the reply
// has no such field.
func Field(info, name string) string {
	for line := range strings.SplitSeq(info, "\n") {
		k, v, ok := strings.Cut(strings.TrimRight(line, "\r"), ":")
		if ok && k == name {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// ctxErr returns ctx's error when it is done, which explains err better (a
// connection closed by the cancellation), else err.
func ctxErr(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}
