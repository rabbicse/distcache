// Package server implements the DistCache network server: connection
// handling, the command dispatcher and every Redis command family.
package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/rabbicse/distcache/src/internal/cluster"
	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/logger"
	"github.com/rabbicse/distcache/src/internal/storage"
)

// Version is the DistCache version. It is a variable so release builds can
// set it with -ldflags "-X .../internal/server.Version=x.y.z" (see
// scripts/release.sh).
var Version = "2.1.0"

// RedisVersion is the Redis version whose command set and replies DistCache
// implements (reported to clients).
const RedisVersion = "8.4.0"

// stats holds the server counters INFO reports. The ones every command or
// socket write updates are striped instead (Server.hot, stripes.go).
type stats struct {
	connections       atomic.Int64
	rejected          atomic.Int64
	expiredKeys       atomic.Int64
	evictedKeys       atomic.Int64
	pubsubMessages    atomic.Int64
	errorReplies      atomic.Int64
	totalBlocking     atomic.Int64
	opsSamples        [16]int64
	opsSampleIdx      int
	lastOpsCount      int64
	instantaneousOps  atomic.Int64
	expiredStalePerc  atomic.Int64
	totalReadsProc    atomic.Int64
	totalWritesProc   atomic.Int64
	syncFull          atomic.Int64
	syncPartialOK     atomic.Int64
	syncPartialErr    atomic.Int64
	evictedClients    atomic.Int64
	unexpectedErrors  atomic.Int64
	dirtySinceSave    atomic.Int64
	lastSaveTime      atomic.Int64
	lastBgsaveOK      atomic.Bool
	lastBgsaveSeconds atomic.Int64
	aofRewrites       atomic.Int64
	lastAofRewriteOK  atomic.Bool
	// replyCoalesced counts reply writes deferred by reply-coalesce
	// because more input had arrived (INFO reply_coalesced).
	replyCoalesced atomic.Int64
	// loopHandoffsPredicted and loopHandoffsOther count clients moved from
	// an event loop to a goroutine, by loopReason (INFO loop_handoffs_*).
	loopHandoffsPredicted atomic.Int64
	loopHandoffsSlow      atomic.Int64
	loopHandoffsOther     atomic.Int64
}

