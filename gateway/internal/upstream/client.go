// Package upstream is the gateway's own RESP client for DistCache, written
// on the standard library: pooled connections per node and user, pipelining
// for multi-key reads, and Redis Cluster awareness (a slot map from CLUSTER
// SLOTS, MOVED and ASK redirects, map refresh after MOVED). It exposes only
// the few operations the gateway's HTTP API needs, never a raw command.
package upstream

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Options configure a Client.
type Options struct {
	// Addrs are the node addresses: one node, or seed nodes of a cluster.
	// "unix:/path" names a Unix socket.
	Addrs []string
	// Credentials are used for topology discovery, health checks and every
	// request that does not bring its own.
	Credentials Credentials
	// PoolSize caps the connections in use per node and user (default 64).
	PoolSize int
	// DialTimeout bounds connecting and authenticating (default 5 s).
	DialTimeout time.Duration
	// IdleTimeout closes pooled connections unused for this long (default
	// 5 min; negative keeps them forever).
	IdleTimeout time.Duration
	// MaxRedirects bounds MOVED/ASK/TRYAGAIN hops per request (default 5).
	MaxRedirects int
	// Logger receives topology changes; nil discards them.
	Logger *slog.Logger
}

// poolKey identifies a pool: one per node and user.
type poolKey struct {
	addr string
	cred Credentials
}

// Client talks to one DistCache node or a cluster. It is safe for
// concurrent use.
type Client struct {
	opts Options
	log  *slog.Logger

	poolMu sync.Mutex
	pools  map[poolKey]*pool

	mu      sync.RWMutex
	known   bool // a topology was loaded at least once
	cluster bool
	slots   [SlotCount]string // node address per slot; "" when unknown
	nodes   []string          // known nodes, primaries first

	refreshMu   sync.Mutex
	lastRefresh time.Time
	refreshing  atomic.Bool
	closed      atomic.Bool
}

// ErrClosed is returned after Close.
var ErrClosed = errors.New("upstream: client closed")

// New returns a client. It does not connect: the topology is discovered on
// first use, so the gateway can start before its upstream.
func New(opts Options) (*Client, error) {
	if len(opts.Addrs) == 0 {
		return nil, errors.New("upstream: no address")
	}
	if opts.PoolSize <= 0 {
		opts.PoolSize = 64
	}
	if opts.DialTimeout <= 0 {
		opts.DialTimeout = 5 * time.Second
	}
	if opts.IdleTimeout == 0 {
		opts.IdleTimeout = 5 * time.Minute
	}
	if opts.MaxRedirects <= 0 {
		opts.MaxRedirects = 5
	}
	log := opts.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Client{opts: opts, log: log, pools: map[poolKey]*pool{}}, nil
}

// Close closes every pooled connection. Subscriptions are closed by their
// owners.
func (c *Client) Close() error {
	c.closed.Store(true)
	c.poolMu.Lock()
	defer c.poolMu.Unlock()
	for _, p := range c.pools {
		p.close()
	}
	return nil
}

// Cluster reports whether the upstream is a cluster, as last discovered.
func (c *Client) Cluster() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.cluster
}

// pool returns the pool for addr and cred, creating it on first use.
func (c *Client) pool(addr string, cred Credentials) (*pool, error) {
	if c.closed.Load() {
		return nil, ErrClosed
	}
	k := poolKey{addr, cred}
	c.poolMu.Lock()
	defer c.poolMu.Unlock()
	p := c.pools[k]
	if p == nil {
		idle := c.opts.IdleTimeout
		if idle < 0 {
			idle = 0
		}
		p = newPool(addr, cred, c.opts.PoolSize, c.opts.DialTimeout, idle)
		c.pools[k] = p
	}
	return p, nil
}

