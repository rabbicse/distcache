// The Cluster type: construction, shutdown and the locking discipline.

package cluster

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// Cluster is this node's membership in a cluster. Create it with New, then
// call Start. All methods are safe for concurrent use.
type Cluster struct {
	cfg    Config
	timing Timing
	host   Host
	log    *slog.Logger

	listeners []net.Listener
	// listenPort is the port of the first bus listener.
	listenPort int
	ctx        context.Context
	cancel     context.CancelFunc
	wg         sync.WaitGroup

	snap atomic.Pointer[Snapshot]

	// saveMu serializes writes of nodes.conf. Lock order: saveMu, then mu.
	saveMu sync.Mutex

	// mu guards everything below. Take it with lock and release it with
	// unlock, which publishes, saves and delivers what the critical section
	// changed.
	mu      sync.Mutex
	started bool
	closed  bool

	nodes  map[string]*node
	myself *node
	owner  [NumSlots]*node
	// migrating[s] is the node slot s is being moved to, importing[s] the
	// node it is being received from.
	migrating [NumSlots]*node
	importing [NumSlots]*node
	// unclaimed holds slots whose recorded owner no longer claims them; any
	// claimant may take them, whatever its config epoch.
	unclaimed slotBitmap

	currentEpoch  uint64
	lastVoteEpoch uint64

	stateOK      bool
	startTime    time.Time
	minorityTime time.Time

	nodeTimeout       time.Duration
	partialCoverage   bool
	replicaNoFailover bool
	announceIP        string

	// myOffset and primaryDown are the latest values read from the Host.
	myOffset    int64
	primaryDown time.Duration

	// conns holds every open bus connection, so Close can break them.
	conns map[net.Conn]struct{}
	links map[*link]struct{}
	// forgotten maps the ID of a forgotten node to when it may return.
	forgotten map[string]time.Time

	election election
	manual   manualFailover

	lastRandomPing time.Time

	statsSent     [numMessageTypes]uint64
	statsReceived [numMessageTypes]uint64
	linksOverflow atomic.Uint64

	// Deferred effects of the current critical section.
	needSave    bool
	needPublish bool
	// afterSave runs once the state is on disk (a vote must be durable
	// before it is cast).
	afterSave []func()

	// actions are Host calls not yet made; draining is true while a
	// goroutine is making them.
	actions  []func()
	draining bool
	// promoting counts BecomePrimary calls not yet returned.
	promoting int
}

// New returns a cluster node: it loads cfg.File, or creates a new identity if
// the file does not exist, and binds the bus listeners. Nothing talks to
// other nodes until Start.
func New(cfg Config, host Host) (*Cluster, error) {
	if host == nil {
		return nil, errors.New("cluster: nil Host")
	}
	if cfg.Port <= 0 || cfg.Port > 65535 {
		return nil, fmt.Errorf("cluster: invalid port %d", cfg.Port)
	}
	if len(cfg.BusListen) == 0 {
		return nil, errors.New("cluster: no bus address to listen on")
	}
	if !validHost(cfg.AnnounceIP) {
		return nil, fmt.Errorf("cluster: invalid cluster-announce-ip %q", cfg.AnnounceIP)
	}
	if cfg.NodeTimeout <= 0 {
		cfg.NodeTimeout = DefaultNodeTimeout
	}
	log := cfg.Logger
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelError + 100}))
	}
	c := &Cluster{
		cfg:               cfg,
		timing:            cfg.Timing.withDefaults(),
		host:              host,
		log:               log,
		nodes:             make(map[string]*node),
		conns:             make(map[net.Conn]struct{}),
		links:             make(map[*link]struct{}),
		forgotten:         make(map[string]time.Time),
		nodeTimeout:       cfg.NodeTimeout,
		partialCoverage:   cfg.AllowPartialCoverage,
		replicaNoFailover: cfg.ReplicaNoFailover,
		announceIP:        cfg.AnnounceIP,
		startTime:         time.Now(),
	}
	c.ctx, c.cancel = context.WithCancel(context.Background())

	loaded := false
	if cfg.File != "" {
		var err error
		if loaded, err = c.load(cfg.File); err != nil {
			c.cancel()
			return nil, err
		}
	}
	if !loaded {
		me := &node{id: newID(), shardID: newID(), flags: FlagMyself | FlagPrimary, created: time.Now()}
		c.nodes[me.id] = me
		c.myself = me
	}

	for _, addr := range cfg.BusListen {
		l, err := net.Listen("tcp", addr)
		if err != nil {
			c.closeListeners()
			c.cancel()
			return nil, fmt.Errorf("cluster: bus listen: %w", err)
		}
		c.listeners = append(c.listeners, l)
	}
	if a, ok := c.listeners[0].Addr().(*net.TCPAddr); ok {
		c.listenPort = a.Port
	}

	c.setMyAddressLocked(cfg.AnnounceIP, cfg.AnnouncePort, cfg.AnnounceAltPort, cfg.AnnounceBusPort)
	if c.replicaNoFailover {
		c.myself.flags |= FlagNoFailover
	} else {
		c.myself.flags &^= FlagNoFailover
	}
	c.updateStateLocked(time.Now())
	c.publishLocked()
	c.needPublish = false
	c.needSave = false
	if err := c.save(); err != nil {
		c.closeListeners()
		c.cancel()
		return nil, err
	}
	return c, nil
}