// Server is a DistCache instance.
type Server struct {
	// quiet is set while a YES-mode Lua debugging session runs: the writes
	// the script makes are rolled back, so they must not be seen as events,
	// WATCH touches, invalidations, statistics or propagation. Only commands
	// the script runs read it (see script_debug.go).
	quiet    atomic.Bool
	cfg      *config.Config
	keyspace *storage.Keyspace // sharded data; callers hold shard locks
	log      *slog.Logger
	commands map[string]*Command
	// modules are the Redis 8 modules with registered commands, in
	// registration order (module.go), fixed once registerCommands returns.
	// Their ACL categories are acl.Categories past the built-in ones.
	modules []*moduleInfo
	// moduleStates is the modules' state outside the keyspace
	// (module_state.go), fixed once New returns.
	moduleStates []namedModuleState
	// keyObservers are the module states that follow key changes; nil when
	// there are none, which is all the write path checks.
	keyObservers []moduleKeyObserver

	lnMu      sync.Mutex // guards listeners
	listeners []net.Listener

	// expireHook is onKeyExpired as a function value, built once so a
	// command's database handle does not allocate a closure.
	expireHook storage.ExpireHook

	// unixTime is the wall clock in seconds, refreshed by the cron. Client
	// idle tracking reads it instead of the system clock on every command.
	unixTime atomic.Int64

	clientsMu sync.RWMutex // guards clients
	clients   map[int64]*Client
	nextID    atomic.Int64

	stats stats
	// hot holds the striped per-command counters. Its leading padding also
	// keeps the counters at the end of stats that every write updates
	// (totalWritesProc, dirtySinceSave) off the cache line of the pointers
	// below, which every command reads.
	hot         stripedStats
	pubsub      *pubsubHub
	blocker     *blocker
	watches     *watchRegistry
	tracking    *tracker
	propagator  *propagator
	replication *replication
	scripts     *scriptEngine
	slowlog     *slowlog

	monitorsMu sync.RWMutex // guards monitors
	monitors   map[*Client]struct{}
	monitorN   atomic.Int32

	runID        string
	startTime    time.Time
	loading      atomic.Bool
	bgsave       atomic.Bool
	aofRewriting atomic.Bool
	closing      atomic.Bool
	evicting     atomic.Bool // a background eviction loop is running
	pauseMu      sync.RWMutex
	pauseEnd     atomic.Int64
	pauseAll     atomic.Bool
	// failoverPaused holds back write commands while FAILOVER waits for a
	// replica to catch up; CLIENT UNPAUSE does not lift it.
	failoverPaused atomic.Bool

	// execGate is entered by every client command while it executes;
	// shutdown closes it to wait for in-flight commands before the final
	// save, so no write is acknowledged after the save point (execgate.go).
	execGate execGate
	// execStopped is set while shutdown waits for or holds execGate: client
	// commands are refused (their connection closes without a reply) and
	// blocked clients give up.
	execStopped atomic.Bool
	shutdownMu  sync.Mutex // serialises shutdown attempts (SHUTDOWN may abort)

	// loops serves TCP connections from event loops when net-mode is epoll
	// (netloop_linux.go); nil in goroutine mode.
	loops eventLoops
	// latency holds the LATENCY events (latency.go).
	latency latencyEvents

	done     chan struct{}
	doneOnce sync.Once
	wg       sync.WaitGroup
	ready    chan struct{}
	addr     atomic.Value // string

	// banner receives the generated-password banner (os.Stderr unless
	// SetBannerOutput changes it before Start).
	banner io.Writer
	// lastOpenWarn is when warnOpenServer last logged; zero while the server
	// is not open. Only Start and then the cron touch it.
	lastOpenWarn time.Time
	// configSetMu makes CONFIG SET's password-less check and its apply one
	// step, so two clients cannot each pass the check against the other's
	// old value. While it is held only the ACL lock (aclState.mu, for
	// requirepass and ACL changes) and config's own mutex are acquired.
	configSetMu sync.Mutex
	// stopMu guards stopCh, which stopExecution closes first thing so waits
	// outside execGate (AUTH pacing) end without delaying shutdown. An
	// aborted shutdown replaces it with an open channel.
	stopMu sync.Mutex
	stopCh chan struct{}
	// authThrottle paces AUTH from sources with repeated failures.
	authThrottle *authThrottle
	// normalOutput is mem_clients_normal as the cron last summed it, for
	// the maxmemory check (evictionMemory).
	normalOutput atomic.Int64
	// pushSessions holds the in-process sessions that receive pushes, so
	// clientOutput counts their queued output. clientsMu guards it.
	pushSessions map[*Client]struct{}
	// obufDisconnections counts clients closed for going over their output
	// buffer limit (client_output_buffer_limit_disconnections). It and
	// aclDeniedAuth live here rather than in stats, so stats keeps its size
	// and every field after it keeps its offset.
	obufDisconnections atomic.Int64
	// aclDeniedAuth counts failed AUTH and HELLO AUTH attempts
	// (acl_access_denied_auth).
	aclDeniedAuth atomic.Int64
	// replicaScratch is checkReplicaLimits' reused snapshot of the replicas;
	// only the cron goroutine uses it.
	replicaScratch []*replicaConn
	// migrate caches MIGRATE's connections to its targets.
	migrate migrateCache
	// acl is the ACL user registry and counters (acl.go).
	acl *aclState
	// sessions holds every open in-process session, so ACL changes reach
	// them like network connections. clientsMu guards it.
	sessions map[*Client]struct{}
	// cluster is this node's cluster membership (cluster.go), nil unless
	// cluster-enabled is yes. It is set before the listeners accept and never
	// changes, so the command path tests it without synchronization.
	cluster *cluster.Cluster
	// clusterTiming overrides the cluster protocol's delays (tests).
	clusterTiming cluster.Timing
	// clusterPause is the write pause of a manual cluster failover.
	clusterPause clusterPause
	// tls is the configuration built from the tls-* settings (tls.go), nil
	// while no part of the server uses TLS. CONFIG SET swaps it.
	tls atomic.Pointer[tlsState]
	// tlsAddr is the first tls-port listener's address (TLSAddr).
	tlsAddr atomic.Value // string
	// tlsSuitesWarned is set once the tls-ciphersuites warning is logged.
	tlsSuitesWarned atomic.Bool
	// gpu is the client of the distcache-gpu helper (gpu_client.go), never
	// nil; it dials only after Start.
	gpu *gpuClient
	// gpuRunnable is the goroutines waiting for a CPU, smoothed, kept by
	// gpuBusyLoop (gpu_busy.go) while busy routing is on and 0 otherwise:
	// the busy signal of prepareVSim (gpu_route.go). It is written every few
	// milliseconds at most, so it needs no padding.
	gpuRunnable atomic.Int64
	// gpuRunnableFn, when set, replaces the runtime metric gpuBusyLoop
	// samples; only tests set it.
	gpuRunnableFn atomic.Pointer[func() int64]
	// gpuProcs is GOMAXPROCS, cached by gpuRefreshProcs (gpu_config.go) for
	// the busy limit, so the VSIM path does not take the scheduler lock.
	gpuProcs atomic.Int64
	// gpuMirrorCount is the number of mirrors in gpuMirrors; while it is 0
	// prepareVSim does not look at a search without TRUTH (gpu_route.go).
	gpuMirrorCount atomic.Int64
	// gpuMirrors maps the weak pointer of each vector set mirrored on the
	// helper to its *gpuMirror (gpu_mirror.go).
	gpuMirrors sync.Map
	// gpuMirrorRT is the rest of the mirror machinery: sweeper, senders,
	// refusals and counters.
	gpuMirrorRT gpuMirrorRuntime
}