// exec runs cmds pipelined on one connection to addr. With asking set,
// ASKING is sent first and its reply dropped (an error in it is returned in
// place of the first reply). A connection taken from the idle list that
// fails is replaced once, since the server may have closed it meanwhile.
func (c *Client) exec(ctx context.Context, addr string, cred Credentials, asking bool, cmds ...[][]byte) ([]Value, error) {
	p, err := c.pool(addr, cred)
	if err != nil {
		return nil, err
	}
	if asking {
		cmds = append([][][]byte{{[]byte("ASKING")}}, cmds...)
	}
	for attempt := 0; ; attempt++ {
		cn, reused, err := p.get(ctx)
		if err != nil {
			return nil, err
		}
		out, err := cn.do(ctx, cmds...)
		p.put(cn)
		if err != nil {
			if reused && attempt == 0 && ctx.Err() == nil {
				continue
			}
			if c.Cluster() {
				c.refreshAsync() // the node may have failed over
			}
			return nil, err
		}
		if asking {
			if out[0].Kind == KindError {
				out[1] = out[0]
			}
			out = out[1:]
		}
		return out, nil
	}
}

// Do runs one single-key command, routed by key's slot, following MOVED,
// ASK and TRYAGAIN. Error replies are returned as values.
func (c *Client) Do(ctx context.Context, cred Credentials, key []byte, args ...[]byte) (Value, error) {
	c.ensureTopology(ctx)
	return c.doAt(ctx, c.nodeFor(key), cred, args)
}

// doAt runs args starting at addr, following redirects.
func (c *Client) doAt(ctx context.Context, addr string, cred Credentials, args [][]byte) (Value, error) {
	out, err := c.exec(ctx, addr, cred, false, args)
	if err != nil {
		return Value{}, err
	}
	return c.follow(ctx, addr, cred, args, out[0])
}

// follow takes v, the reply addr gave to args, and follows the redirect it
// holds (MOVED, ASK, TRYAGAIN), up to MaxRedirects hops, returning the
// final reply. Any other reply, error replies included, is returned as it
// is.
func (c *Client) follow(ctx context.Context, addr string, cred Credentials, args [][]byte, v Value) (Value, error) {
	for hop := 0; v.Kind == KindError && hop < c.opts.MaxRedirects; hop++ {
		next, asking, ok := c.redirect(ctx, Error(v.Str), addr)
		if !ok {
			return v, nil
		}
		out, err := c.exec(ctx, next, cred, asking, args)
		if err != nil {
			return Value{}, err
		}
		addr, v = next, out[0]
	}
	return v, nil
}

// redirect interprets an error reply. For MOVED it records the new owner
// and schedules a map refresh; for ASK it only points this request at the
// importing node; for TRYAGAIN it waits briefly and retries in place. ok is
// false for any other error.
func (c *Client) redirect(ctx context.Context, e Error, from string) (addr string, asking, ok bool) {
	switch e.Prefix() {
	case "MOVED", "ASK":
		slot, to, good := parseRedirect(string(e), from)
		if !good {
			return "", false, false
		}
		if e.Prefix() == "MOVED" {
			c.learn(slot, to)
			c.refreshAsync()
			return to, false, true
		}
		return to, true, true
	case "TRYAGAIN":
		t := time.NewTimer(25 * time.Millisecond)
		defer t.Stop()
		select {
		case <-t.C:
			return from, false, true
		case <-ctx.Done():
			return "", false, false
		}
	}
	return "", false, false
}

// parseRedirect parses "MOVED <slot> <host:port>" or "ASK ...". An empty
// host means the host of the node that answered, as in Redis.
func parseRedirect(msg, from string) (slot int, addr string, ok bool) {
	f := strings.Fields(msg)
	if len(f) != 3 {
		return 0, "", false
	}
	slot, err := strconv.Atoi(f[1])
	if err != nil || slot < 0 || slot >= SlotCount {
		return 0, "", false
	}
	host, port, err := net.SplitHostPort(f[2])
	if err != nil || port == "" {
		return 0, "", false
	}
	if host == "" {
		if h, _, err := net.SplitHostPort(from); err == nil {
			host = h
		}
	}
	return slot, net.JoinHostPort(host, port), true
}

// learn records that slot is served by addr, after a MOVED.
func (c *Client) learn(slot int, addr string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.cluster {
		c.cluster = true
		c.log.Info("upstream answered MOVED: treating it as a cluster")
	}
	c.slots[slot] = addr
}