// setMyAddressLocked applies the announce settings to the local node.
func (c *Cluster) setMyAddressLocked(ip string, port, altPort, busPort int) {
	me := c.myself
	if ip != "" {
		me.ip = ip
	}
	me.port = c.cfg.Port
	if port > 0 {
		me.port = port
	}
	me.altPort, me.altKnown = c.cfg.AltPort, true
	if altPort > 0 {
		me.altPort = altPort
	}
	me.busPort = c.listenPort
	if busPort > 0 {
		me.busPort = busPort
	}
	c.changedLocked()
}

// Start begins accepting bus connections and talking to the known nodes. If
// nodes.conf says this node is a replica, the Host is told to follow its
// primary before Start returns.
func (c *Cluster) Start() {
	c.lock()
	if c.started || c.closed {
		c.unlock()
		return
	}
	c.started = true
	c.startTime = time.Now()
	if p := c.myself.primary; c.myself.isReplica() && p != nil {
		c.followLocked(p)
	}
	for _, l := range c.listeners {
		c.wg.Add(1)
		go c.acceptLoop(l)
	}
	c.wg.Add(1)
	go c.timerLoop()
	c.unlock()
}

// Close stops the cluster: it closes the bus, waits for every goroutine the
// cluster started and drops undelivered Host calls. It does not wait for a
// Host call being made by a caller of an operation. It must not be called
// from a Host method.
func (c *Cluster) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	c.actions = nil
	c.cancel()
	for l := range c.links {
		l.close()
	}
	for conn := range c.conns {
		_ = conn.Close() // best-effort: teardown
	}
	c.mu.Unlock()
	c.closeListeners()
	c.wg.Wait()
	return c.save()
}

// closeListeners closes the bus listeners.
func (c *Cluster) closeListeners() {
	for _, l := range c.listeners {
		_ = l.Close() // best-effort: teardown
	}
}

// lock acquires mu.
func (c *Cluster) lock() { c.mu.Lock() }

// unlock publishes a new snapshot if routing changed, releases mu, and then
// saves nodes.conf and makes the queued Host calls.
func (c *Cluster) unlock() {
	if c.needPublish {
		c.needPublish = false
		c.publishLocked()
	}
	save, after := c.needSave, c.afterSave
	c.needSave, c.afterSave = false, nil
	c.mu.Unlock()
	if save {
		if err := c.save(); err != nil {
			c.log.Error("saving the cluster config failed", "err", err)
			after = nil
		}
	}
	for _, f := range after {
		f()
	}
	c.runActions()
}

// changedLocked records that persistent state changed.
func (c *Cluster) changedLocked() {
	c.needSave = true
	c.needPublish = true
}

// queueLocked queues a Host call to be made without locks.
func (c *Cluster) queueLocked(f func()) {
	if !c.closed {
		c.actions = append(c.actions, f)
	}
}