// New creates a server from a configuration.
func New(cfg *config.Config, log *slog.Logger) *Server {
	if log == nil {
		log = logger.Discard()
	}
	ks := storage.New(cfg.Shards, cfg.Databases)
	if cfg.Cluster.Enabled {
		// Before any data is loaded: a slot's keys must share a shard.
		ks.SetSlotPlacement()
	}
	// Also before any data: expected-keys sizes the maps up front.
	ks.Presize(cfg.ExpectedKeys())
	ks.LFULogFactor.Store(cfg.LFULogFactor.Load())
	ks.LFUDecayTime.Store(cfg.LFUDecayTime.Load())
	var id [20]byte
	_, _ = rand.Read(id[:])
	s := &Server{
		cfg:       cfg,
		keyspace:  ks,
		log:       log,
		clients:   make(map[int64]*Client),
		monitors:  make(map[*Client]struct{}),
		runID:     hex.EncodeToString(id[:]),
		startTime: time.Now(),
		done:      make(chan struct{}),
		ready:     make(chan struct{}),
		stopCh:    make(chan struct{}),
		banner:    os.Stderr,
	}
	s.pushSessions = make(map[*Client]struct{})
	s.sessions = make(map[*Client]struct{})
	s.unixTime.Store(time.Now().Unix())
	s.gpuRefreshProcs()
	s.expireHook = s.onKeyExpired
	s.stats.lastSaveTime.Store(time.Now().Unix())
	s.stats.lastBgsaveOK.Store(true)
	s.stats.lastAofRewriteOK.Store(true)
	s.pubsub = newPubsubHub()
	s.blocker = newBlocker()
	s.watches = newWatchRegistry(&s.quiet)
	s.tracking = newTracker(ks.NumShards())
	s.slowlog = newSlowlog()
	s.propagator = newPropagator(s)
	s.replication = newReplication(s)
	s.scripts = newScriptEngine(s)
	s.authThrottle = newAuthThrottle(time.Now)
	s.authThrottle.log = log
	s.gpu = newGPUClient(cfg, log)
	s.initGPUMirrors()
	s.initModuleStates()
	s.registerCommands()
	cfg.SetUserRewriter(s.aclRewriteUsers)
	return s
}

