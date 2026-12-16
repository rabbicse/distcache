// Cluster mode: starting the node's cluster membership and the Host the
// cluster package reaches the server through.

package server

import (
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/rabbicse/distcache/src/internal/cluster"
	"github.com/rabbicse/distcache/src/internal/storage"
)

// SetClusterTiming overrides the delays of the cluster protocol (how long a
// new primary waits before it reports the cluster ok, election delays, ...).
// Tests shorten them; call it before Start. It has no effect with cluster
// mode off.
func (s *Server) SetClusterTiming(t cluster.Timing) { s.clusterTiming = t }

// ClusterBusPort returns the port the cluster bus listens on, or 0 when
// cluster mode is off or the server has not started.
func (s *Server) ClusterBusPort() int {
	if s.cluster == nil {
		return 0
	}
	return s.cluster.BusPort()
}

// serverMode is the mode HELLO and INFO report.
func (s *Server) serverMode() string {
	if s.cluster != nil {
		return "cluster"
	}
	return "standalone"
}

// clusterConnections is INFO's cluster_connections: one link each way to
// every other node, as Redis counts it.
func (s *Server) clusterConnections() int {
	if s.cluster == nil {
		return 0
	}
	return (s.cluster.KnownNodes() - 1) * 2
}

// startCluster creates and starts the cluster membership once the data
// listeners lns are bound. The bus listens on the same addresses, on
// cluster-port, or the data port plus 10000. A server started on port 0 (a
// random port, as tests do) with cluster-port 0 takes a random bus port too,
// since port+10000 could be out of range.
//
// With tls-cluster yes the bus speaks TLS and the default bus port is
// tls-port plus 10000. As in Redis, the node announces both its client
// ports whatever tls-cluster says, and MOVED, ASK, CLUSTER SLOTS, NODES and
// REPLICAS give a client connected over TLS the TLS ports and one on the
// plain port the plain ports (0 for a node without one).
func (s *Server) startCluster(lns []net.Listener) error {
	if s.cfg.ReplicaOf != "" {
		return errors.New("replicaof directive not allowed in cluster mode")
	}
	t := s.cfg.TLS()
	var hosts, tlsHosts []string
	plainPort, tlsPort := 0, 0
	for _, ln := range lns {
		a, ok := ln.Addr().(*net.TCPAddr)
		if !ok {
			continue
		}
		if _, isTLS := ln.(tlsListener); isTLS {
			if tlsPort == 0 {
				tlsPort = a.Port
			}
			tlsHosts = append(tlsHosts, a.IP.String())
			continue
		}
		if plainPort == 0 {
			plainPort = a.Port
		}
		hosts = append(hosts, a.IP.String())
	}
	if len(hosts) == 0 {
		hosts = tlsHosts // a TLS-only server: the bus binds the same addresses
	}
	if len(hosts) == 0 {
		return errors.New("cluster mode needs a TCP listener")
	}
	dataPort, altPort, configuredPort := plainPort, tlsPort, s.cfg.Port
	if t.Cluster {
		dataPort, altPort, configuredPort = tlsPort, plainPort, t.Port
	}
	if dataPort == 0 {
		if t.Cluster {
			return errors.New("tls-cluster yes needs a tls-port")
		}
		return errors.New("cluster mode needs a plain TCP listener; set port, or tls-cluster yes for a TLS-only node")
	}
	busPort := s.cfg.Cluster.Port
	if busPort == 0 && configuredPort != 0 {
		busPort = dataPort + 10000
		if busPort > 65535 {
			return fmt.Errorf("cluster bus port %d (port + 10000) is out of range; set cluster-port", busPort)
		}
	}
	listen := make([]string, len(hosts))
	for i, h := range hosts {
		listen[i] = net.JoinHostPort(h, strconv.Itoa(busPort))
		if busPort == 0 && i > 0 {
			// One random port must serve every address: the first decides.
			listen = listen[:1]
			break
		}
	}
	file := s.cfg.Cluster.ConfigFile
	if !filepath.IsAbs(file) {
		file = filepath.Join(s.cfg.Dir, file)
	}
	cs := &s.cfg.Cluster
	announcePort, announceAltPort := s.clusterAnnouncePorts()
	c, err := cluster.New(cluster.Config{
		File:                 file,
		BusListen:            listen,
		Port:                 dataPort,
		AltPort:              altPort,
		AnnounceIP:           s.cfg.ClusterAnnounceIP(),
		AnnouncePort:         announcePort,
		AnnounceAltPort:      announceAltPort,
		AnnounceBusPort:      int(cs.AnnounceBusPort.Load()),
		NodeTimeout:          time.Duration(cs.NodeTimeout.Load()) * time.Millisecond,
		AllowPartialCoverage: !cs.RequireFullCoverage.Load(),
		ReplicaNoFailover:    cs.ReplicaNoFailover.Load(),
		Password:             s.cfg.RequirePass,
		ServerTLS:            busTLS(t.Cluster, s.tlsBusServerConfig),
		ClientTLS:            busTLS(t.Cluster, s.tlsClientConfig),
		Logger:               s.log.With("component", "cluster"),
		Timing:               s.clusterTiming,
	}, clusterHost{s})
	if err != nil {
		return err
	}
	s.cluster = c
	c.Start()
	s.log.Info("cluster mode enabled", "bus_port", c.BusPort(), "config_file", file)
	return nil
}