// runActions makes the queued Host calls in order. Only one goroutine does so
// at a time; others, including a Host method calling back into the cluster,
// leave their calls on the queue for it.
func (c *Cluster) runActions() {
	c.mu.Lock()
	if c.draining {
		c.mu.Unlock()
		return
	}
	c.draining = true
	for len(c.actions) > 0 && !c.closed {
		f := c.actions[0]
		c.actions[0] = nil
		c.actions = c.actions[1:]
		c.mu.Unlock()
		f()
		c.mu.Lock()
	}
	c.draining = false
	c.mu.Unlock()
}

// followLocked queues a FollowPrimary call for p.
func (c *Cluster) followLocked(p *node) {
	ip, port := p.ip, p.port
	if ip == "" || port == 0 {
		return
	}
	c.queueLocked(func() { c.host.FollowPrimary(ip, port) })
}

// becomePrimaryLocked queues a BecomePrimary call and marks the cluster not
// ok until it has returned.
func (c *Cluster) becomePrimaryLocked() {
	if c.closed {
		return
	}
	c.promoting++
	c.needPublish = true
	c.queueLocked(func() {
		c.host.BecomePrimary()
		c.lock()
		c.promoting--
		c.needPublish = true
		c.unlock()
	})
}

// BusPort returns the port the bus listens on.
func (c *Cluster) BusPort() int { return c.listenPort }

// SetNodeTimeout changes cluster-node-timeout.
func (c *Cluster) SetNodeTimeout(d time.Duration) {
	if d <= 0 {
		return
	}
	c.lock()
	c.nodeTimeout = d
	c.unlock()
}

// SetAllowPartialCoverage changes cluster-require-full-coverage (allow is the
// negation of the directive).
func (c *Cluster) SetAllowPartialCoverage(allow bool) {
	c.lock()
	c.partialCoverage = allow
	c.updateStateLocked(time.Now())
	c.unlock()
}

// SetReplicaNoFailover changes cluster-replica-no-failover.
func (c *Cluster) SetReplicaNoFailover(no bool) {
	c.lock()
	c.replicaNoFailover = no
	if no {
		c.myself.flags |= FlagNoFailover
	} else {
		c.myself.flags &^= FlagNoFailover
	}
	c.changedLocked()
	c.unlock()
}

// SetAnnounce changes the announced address: cluster-announce-ip, the client
// port (Config.AnnouncePort), the client port of the other kind
// (Config.AnnounceAltPort) and the bus port; empty or zero restores the
// default. An ip that is not a valid address is ignored.
func (c *Cluster) SetAnnounce(ip string, port, altPort, busPort int) {
	if !validHost(ip) {
		return
	}
	c.lock()
	if ip == "" && c.announceIP != "" {
		c.myself.ip = "" // learn it again from the peers
	}
	c.announceIP = ip
	c.setMyAddressLocked(ip, port, altPort, busPort)
	c.unlock()
}

// tlsBus reports whether the bus is TLS (tls-cluster yes), in which case a
// node's port is its TLS port and its altPort its plain port.
func (c *Cluster) tlsBus() bool { return c.cfg.ServerTLS != nil }

// clientPort returns the port of n to give a client, as Redis does: a
// client connected over TLS gets n's TLS port and any other its plain port,
// whether or not the bus is TLS, and 0 when n has no port of that kind (a
// TLS-only node to a plain client). Only while n's other port is unknown (a
// node that predates the heartbeat extension, or one not yet heard from) is
// the one port known, n.port, given to every client.
func (c *Cluster) clientPort(n *node, tlsClient bool) int {
	if !n.altKnown {
		return n.port
	}
	plainPort, tlsPort := c.plainAndTLSPorts(n)
	if tlsClient {
		return tlsPort
	}
	return plainPort
}

// plainAndTLSPorts returns n's plain and TLS client ports, 0 for one it has
// not announced.
func (c *Cluster) plainAndTLSPorts(n *node) (plainPort, tlsPort int) {
	if c.tlsBus() {
		return n.altPort, n.port
	}
	return n.port, n.altPort
}