// SetClock replaces the data-path clock used for expiry, TTLs, LRU/LFU and
// stream IDs. Call it before Start; it delegates to the keyspace so there is
// a single source of truth. Wall-clock observability (client ages, slowlog,
// uptime, latency) keeps using real time.
func (s *Server) SetClock(now func() time.Time) { s.keyspace.SetClock(now) }

// Now returns the current data-path time (see SetClock).
func (s *Server) Now() time.Time { return s.keyspace.Now() }

// Config returns the live configuration.
func (s *Server) Config() *config.Config { return s.cfg }

// Keyspace exposes the dataset (tests, embedding).
func (s *Server) Keyspace() *storage.Keyspace { return s.keyspace }

// Addr returns the first listening address once Start has bound it.
func (s *Server) Addr() string {
	if v, ok := s.addr.Load().(string); ok {
		return v
	}
	return ""
}

// Ready is closed once the server accepts connections.
func (s *Server) Ready() <-chan struct{} { return s.ready }

// Start loads the ACL users (config user lines, aclfile), applies the
// startup password check (prepareAuth: a server reachable
// from other hosts never starts without a password), loads persisted data,
// binds listeners and serves until Shutdown.
func (s *Server) Start() error {
	if err := s.loadACLAtStartup(); err != nil {
		return err
	}
	if err := s.prepareAuth(); err != nil {
		return err
	}
	s.warnLooseFileModes()
	if err := s.initTLS(); err != nil {
		return err
	}
	if err := s.loadData(); err != nil {
		return err
	}
	if s.cfg.AppendOnly.Load() {
		if err := s.propagator.openAOF(); err != nil {
			return fmt.Errorf("open AOF: %w", err)
		}
	}
	lns, err := s.listenTCP()
	if err != nil {
		return err
	}
	if s.cfg.UnixSocket != "" {
		_ = os.Remove(s.cfg.UnixSocket)
		ln, err := net.Listen("unix", s.cfg.UnixSocket)
		if err != nil {
			for _, l := range lns {
				_ = l.Close() // best-effort: cleanup after failure
			}
			return err
		}
		if perm := s.cfg.UnixSocketPerm; perm != 0 {
			if err := os.Chmod(s.cfg.UnixSocket, perm); err != nil {
				_ = ln.Close() // best-effort: cleanup after failure
				for _, l := range lns {
					_ = l.Close()
				}
				return fmt.Errorf("unixsocketperm: %w", err)
			}
		}
		lns = append(lns, ln)
	}
	if lns, err = s.listenTLS(lns); err != nil {
		return err
	}
	if lns, err = s.listenProtobuf(lns); err != nil {
		return err
	}
	if len(lns) == 0 {
		return errors.New("no listeners configured")
	}
	s.lnMu.Lock()
	s.listeners = lns
	s.lnMu.Unlock()
	s.addr.Store(lns[0].Addr().String())
	if s.cfg.Cluster.Enabled {
		if err := s.startCluster(lns); err != nil {
			s.lnMu.Lock()
			for _, l := range lns {
				_ = l.Close() // best-effort: cleanup after failure
			}
			s.lnMu.Unlock()
			return err
		}
	}
	if s.cfg.PidFile != "" {
		_ = os.WriteFile(s.cfg.PidFile, []byte(strconv.Itoa(os.Getpid())+"\n"), 0o644)
	}
	s.log.Info("DistCache ready to accept connections", "version", Version, "addr", s.Addr(),
		"shards", s.keyspace.NumShards(), "databases", s.keyspace.NumDB)
	s.wg.Add(1)
	go s.cron()
	s.gpu.start(s.gpuSocket())
	s.startGPUMirrors()
	s.wg.Add(1)
	go s.gpuBusyLoop()
	if ro := s.cfg.ReplicaOf; ro != "" && s.cluster == nil {
		var host, port string
		if _, err := fmt.Sscan(ro, &host, &port); err == nil {
			s.replication.startReplica(host, port, true, nil)
		}
	}
	s.startEventLoops()
	close(s.ready)
	errCh := make(chan error, len(lns))
	for _, ln := range lns {
		ln := ln
		go func() { errCh <- s.serve(ln) }()
	}
	var firstErr error
	for range lns {
		if err := <-errCh; err != nil && firstErr == nil && !s.closing.Load() {
			firstErr = err
		}
	}
	s.wg.Wait()
	return firstErr
}