// clusterAnnouncePorts returns the client ports this node announces in
// place of its real ones, 0 meaning the real port: port is the one of the
// bus's kind (cluster.Config.AnnouncePort) and alt the other
// (cluster.Config.AnnounceAltPort). As redis.conf documents, with
// tls-cluster yes cluster-announce-tls-port is the TLS port and
// cluster-announce-port the plain one, except that without
// cluster-announce-tls-port, cluster-announce-port names the TLS port. With
// tls-cluster no cluster-announce-port is the plain port and
// cluster-announce-tls-port the TLS one, which TLS clients are given.
func (s *Server) clusterAnnouncePorts() (port, alt int) {
	cs := &s.cfg.Cluster
	plain, tlsPort := int(cs.AnnouncePort.Load()), int(cs.AnnounceTLSPort.Load())
	if !s.cfg.TLS().Cluster {
		return plain, tlsPort
	}
	if tlsPort != 0 {
		return tlsPort, plain
	}
	return plain, 0
}

// busTLS returns f when the cluster bus uses TLS (on), else nil.
func busTLS(on bool, f func() *tls.Config) func() *tls.Config {
	if !on {
		return nil
	}
	return f
}

// applyClusterConfig passes a runtime change of a cluster-* parameter on to
// the cluster. It does nothing with cluster mode off.
func (s *Server) applyClusterConfig(name string) {
	c := s.cluster
	if c == nil {
		return
	}
	cs := &s.cfg.Cluster
	switch name {
	case "cluster-node-timeout":
		c.SetNodeTimeout(time.Duration(cs.NodeTimeout.Load()) * time.Millisecond)
	case "cluster-require-full-coverage":
		c.SetAllowPartialCoverage(!cs.RequireFullCoverage.Load())
	case "cluster-replica-no-failover":
		c.SetReplicaNoFailover(cs.ReplicaNoFailover.Load())
	case "cluster-announce-ip", "cluster-announce-port", "cluster-announce-bus-port", "cluster-announce-tls-port":
		port, alt := s.clusterAnnouncePorts()
		c.SetAnnounce(s.cfg.ClusterAnnounceIP(), port, alt, int(cs.AnnounceBusPort.Load()))
	}
}

// clusterHasKeys reports whether the dataset holds any key (cluster mode has
// database 0 only).
func (s *Server) clusterHasKeys() bool { return s.keyspace.DBSize(0) > 0 }

// countKeysInSlot returns the number of keys of database 0 in slot. Only the
// shard of the slot is read.
func (s *Server) countKeysInSlot(slot int) int {
	ks := s.keyspace
	i := ks.ShardOfSlot(slot)
	n := 0
	ks.LockShard(i, false)
	ks.ForEachInShard(i, 0, func(k string, _ *storage.Entry) bool {
		if int(cluster.Slot(k)) == slot {
			n++
		}
		return true
	})
	ks.UnlockShard(i, false)
	return n
}

// keysInSlot returns up to max keys of database 0 in slot.
func (s *Server) keysInSlot(slot int, max int64) []string {
	ks := s.keyspace
	i := ks.ShardOfSlot(slot)
	var out []string
	if max <= 0 {
		return out
	}
	ks.LockShard(i, false)
	ks.ForEachInShard(i, 0, func(k string, _ *storage.Entry) bool {
		if int(cluster.Slot(k)) == slot {
			out = append(out, k)
		}
		return int64(len(out)) < max
	})
	ks.UnlockShard(i, false)
	return out
}

// flushForClusterReset empties the dataset of a replica that CLUSTER RESET
// turned into an empty primary. Nothing is propagated: the node has no
// replicas of its own data yet.
func (s *Server) flushForClusterReset() {
	ks := s.keyspace
	ks.HoldSnapshots()
	ks.LockAll(true)
	ks.FlushAll()
	s.flushModuleStates(-1)
	ks.UnlockAll(true)
	ks.ReleaseSnapshots()
	s.watches.touchDB(-1)
	s.trackFlush()
	s.blocker.signalAll()
}

// dropSlot deletes every key of slot, propagating a DEL for each, as Redis's
// delKeysInSlot does when the node loses the slot. Watchers and client caches
// see the keys change; subscribers to keyspace events are not told, since the
// keys were moved rather than deleted.
func (s *Server) dropSlot(slot int) {
	ks := s.keyspace
	i := ks.ShardOfSlot(slot)
	db := s.newDB(nil, true, s.Now().UnixMilli())
	ks.LockShard(i, true)
	var keys []string
	ks.ForEachInShard(i, 0, func(k string, _ *storage.Entry) bool {
		if int(cluster.Slot(k)) == slot {
			keys = append(keys, k)
		}
		return true
	})
	if len(keys) == 0 {
		ks.UnlockShard(i, true)
		return
	}
	cmds := make([]propagatedCommand, 0, len(keys))
	snap := ks.SnapshotActive()
	for _, k := range keys {
		if snap {
			db.Preserve(k)
		}
		db.Delete(k)
		if s.keyObservers != nil {
			s.observeKey(0, k, nil)
		}
		cmds = append(cmds, propagatedCommand{db: 0, args: [][]byte{[]byte("DEL"), []byte(k)}})
	}
	s.propagator.propagate(cmds, false)
	ks.UnlockShard(i, true)
	s.watches.touchNow(0, keys)
	for _, k := range keys {
		s.trackInvalidateKey(k)
	}
}

