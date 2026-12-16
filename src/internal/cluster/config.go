// Configuration of a cluster node.

package cluster

import (
	"crypto/tls"
	"log/slog"
	"time"
)

// DefaultNodeTimeout is the default of cluster-node-timeout.
const DefaultNodeTimeout = 15 * time.Second

// Config configures a Cluster. The zero value of each field is a usable
// default except for Port and BusListen.
type Config struct {
	// File is the path of nodes.conf. Empty keeps the state in memory only.
	File string
	// BusListen lists the host:port addresses the bus listens on. A port of 0
	// picks a free port (tests); the server passes cluster-port, or the data
	// port plus 10000. All entries should use the same port.
	BusListen []string
	// Port is the data (client) port of this node: its tls-port when the
	// bus is TLS (ServerTLS set), as in Redis.
	Port int

	// AnnounceIP is cluster-announce-ip. Empty means other nodes use the
	// address they see, and this node learns its own from them.
	AnnounceIP string
	// AnnouncePort is cluster-announce-port; 0 means Port.
	AnnouncePort int
	// AltPort is the client port of the other kind than Port: the plain
	// port when the bus is TLS (ServerTLS set, Port being tls-port), else
	// the TLS port; 0 when the node has none. Clients connected over the
	// other kind are given it (see Cluster.NodesText).
	AltPort int
	// AnnounceAltPort replaces AltPort in what the node announces; 0 means
	// AltPort.
	AnnounceAltPort int
	// AnnounceBusPort is cluster-announce-bus-port; 0 means the port the bus
	// listens on.
	AnnounceBusPort int

	// NodeTimeout is cluster-node-timeout; 0 means DefaultNodeTimeout.
	NodeTimeout time.Duration
	// AllowPartialCoverage is "cluster-require-full-coverage no": keep
	// serving while some slots are unserved.
	AllowPartialCoverage bool
	// ReplicaNoFailover is cluster-replica-no-failover.
	ReplicaNoFailover bool

	// Password returns the current requirepass, or "" for none. When it is
	// not empty both ends of a new bus connection must prove they know it.
	// It may be nil, and must be safe to call from any goroutine; it is
	// called when a connection is set up.
	Password func() string

	// ServerTLS, when not nil, makes the bus TLS (tls-cluster): it returns
	// the configuration for an incoming connection, which should require
	// and verify a client certificate. ClientTLS returns the one for an
	// outgoing connection. Both are called for each new connection, so a
	// changed configuration applies to the next link; a nil result refuses
	// the connection. They must be safe to call from any goroutine.
	ServerTLS, ClientTLS func() *tls.Config

	// Logger receives the cluster's log; nil discards it.
	Logger *slog.Logger

	// Timing overrides internal delays; tests shorten them.
	Timing Timing
}

// Timing holds the delays of the cluster protocol. For every field zero means
// the default and a negative value means none.
type Timing struct {
	// Tick is the period of the timer that pings nodes and detects
	// failures (default 100ms).
	Tick time.Duration
	// WritableDelay is how long a primary waits after starting before it
	// reports the cluster ok, so that it first learns of a newer
	// configuration (default 2s).
	WritableDelay time.Duration
	// RejoinDelayMax and RejoinDelayMin bound how long a primary that was cut
	// off from the majority waits after rejoining before it accepts writes:
	// the node timeout clamped to this range (defaults 5s and 500ms).
	RejoinDelayMax, RejoinDelayMin time.Duration
	// ElectionDelay is the fixed delay before a replica asks for votes
	// (default 500ms).
	ElectionDelay time.Duration
	// ElectionJitter is the bound of the random delay added to it (default
	// 500ms).
	ElectionJitter time.Duration
	// RankDelay is added once per replica of the same primary that has newer
	// data (default 1s).
	RankDelay time.Duration
	// MinElectionTimeout is the least time an election waits for votes; the
	// timeout is twice the node timeout if that is more (default 2s). A new
	// election starts no sooner than twice the timeout.
	MinElectionTimeout time.Duration
	// ManualFailoverTimeout bounds a CLUSTER FAILOVER (default 5s). The
	// primary pauses writes for up to twice this.
	ManualFailoverTimeout time.Duration
	// MinHandshakeTimeout is the least time a MEET is retried; the node
	// timeout is used if it is more (default 1s).
	MinHandshakeTimeout time.Duration
	// ForgetTTL is how long gossip cannot bring back a forgotten node
	// (default 60s).
	ForgetTTL time.Duration
	// ReplicaPingPeriod is repl-ping-replica-period, used to judge whether a
	// replica's data is too old to take over (default 10s).
	ReplicaPingPeriod time.Duration
}

// withDefaults returns t with zero fields set to their defaults and negative
// ones to zero.
func (t Timing) withDefaults() Timing {
	def := func(v *time.Duration, d time.Duration) {
		switch {
		case *v == 0:
			*v = d
		case *v < 0:
			*v = 0
		}
	}
	def(&t.Tick, 100*time.Millisecond)
	if t.Tick <= 0 {
		t.Tick = 100 * time.Millisecond
	}
	def(&t.WritableDelay, 2*time.Second)
	def(&t.RejoinDelayMax, 5*time.Second)
	def(&t.RejoinDelayMin, 500*time.Millisecond)
	def(&t.ElectionDelay, 500*time.Millisecond)
	def(&t.ElectionJitter, 500*time.Millisecond)
	def(&t.RankDelay, time.Second)
	def(&t.MinElectionTimeout, 2*time.Second)
	def(&t.ManualFailoverTimeout, 5*time.Second)
	def(&t.MinHandshakeTimeout, time.Second)
	def(&t.ForgetTTL, time.Minute)
	def(&t.ReplicaPingPeriod, 10*time.Second)
	return t
}