// listenTCP opens a listener for every bind address. Each element of Bind
// may hold several space-separated addresses; an empty element means all
// interfaces. As in Redis, a leading "-" marks an optional address: when it
// is not available on this host (EADDRNOTAVAIL or EAFNOSUPPORT) it is skipped
// with a log line instead of failing the start. Like Redis, port 0 with a
// tls-port opens no plain listener (a TLS-only server); port 0 alone picks a
// free port (tests).
func (s *Server) listenTCP() ([]net.Listener, error) {
	if s.cfg.Port == 0 && s.cfg.TLS().Port != 0 {
		return nil, nil
	}
	return s.listenPort(s.cfg.Port)
}

// listenPort is listenTCP for any port.
func (s *Server) listenPort(port int) ([]net.Listener, error) {
	var addrs []string
	for _, b := range s.cfg.Bind {
		f := strings.Fields(b)
		if len(f) == 0 {
			f = []string{""}
		}
		addrs = append(addrs, f...)
	}
	var lns []net.Listener
	for _, b := range addrs {
		optional := strings.HasPrefix(b, "-")
		host := strings.TrimPrefix(b, "-")
		switch host {
		case "*":
			host = "0.0.0.0"
		case "::*":
			host = "::"
		}
		addr := net.JoinHostPort(host, strconv.Itoa(port))
		lc := net.ListenConfig{KeepAlive: time.Duration(s.cfg.TCPKeepAlive.Load()) * time.Second}
		ln, err := lc.Listen(context.Background(), "tcp", addr)
		if err != nil {
			if optional && (errors.Is(err, syscall.EADDRNOTAVAIL) || errors.Is(err, syscall.EAFNOSUPPORT)) {
				s.log.Warn("skipping optional bind address that is not available", "addr", b, "err", err)
				continue
			}
			for _, l := range lns {
				_ = l.Close() // best-effort: cleanup after failure or teardown
			}
			return nil, err
		}
		lns = append(lns, ln)
	}
	return lns, nil
}

// acceptLoop accepts connections on ln and serves each on its own
// goroutine until the listener fails or the server is closing.
func (s *Server) acceptLoop(ln net.Listener) error {
	for {
		conn, err := ln.Accept()
		if err != nil {
			if s.closing.Load() {
				return nil
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				time.Sleep(5 * time.Millisecond)
				continue
			}
			return err
		}
		s.stats.connections.Add(1)
		if s.rejectProtected(conn) {
			continue
		}
		s.clientsMu.RLock()
		n := int64(len(s.clients))
		s.clientsMu.RUnlock()
		if n >= s.cfg.MaxClients.Load() {
			s.stats.rejected.Add(1)
			_, _ = conn.Write([]byte("-ERR max number of clients reached\r\n"))
			_ = conn.Close() // best-effort: cleanup after failure or teardown
			continue
		}
		if tc, ok := conn.(*net.TCPConn); ok {
			_ = tc.SetNoDelay(true)
		}
		if s.loops != nil && s.loops.accept(conn) {
			continue
		}
		cl := s.newClient(conn)
		if p, ok := conn.(*protoConn); ok {
			p.bind(cl)
		}
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.serveClient(cl)
		}()
	}
}

// Shutdown stops accepting connections, optionally saves, and closes all
// clients.
func (s *Server) Shutdown(save bool) error { return s.shutdown(save, false) }