// clusterPause is the state of a write pause a manual cluster failover asked
// for (Host.PauseWrites). It drives Server.failoverPaused, which FAILOVER
// uses outside cluster mode; FAILOVER is refused in cluster mode, so the two
// never meet.
type clusterPause struct {
	mu    sync.Mutex
	timer *time.Timer
	// gen identifies the current pause, so a stale timer does not end a
	// newer one.
	gen uint64
}

// clusterHost is the cluster.Host of a server: the cluster package reaches
// the replication code, the write pause, pub/sub and the keyspace through it.
type clusterHost struct{ s *Server }

// ReplicationOffset returns master_repl_offset, which on a replica is the
// offset processed from its primary.
func (h clusterHost) ReplicationOffset() int64 { return h.s.propagator.offsetValue() }

// PrimaryLinkDownFor returns how long a replica has gone without hearing
// from its primary: zero while the link is up or on a primary, and a very
// long time for a replica that never synchronized.
func (h clusterHost) PrimaryLinkDownFor() time.Duration {
	r := h.s.replication
	if !r.isReplica() || r.linkUp.Load() {
		return 0
	}
	last := r.lastIO.Load()
	if last == 0 {
		return 1 << 62
	}
	return time.Since(time.Unix(last, 0))
}

// FollowPrimary makes the server a replica of host:port, unless it already
// follows that address. It does not wait for the old link to stop: the new
// link waits for it before it synchronizes.
func (h clusterHost) FollowPrimary(host string, port int) {
	r := h.s.replication
	p := strconv.Itoa(port)
	r.mu.Lock()
	same := r.isReplica() && r.masterHost == host && r.masterPort == p
	r.mu.Unlock()
	if same {
		return
	}
	h.s.log.Info("cluster: following a new primary", "host", host, "port", port)
	r.startReplica(host, p, false, nil)
}

// BecomePrimary is REPLICAOF NO ONE. It does not wait for the old link's
// last batch: the call may come from a client goroutine inside EXEC, whose
// shard locks that batch could need.
func (h clusterHost) BecomePrimary() {
	if h.s.replication.isReplica() {
		h.s.log.Info("cluster: promoted to primary")
		h.s.replication.promote(false, nil)
	}
}

// PauseWrites holds back client writes until ResumeWrites or until, and
// returns once every write already past the pause check has finished.
func (h clusterHost) PauseWrites(until time.Time) {
	s := h.s
	pause := &s.clusterPause
	pause.mu.Lock()
	pause.gen++
	gen := pause.gen
	if pause.timer != nil {
		pause.timer.Stop()
	}
	s.failoverPaused.Store(true)
	pause.timer = time.AfterFunc(time.Until(until), func() {
		pause.mu.Lock()
		if pause.gen == gen {
			pause.timer = nil
			s.failoverPaused.Store(false)
		}
		pause.mu.Unlock()
	})
	pause.mu.Unlock()
	s.drainPausedWrites(until)
}

// ResumeWrites ends the pause PauseWrites started.
func (h clusterHost) ResumeWrites() {
	s := h.s
	pause := &s.clusterPause
	pause.mu.Lock()
	pause.gen++
	if pause.timer != nil {
		pause.timer.Stop()
		pause.timer = nil
	}
	s.failoverPaused.Store(false)
	pause.mu.Unlock()
}

// DeliverPublish delivers a message published on another node to the local
// subscribers.
func (h clusterHost) DeliverPublish(channel, message []byte, sharded bool) {
	h.s.publish(channel, message, sharded)
}

// DropSlots deletes the keys of slots this node lost to another primary.
func (h clusterHost) DropSlots(slots []uint16) {
	for _, slot := range slots {
		h.s.dropSlot(int(slot))
	}
}

// drainPausedWrites waits until no client or in-process session is executing
// a write that passed the pause check before the pause was set, the pause
// ends, the deadline passes or the server stops.
func (s *Server) drainPausedWrites(until time.Time) {
	s.clientsMu.RLock()
	cs := make([]*Client, 0, len(s.clients)+len(s.sessions))
	for _, c := range s.clients {
		cs = append(cs, c)
	}
	for c := range s.sessions {
		cs = append(cs, c)
	}
	s.clientsMu.RUnlock()
	for _, c := range cs {
		for c.inflight.Load() {
			if s.execStopped.Load() || !s.failoverPaused.Load() || !time.Now().Before(until) {
				return
			}
			time.Sleep(time.Millisecond)
		}
	}
}