// nodeFor returns the node that serves key's slot, or the first known node.
func (c *Client) nodeFor(key []byte) string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.cluster {
		if a := c.slots[Slot(key)]; a != "" {
			return a
		}
	}
	if len(c.nodes) > 0 {
		return c.nodes[0]
	}
	return c.opts.Addrs[0]
}

// ensureTopology loads the topology once; later changes come from MOVED.
// When every node is down it leaves the topology unknown and the request
// goes to the first seed, which reports the failure.
func (c *Client) ensureTopology(ctx context.Context) {
	c.mu.RLock()
	known := c.known
	c.mu.RUnlock()
	if known {
		return
	}
	c.refreshMu.Lock()
	defer c.refreshMu.Unlock()
	c.mu.RLock()
	known = c.known
	c.mu.RUnlock()
	if !known {
		_ = c.refreshLocked(ctx) // failure: requests report the dial error
	}
}

// refreshAsync reloads the slot map in the background, at most once per
// 100 ms.
func (c *Client) refreshAsync() {
	if !c.refreshing.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer c.refreshing.Store(false)
		c.refreshMu.Lock()
		defer c.refreshMu.Unlock()
		if time.Since(c.lastRefresh) < 100*time.Millisecond {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := c.refreshLocked(ctx); err != nil {
			c.log.Warn("upstream topology refresh failed", "err", err)
		}
	}()
}

// Refresh reloads the topology now.
func (c *Client) Refresh(ctx context.Context) error {
	c.refreshMu.Lock()
	defer c.refreshMu.Unlock()
	return c.refreshLocked(ctx)
}

// refreshLocked asks the known nodes, then the seeds, for CLUSTER SLOTS
// until one answers. A node with cluster support disabled makes the client
// a single-node client of that node. The caller holds refreshMu.
func (c *Client) refreshLocked(ctx context.Context) error {
	c.lastRefresh = time.Now()
	c.mu.RLock()
	candidates := append(append([]string(nil), c.nodes...), c.opts.Addrs...)
	c.mu.RUnlock()
	seen := map[string]bool{}
	var lastErr error = errors.New("upstream: no node answered")
	for _, addr := range candidates {
		if seen[addr] {
			continue
		}
		seen[addr] = true
		out, err := c.exec(ctx, addr, c.opts.Credentials, false, [][]byte{[]byte("CLUSTER"), []byte("SLOTS")})
		if err != nil {
			lastErr = err
			continue
		}
		v := out[0]
		if v.Kind == KindError {
			if strings.Contains(strings.ToLower(string(v.Str)), "cluster support disabled") {
				c.mu.Lock()
				c.known, c.cluster, c.nodes = true, false, []string{addr}
				c.mu.Unlock()
				return nil
			}
			lastErr = fmt.Errorf("upstream %s: CLUSTER SLOTS: %w", addr, Error(v.Str))
			continue
		}
		slots, nodes, err := parseClusterSlots(v, addr)
		if err != nil {
			lastErr = err
			continue
		}
		c.mu.Lock()
		changed := !c.cluster || len(nodes) != len(c.nodes)
		c.known, c.cluster, c.slots, c.nodes = true, true, slots, nodes
		c.mu.Unlock()
		if changed {
			c.log.Info("upstream cluster topology loaded", "primaries", len(nodes))
		}
		return nil
	}
	return lastErr
}

// parseClusterSlots turns a CLUSTER SLOTS reply into a slot map and the
// list of primaries. An empty node IP means the host of from.
func parseClusterSlots(v Value, from string) ([SlotCount]string, []string, error) {
	var slots [SlotCount]string
	bad := fmt.Errorf("upstream %s: %w: CLUSTER SLOTS", from, errProtocol)
	if v.Kind != KindArray {
		return slots, nil, bad
	}
	fromHost, _, _ := net.SplitHostPort(from)
	var nodes []string
	seen := map[string]bool{}
	for _, r := range v.Array {
		if r.Kind != KindArray || len(r.Array) < 3 || r.Array[0].Kind != KindInt || r.Array[1].Kind != KindInt {
			return slots, nil, bad
		}
		lo, hi := r.Array[0].Int, r.Array[1].Int
		n := r.Array[2]
		if lo < 0 || hi >= SlotCount || lo > hi || n.Kind != KindArray || len(n.Array) < 2 || n.Array[1].Kind != KindInt {
			return slots, nil, bad
		}
		host := string(n.Array[0].Str)
		if host == "" || host == "?" {
			host = fromHost
		}
		addr := net.JoinHostPort(host, strconv.FormatInt(n.Array[1].Int, 10))
		for s := lo; s <= hi; s++ {
			slots[s] = addr
		}
		if !seen[addr] {
			seen[addr] = true
			nodes = append(nodes, addr)
		}
	}
	if len(nodes) == 0 {
		return slots, nil, fmt.Errorf("upstream %s: cluster has no slots assigned", from)
	}
	return slots, nodes, nil
}