// shutdown stops command execution, waits for in-flight commands, saves when
// save is set, then flushes and closes the AOF and closes every connection,
// so every acknowledged write is persisted. With abortOnSaveErr (SHUTDOWN) a
// failed save resumes execution and returns the error instead.
func (s *Server) shutdown(save, abortOnSaveErr bool) error {
	s.shutdownMu.Lock()
	defer s.shutdownMu.Unlock()
	if s.closing.Load() {
		return nil
	}
	s.stopExecution()
	defer s.execGate.open()
	var err error
	if save {
		if e := s.saveSync(); e != nil {
			s.log.Warn("error saving on shutdown", "err", e)
			if abortOnSaveErr {
				s.execStopped.Store(false)
				s.resetStopSignal()
				s.migrate.resume()
				return e
			}
			err = e
		}
	}
	s.doneOnce.Do(func() {
		s.closing.Store(true)
		s.lnMu.Lock()
		for _, ln := range s.listeners {
			_ = ln.Close() // best-effort: cleanup after failure or teardown
		}
		s.lnMu.Unlock()
		if s.cluster != nil {
			if err := s.cluster.Close(); err != nil {
				s.log.Warn("saving the cluster config on shutdown failed", "err", err)
			}
		}
		s.replication.stop()
		s.stopGPUMirrors()
		s.gpu.stop()
		s.migrate.closeAll()
		s.propagator.closeAOF()
		close(s.done)
		s.clientsMu.RLock()
		for _, c := range s.clients {
			_ = c.conn.Close() // best-effort: teardown
		}
		s.clientsMu.RUnlock()
		if s.cfg.UnixSocket != "" {
			_ = os.Remove(s.cfg.UnixSocket)
		}
		if s.cfg.PidFile != "" {
			_ = os.Remove(s.cfg.PidFile)
		}
		s.log.Info("DistCache is now ready to exit, bye bye...")
	})
	return err
}

// stopExecution refuses new client commands and returns once every in-flight
// one has finished, leaving execGate closed. Blocked clients are woken
// to give up, running scripts are killed and in-flight MIGRATEs have their
// sockets closed, so none of them can stall shutdown.
// It first closes the stop signal, which ends AUTH pacing waits (they run
// outside execGate) and closes those clients.
func (s *Server) stopExecution() {
	s.signalStop()
	s.execStopped.Store(true)
	locked := make(chan struct{})
	go func() {
		s.execGate.close()
		close(locked)
	}()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		s.blocker.signalAll()
		s.scripts.killAll()
		s.migrate.interrupt()
		select {
		case <-locked:
			return
		case <-tick.C:
		}
	}
}

// stopSignal returns a channel closed once shutdown starts stopping
// execution. Waits that run outside execGate select on it.
func (s *Server) stopSignal() <-chan struct{} {
	s.stopMu.Lock()
	defer s.stopMu.Unlock()
	return s.stopCh
}

// signalStop closes the stop signal; it is idempotent.
func (s *Server) signalStop() {
	s.stopMu.Lock()
	defer s.stopMu.Unlock()
	select {
	case <-s.stopCh:
	default:
		close(s.stopCh)
	}
}

// resetStopSignal opens a fresh stop signal after an aborted shutdown.
func (s *Server) resetStopSignal() {
	s.stopMu.Lock()
	defer s.stopMu.Unlock()
	select {
	case <-s.stopCh:
		s.stopCh = make(chan struct{})
	default:
	}
}

// beginCommand admits one command of client c, which stays in execGate
// until endCommand. It returns false once shutdown has stopped execution.
func (s *Server) beginCommand(c *Client) bool {
	if s.execGate.enter(c.id) {
		c.clockEnd = time.Time{} // it waited: commandTime reads the clock
	}
	if s.execStopped.Load() {
		s.execGate.leave(c.id)
		return false
	}
	return true
}

// endCommand ends a command of client c admitted by beginCommand.
func (s *Server) endCommand(c *Client) { s.execGate.leave(c.id) }