// Ping checks that the node serving no particular key answers PING with the
// default credentials.
func (c *Client) Ping(ctx context.Context) error {
	v, err := c.Do(ctx, c.opts.Credentials, nil, []byte("PING"))
	if err != nil {
		return err
	}
	return v.Err()
}

// MGet reads keys. On a cluster the keys are grouped by slot, the groups
// for one node are pipelined on one connection, the nodes are asked in
// parallel, and a group that is redirected is retried through Do. Each
// result is a bulk string or a null.
func (c *Client) MGet(ctx context.Context, cred Credentials, keys [][]byte) ([]Value, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	c.ensureTopology(ctx)
	if !c.Cluster() {
		return c.mgetGroup(ctx, cred, keys)
	}
	type group struct {
		idx  []int
		keys [][]byte
	}
	bySlot := map[int]*group{}
	var order []int
	for i, k := range keys {
		s := Slot(k)
		g := bySlot[s]
		if g == nil {
			g = &group{}
			bySlot[s] = g
			order = append(order, s)
		}
		g.idx = append(g.idx, i)
		g.keys = append(g.keys, k)
	}
	byNode := map[string][]*group{}
	for _, s := range order {
		g := bySlot[s]
		addr := c.nodeFor(g.keys[0])
		byNode[addr] = append(byNode[addr], g)
	}
	out := make([]Value, len(keys))
	var wg sync.WaitGroup
	var errMu sync.Mutex
	var firstErr error
	for addr, groups := range byNode {
		wg.Go(func() {
			cmds := make([][][]byte, len(groups))
			for i, g := range groups {
				cmds[i] = mgetArgs(g.keys)
			}
			replies, err := c.exec(ctx, addr, cred, false, cmds...)
			for i, g := range groups {
				var v Value
				if err == nil {
					v = replies[i]
					if v.Kind == KindError {
						// Redirected or failed: retry this group alone.
						v, err = c.doAt(ctx, addr, cred, cmds[i])
					}
				}
				if err == nil {
					err = checkMGet(v, len(g.keys))
				}
				if err != nil {
					errMu.Lock()
					if firstErr == nil {
						firstErr = err
					}
					errMu.Unlock()
					return
				}
				for j, at := range g.idx {
					out[at] = v.Array[j]
				}
			}
		})
	}
	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}
	return out, nil
}

// mgetGroup runs one MGET for keys that share a node (and, on a cluster, a
// slot).
func (c *Client) mgetGroup(ctx context.Context, cred Credentials, keys [][]byte) ([]Value, error) {
	v, err := c.doAt(ctx, c.nodeFor(keys[0]), cred, mgetArgs(keys))
	if err != nil {
		return nil, err
	}
	if err := checkMGet(v, len(keys)); err != nil {
		return nil, err
	}
	return v.Array, nil
}

// mgetArgs builds MGET keys....
func mgetArgs(keys [][]byte) [][]byte {
	args := make([][]byte, 0, len(keys)+1)
	args = append(args, []byte("MGET"))
	return append(args, keys...)
}

// checkMGet turns an error reply into an Error and checks the reply shape.
func checkMGet(v Value, n int) error {
	if err := v.Err(); err != nil {
		return err
	}
	if v.Kind != KindArray || len(v.Array) != n {
		return fmt.Errorf("%w: MGET reply", errProtocol)
	}
	return nil
}