// cron runs periodic tasks: clock update, active expiry, stats, auto-save,
// client timeouts and replication heartbeats.
func (s *Server) cron() {
	defer s.wg.Done()
	hz := s.cfg.Hz.Load()
	tick := time.NewTicker(time.Second / time.Duration(hz))
	defer tick.Stop()
	var loops int64
	shardCursor := 0
	for {
		select {
		case <-s.done:
			return
		case <-tick.C:
		}
		loops++
		now := time.Now()
		s.unixTime.Store(now.Unix())
		s.gpuRefreshProcs()
		dataNow := s.Now()
		s.keyspace.Clock.Store(uint32(dataNow.Unix()))
		s.keyspace.SetTime(dataNow)
		s.keyspace.LFULogFactor.Store(s.cfg.LFULogFactor.Load())
		s.keyspace.LFUDecayTime.Store(s.cfg.LFUDecayTime.Load())
		if s.cfg.ActiveExpire.Load() && !s.replication.isReplica() && !s.loading.Load() && !s.failoverPaused.Load() {
			shardCursor = s.activeExpireCycle(shardCursor)
		}
		// tracking-table-max-keys, also after CONFIG SET lowers it.
		if s.tracking.clients.Load() > 0 {
			s.trackCheckLimit()
		}
		curHz := s.cfg.Hz.Load()
		if curHz != hz && curHz > 0 {
			hz = curHz
			tick.Reset(time.Second / time.Duration(hz))
		}
		every := hz / 10
		if every < 1 {
			every = 1
		}
		if loops%every == 0 { // ~100ms
			s.sampleOps()
			s.checkClientTimeouts(now)
			if s.cfg.MaxMemory.Load() > 0 {
				s.refreshClientOutput()
			}
			if s.propagator.nreplicas.Load() > 0 {
				s.checkReplicaLimits(now.Unix())
			}
		}
		if loops%hz == 0 { // ~1s
			s.checkSaveRules(now)
			s.warnOpenServer(now)
			s.replication.cron()
			s.propagator.cron()
			s.migrate.closeIdle(now)
			if s.cfg.MaxMemory.Load() > 0 && !s.replication.isReplica() {
				s.performEvictions()
			}
		}
	}
}

// sampleOps records the commands run since the last sample, for
// instantaneous_ops_per_sec.
func (s *Server) sampleOps() {
	cur := s.hot.commands()
	d := cur - s.stats.lastOpsCount
	s.stats.lastOpsCount = cur
	s.stats.opsSamples[s.stats.opsSampleIdx%len(s.stats.opsSamples)] = d
	s.stats.opsSampleIdx++
	var sum int64
	for _, v := range s.stats.opsSamples {
		sum += v
	}
	n := int64(len(s.stats.opsSamples))
	if int64(s.stats.opsSampleIdx) < n {
		n = int64(s.stats.opsSampleIdx)
	}
	if n > 0 {
		s.stats.instantaneousOps.Store(sum * 10 / n)
	}
}

// checkClientTimeouts closes normal clients idle for longer than timeout
// seconds; masters, replicas, subscribers and blocked clients are exempt.
func (s *Server) checkClientTimeouts(now time.Time) {
	to := s.cfg.Timeout.Load()
	if to <= 0 {
		return
	}
	s.clientsMu.RLock()
	defer s.clientsMu.RUnlock()
	for _, c := range s.clients {
		if c.isMaster || c.isReplica || c.inPubSub() || c.blockedNow.Load() {
			continue
		}
		if now.Unix()-c.lastInteraction.Load() > to {
			_ = c.conn.Close() // best-effort: teardown
		}
	}
}

// checkSaveRules starts a BGSAVE when a save rule (seconds, changes) is
// met and no snapshot or AOF rewrite is running.
func (s *Server) checkSaveRules(now time.Time) {
	if s.bgsave.Load() || s.aofRewriting.Load() {
		return
	}
	dirty := s.stats.dirtySinceSave.Load()
	if dirty == 0 {
		return
	}
	elapsed := now.Unix() - s.stats.lastSaveTime.Load()
	s.cfg.GetString(func(c *config.Config) string {
		for _, r := range c.Save {
			if elapsed >= r[0] && dirty >= r[1] {
				go func() { _ = s.bgSave() }()
				break
			}
		}
		return ""
	})
}

// clientCount returns the number of connected clients.
func (s *Server) clientCount() int {
	s.clientsMu.RLock()
	defer s.clientsMu.RUnlock()
	return len(s.clients)
}
