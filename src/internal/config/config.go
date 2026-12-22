// Package config holds DistCache configuration. It understands redis.conf
// style files and redis-server style command line arguments, and backs the
// CONFIG GET / SET / REWRITE commands.
package config

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"net"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rabbicse/distcache/src/internal/ds"
	"github.com/rabbicse/distcache/src/internal/gcfloor"
	"github.com/rabbicse/distcache/src/internal/resp"
)

// Eviction policies.
const (
	PolicyNoEviction = iota
	PolicyAllKeysLRU
	PolicyAllKeysLFU
	PolicyAllKeysRandom
	PolicyVolatileLRU
	PolicyVolatileLFU
	PolicyVolatileRandom
	PolicyVolatileTTL
)

var policyNames = []string{"noeviction", "allkeys-lru", "allkeys-lfu", "allkeys-random",
	"volatile-lru", "volatile-lfu", "volatile-random", "volatile-ttl"}

// PolicyName returns the name of a policy.
func PolicyName(p int32) string { return policyNames[p] }

// Config is the live server configuration. Hot values are atomics so the
// command path can read them without locking.
type Config struct {
	mu sync.RWMutex

	// set records parameters given by a config file or command-line flag
	// (guarded by mu).
	set map[string]bool

	// Startup / string values (guarded by mu).
	Bind           []string
	Port           int
	Dir            string
	DBFilename     string
	AppendFilename string
	AppendFsync    string
	Save           [][2]int64 // seconds, changes
	ReplicaOf      string
	LogLevel       string
	LogFile        string
	PidFile        string
	ConfigFile     string
	Databases      int
	Shards         int
	UnixSocket     string
	// UnixSocketPerm is the mode applied to the Unix socket; 0 keeps the umask default.
	UnixSocketPerm    fs.FileMode
	unixSocketPermStr string
	notifyFlagsStr    string
	// pass and master are requirepass and masterauth with their sources.
	pass   credential
	master credential
	// allowNoAuth is allow-no-auth: serve other hosts without a password.
	allowNoAuth bool
	// allowNoAuthEnv reports that allowNoAuth came from the environment, so
	// CONFIG REWRITE leaves it alone.
	allowNoAuthEnv bool
	// parsing is the level ParseArgsEnv is applying (SourceConfigFile,
	// SourceEnv or SourceArgs); SourceDefault outside it.
	parsing Source
	// notes are the startup log lines collected by ParseArgsEnv.
	notes         []string
	renamed       map[string]string
	maxClientsStr string
	outputLimits  atomic.Pointer[OutputLimits] // set by Default; nil means the defaults
	saveSeen      bool
	// enableProtected is enable-protected-configs: "no", "yes" or "local".
	enableProtected string
	// enableDebug is enable-debug-command: "no", "yes" or "local".
	enableDebug string
	// aclFile is aclfile; masterUser is masteruser.
	aclFile    string
	masterUser string
	// users are the "user" directives, each the name followed by its rules.
	users [][]string
	// username is DISTCACHE_USERNAME when it names a user other than default.
	username string
	// userRewriter gives CONFIG REWRITE the "user" lines (see SetUserRewriter).
	userRewriter func() ([]string, bool)

	// Web console settings (static, guarded by mu).
	WebPort           int           // web-port: 0 disables the console
	ProtobufPort      int           // protobuf-port: second listener speaking protobuf; 0 is off
	WebBind           string        // web-bind: listen address
	WebTLS            string        // web-tls: auto, on or off
	WebTLSCert        string        // web-tls-cert: certificate file
	WebTLSKey         string        // web-tls-key: private key file
	WebTLSHosts       []string      // web-tls-hosts: names for the generated certificate
	WebTrustedProxy   []string      // web-trusted-proxy: proxy IPs or CIDRs
	WebInsecure       bool          // web-insecure: allow plain HTTP beyond loopback
	WebSessionTimeout time.Duration // web-session-timeout: idle session lifetime

	// Cluster holds the cluster-* settings (cluster.go).
	Cluster ClusterSettings
	// tls holds the tls-* settings (tls.go); read them with TLS.
	tls TLSSettings
	// threads is the threads setting (perf.go): GOMAXPROCS, 0 = automatic.
	threads int
	// netMode is net-mode (perf.go): "goroutine" or "epoll".
	netMode string
	// expectedKeys is expected-keys (perf.go): the keys to size the
	// keyspace for at startup, 0 for none.
	expectedKeys int

	// Hot values.
	MaxMemory atomic.Int64
	// GCHeapFloor is the heap size below which the server collects garbage
	// less often (see package gcfloor), which also leaves room per connection
	// when there are thousands; 0 leaves Go's default in place and
	// gcfloor.Auto (the default) sizes it from maxmemory or the machine.
	GCHeapFloor atomic.Int64
	// GCMemoryLimit is the soft memory limit for the Go runtime (see
	// gcfloor.ResolveLimit): a size, 0 for off, or gcfloor.Auto (the
	// default), which derives it from a cgroup limit or maxmemory.
	GCMemoryLimit    atomic.Int64
	MaxMemoryPolicy  atomic.Int32
	MaxMemorySamples atomic.Int64
	MaxClients       atomic.Int64
	Timeout          atomic.Int64 // seconds, 0 = never
	TCPKeepAlive     atomic.Int64
	AppendOnly       atomic.Bool
	ReplicaReadOnly  atomic.Bool
	ReplBacklogSize  atomic.Int64
	// ReplBacklogTTL is the seconds without replicas before the backlog is
	// freed; 0 keeps it forever.
	ReplBacklogTTL atomic.Int64
	// ReplDisableTCPNoDelay turns Nagle's algorithm on for replica links.
	ReplDisableTCPNoDelay atomic.Bool
	// ReplWriteCoalesce is repl-write-coalesce: a replica writer under load
	// holds small batches and lingers after draining the stream instead of
	// parking, so fewer writes go out and fewer wake-ups land on the
	// command path. Default yes.
	ReplWriteCoalesce atomic.Bool
	// ReplyCoalesce is reply-coalesce: before writing a pipelining client's
	// replies, read without waiting any input that arrived meanwhile and run
	// it first, so a split pipeline gets one write. Default no.
	ReplyCoalesce atomic.Bool
	// LoopSlowHandoffUs is loop-slow-handoff-us: in net-mode epoll, a client
	// whose command ran longer than this many microseconds on its event loop
	// moves to a goroutine of its own, so it cannot hold up the loop's other
	// clients again. 0 turns it off. Default 1000.
	LoopSlowHandoffUs atomic.Int64
	Hz                atomic.Int64
	SlowlogSlowerThan atomic.Int64
	SlowlogMaxLen     atomic.Int64
	NotifyFlags       atomic.Int64
	ProtoMaxBulkLen   atomic.Int64
	// ReplicaApplyWorkers is how many goroutines a replica applies its
	// master's stream with (replica-apply-workers, 1 to 64). 1, the
	// default, applies every command in the master's order. Above 1,
	// single-shard writes run on per-shard workers: order is kept per key,
	// and the data equals the master's at every batch boundary, but a reader
	// of the replica may see a later write to one key before an earlier
	// write to another key of the same batch. Read at each batch start.
	ReplicaApplyWorkers atomic.Int64
	// LuaTimeLimit is the legacy alias of busy-reply-threshold: it points at
	// BusyReplyThreshold, so both names read and write one value.
	LuaTimeLimit   *atomic.Int64
	LFULogFactor   atomic.Int64
	LFUDecayTime   atomic.Int64
	ActiveExpire   atomic.Bool
	HashMaxEntries atomic.Int64
	HashMaxValue   atomic.Int64
	SetMaxIntset   atomic.Int64
	// HLLSparseMaxBytes is hll-sparse-max-bytes: the size past which a
	// sparse HyperLogLog is promoted to dense.
	HLLSparseMaxBytes  atomic.Int64
	SetMaxEntries      atomic.Int64
	SetMaxValue        atomic.Int64
	ZSetMaxEntries     atomic.Int64
	ZSetMaxValue       atomic.Int64
	ListMaxSize        atomic.Int64
	PubsubBufferLimit  atomic.Int64 // max queued push messages per client
	StopWritesOnBgsave atomic.Bool
	// RDBCompression is rdbcompression: compress snapshots written by SAVE
	// and BGSAVE, the AOF rewrite preamble and full syncs to replicas that
	// can read them. Off by default, unlike Redis. Loading never needs it.
	RDBCompression     atomic.Bool
	LazyFreeUserDel    atomic.Bool
	RequirePassSet     atomic.Bool
	ProtectedMode      atomic.Bool // protected-mode: without a password, loopback peers only
	BusyReplyThreshold atomic.Int64
	// ScriptDebugIdleTimeout is script-debug-idle-timeout: seconds a Lua
	// debugging session may wait for its client before it is ended; 0 = never.
	ScriptDebugIdleTimeout atomic.Int64
	// ScriptDebugMaxSession is script-debug-max-session: seconds a Lua
	// debugging session may last in total, however active its client; 0 = no cap.
	ScriptDebugMaxSession atomic.Int64
	ClientQueryBufLimit   atomic.Int64
	// AuthThrottle is auth-throttle: pace AUTH after repeated failures.
	AuthThrottle atomic.Bool
	// TrackingTableMaxKeys is tracking-table-max-keys: the most keys the
	// client-side caching table remembers before it evicts some, sending
	// their invalidations; 0 means no limit.
	TrackingTableMaxKeys atomic.Int64
	// ACLLogMaxLen is acllog-max-len: the most entries ACL LOG keeps.
	ACLLogMaxLen atomic.Int64
	// ACLPubsubAllChannels is acl-pubsub-default: true for allchannels, the
	// channel permission new users start with.
	ACLPubsubAllChannels atomic.Bool

	// valueCompression holds the value compression settings
	// (compression.go).
	valueCompression

	params map[string]*param
	// mod holds the module data types' parameters (module.go).
	mod   moduleValues
	order []string
}

// param is one CONFIG parameter: how to read and change it.
type param struct {
	name string
	get  func(c *Config) string
	set  func(c *Config, v string) error
	// setSrc, when non-nil, replaces set for parameters that track where
	// their value came from (requirepass, masterauth and their -file forms).
	setSrc  func(c *Config, v string, src Source) error
	mutable bool
	// protected params can be set at startup but CONFIG SET refuses them
	// unless enable-protected-configs allows the connection.
	protected bool
	// kind, min, max and options describe the value for tools (see Info);
	// they do not take part in validation, which set does.
	kind     ParamKind
	min, max int64
	options  []string
	// ignored marks a parameter accepted only for redis.conf compatibility.
	ignored bool
}

// Keyspace notification flag bits.
const (
	NotifyKeyspace = 1 << iota
	NotifyKeyevent
	NotifyGeneric
	NotifyString
	NotifyList
	NotifySet
	NotifyHash
	NotifyZSet
	NotifyExpired
	NotifyEvicted
	NotifyStream
	NotifyKeyMiss
	NotifyLoaded
	NotifyModule
	NotifyNew
	NotifyAll = NotifyGeneric | NotifyString | NotifyList | NotifySet | NotifyHash | NotifyZSet | NotifyExpired | NotifyEvicted | NotifyStream | NotifyModule
)

// ParseNotifyFlags parses notify-keyspace-events.
func ParseNotifyFlags(s string) (int64, bool) {
	var f int64
	for _, c := range s {
		switch c {
		case 'A':
			f |= NotifyAll
		case 'g':
			f |= NotifyGeneric
		case '$':
			f |= NotifyString
		case 'l':
			f |= NotifyList
		case 's':
			f |= NotifySet
		case 'h':
			f |= NotifyHash
		case 'z':
			f |= NotifyZSet
		case 'x':
			f |= NotifyExpired
		case 'e':
			f |= NotifyEvicted
		case 'K':
			f |= NotifyKeyspace
		case 'E':
			f |= NotifyKeyevent
		case 't':
			f |= NotifyStream
		case 'm':
			f |= NotifyKeyMiss
		case 'd':
			f |= NotifyModule
		case 'n':
			f |= NotifyNew
		default:
			return 0, false
		}
	}
	return f, true
}

// NotifyFlagsString renders flags like Redis.
func NotifyFlagsString(f int64) string {
	var b strings.Builder
	if f&NotifyAll == NotifyAll {
		b.WriteByte('A')
	} else {
		for _, x := range []struct {
			f int64
			c byte
		}{{NotifyGeneric, 'g'}, {NotifyString, '$'}, {NotifyList, 'l'}, {NotifySet, 's'}, {NotifyHash, 'h'},
			{NotifyZSet, 'z'}, {NotifyExpired, 'x'}, {NotifyEvicted, 'e'}, {NotifyStream, 't'}, {NotifyModule, 'd'}} {
			if f&x.f != 0 {
				b.WriteByte(x.c)
			}
		}
	}
	if f&NotifyKeyspace != 0 {
		b.WriteByte('K')
	}
	if f&NotifyKeyevent != 0 {
		b.WriteByte('E')
	}
	if f&NotifyKeyMiss != 0 {
		b.WriteByte('m')
	}
	if f&NotifyNew != 0 {
		b.WriteByte('n')
	}
	return b.String()
}

// DefaultPort is the default port for Redis protocol clients. It is not
// Redis's 6379, so that both servers can run on one host.
const DefaultPort = 7390

// DefaultWebPort is the default web console port, kept apart from DefaultPort.
const DefaultWebPort = 7380

// ErrWebPortConflict is returned by Validate when an explicit web-port equals
// port.
var ErrWebPortConflict = errors.New("web-port and port must differ")

// Default returns a configuration with Redis-equivalent defaults, except for
// the port (DefaultPort).
func Default() *Config {
	c := &Config{
		Bind:              []string{"0.0.0.0"},
		Port:              DefaultPort,
		Dir:               ".",
		DBFilename:        "dump.dcs",
		enableProtected:   "no",
		enableDebug:       "no",
		AppendFilename:    "appendonly.aof",
		AppendFsync:       "everysec",
		Save:              [][2]int64{{3600, 1}, {300, 100}, {60, 10000}},
		LogLevel:          "notice",
		Databases:         16,
		Shards:            256,
		WebPort:           DefaultWebPort,
		WebBind:           "127.0.0.1",
		WebTLS:            "auto",
		WebSessionTimeout: 30 * time.Minute,
		renamed:           map[string]string{},
	}
	c.MaxMemoryPolicy.Store(PolicyNoEviction)
	// Store the default output limits so readers never rebuild them.
	defLimits := DefaultOutputLimits()
	c.outputLimits.Store(&defLimits)
	c.MaxMemorySamples.Store(5)
	c.GCHeapFloor.Store(gcfloor.Auto)
	c.GCMemoryLimit.Store(gcfloor.Auto)
	c.MaxClients.Store(10000)
	c.TCPKeepAlive.Store(300)
	c.ReplicaReadOnly.Store(true)
	c.ReplBacklogSize.Store(1 << 20)
	c.ReplBacklogTTL.Store(3600)
	c.ReplWriteCoalesce.Store(true)
	c.LoopSlowHandoffUs.Store(DefaultLoopSlowHandoffUs)
	c.ReplicaApplyWorkers.Store(1)
	c.Hz.Store(10)
	c.SlowlogSlowerThan.Store(10000)
	c.SlowlogMaxLen.Store(128)
	c.ProtoMaxBulkLen.Store(resp.DefaultMaxBulkLen)
	c.LFULogFactor.Store(10)
	c.LFUDecayTime.Store(1)
	c.TrackingTableMaxKeys.Store(1000000)
	c.ActiveExpire.Store(true)
	c.ProtectedMode.Store(true)
	c.HashMaxEntries.Store(128)
	c.HashMaxValue.Store(64)
	c.SetMaxIntset.Store(512)
	c.HLLSparseMaxBytes.Store(3000)
	c.SetMaxEntries.Store(128)
	c.SetMaxValue.Store(64)
	c.ZSetMaxEntries.Store(128)
	c.ZSetMaxValue.Store(64)
	c.ListMaxSize.Store(-2)
	c.PubsubBufferLimit.Store(100000)
	c.StopWritesOnBgsave.Store(true)
	c.BusyReplyThreshold.Store(5000)
	c.ScriptDebugIdleTimeout.Store(300)
	c.ScriptDebugMaxSession.Store(3600)
	c.ClientQueryBufLimit.Store(1 << 30)
	c.AuthThrottle.Store(true)
	// LuaTimeLimit points into c itself, so a Config must never be copied
	// by value (it also holds atomics); always pass *Config.
	c.LuaTimeLimit = &c.BusyReplyThreshold
	c.initCredentials()
	c.registerParams()
	c.registerCompressionParams()
	c.registerModuleParams()
	c.registerACLParams()
	c.describeParams()
	return c
}

func yesno(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

func parseYesNo(v string) (bool, error) {
	switch strings.ToLower(v) {
	case "yes":
		return true, nil
	case "no":
		return false, nil
	}
	return false, errors.New("argument must be 'yes' or 'no'")
}

// ParseMemory parses sizes like 100mb, 1gb, 1024.
func ParseMemory(v string) (int64, error) {
	s := strings.ToLower(strings.TrimSpace(v))
	mul := int64(1)
	for _, u := range []struct {
		suf string
		m   int64
	}{{"gb", 1 << 30}, {"mb", 1 << 20}, {"kb", 1 << 10}, {"g", 1000 * 1000 * 1000}, {"m", 1000 * 1000}, {"k", 1000}, {"b", 1}} {
		if strings.HasSuffix(s, u.suf) {
			mul = u.m
			s = strings.TrimSuffix(s, u.suf)
			break
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	// Reject values whose byte count overflows int64 rather than wrapping
	// to a negative size that CONFIG REWRITE would then persist.
	if err != nil || n < 0 || n > math.MaxInt64/mul {
		return 0, errors.New("argument must be a memory value")
	}
	return n * mul, nil
}

func (c *Config) intParam(name string, a *atomic.Int64, min, max int64) {
	c.add(name, true, func(c *Config) string { return strconv.FormatInt(a.Load(), 10) },
		func(c *Config, v string) error {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				return errors.New("argument couldn't be parsed into an integer")
			}
			if n < min || n > max {
				return fmt.Errorf("argument must be between %d and %d inclusive", min, max)
			}
			a.Store(n)
			return nil
		})
	p := c.params[name]
	p.kind, p.min, p.max = KindInt, min, max
}

func (c *Config) memParam(name string, a *atomic.Int64) {
	c.add(name, true, func(c *Config) string { return strconv.FormatInt(a.Load(), 10) },
		func(c *Config, v string) error {
			n, err := ParseMemory(v)
			if err != nil {
				return err
			}
			a.Store(n)
			return nil
		})
	c.params[name].kind = KindMemory
}

func (c *Config) boolParam(name string, a *atomic.Bool) {
	c.add(name, true, func(c *Config) string { return yesno(a.Load()) },
		func(c *Config, v string) error {
			b, err := parseYesNo(v)
			if err != nil {
				return err
			}
			a.Store(b)
			return nil
		})
	c.params[name].kind = KindBool
}

func (c *Config) strParam(name string, mutable bool, p *string) {
	c.add(name, mutable, func(c *Config) string { return *p },
		func(c *Config, v string) error { *p = v; return nil })
}

func (c *Config) add(name string, mutable bool, get func(*Config) string, set func(*Config, string) error) {
	if c.params == nil {
		c.params = map[string]*param{}
	}
	c.params[name] = &param{name: name, get: get, set: set, mutable: mutable}
	c.order = append(c.order, name)
}

// ignoredParams are accepted for redis.conf compatibility but have no effect.
var ignoredParams = []string{"daemonize", "supervised", "tcp-backlog",
	"io-threads-do-reads", "always-show-logo", "set-proc-title", "rdbchecksum",
	"rdb-del-sync-files", "stop-writes-on-bgsave-error-ignored", "replica-serve-stale-data",
	"repl-diskless-sync", "repl-diskless-sync-delay", "repl-diskless-load",
	"replica-priority", "lazyfree-lazy-eviction", "lazyfree-lazy-expire", "lazyfree-lazy-server-del",
	"replica-lazy-flush", "lazyfree-lazy-user-flush", "oom-score-adj", "oom-score-adj-values",
	"disable-thp", "aof-load-truncated", "aof-use-rdb-preamble", "aof-timestamp-enabled",
	"no-appendfsync-on-rewrite", "auto-aof-rewrite-percentage", "auto-aof-rewrite-min-size",
	"latency-monitor-threshold", "list-compress-depth", "stream-node-max-bytes",
	"stream-node-max-entries", "activerehashing", "dynamic-hz", "aof-rewrite-incremental-fsync",
	"rdb-save-incremental-fsync", "jemalloc-bg-thread", "activedefrag", "crash-log-enabled",
	"crash-memcheck-enabled", "syslog-enabled", "syslog-ident", "syslog-facility", "enable-module-command", "locale-collate", "appenddirname",
	"active-expire-effort", "cluster-allow-reads-when-down", "cluster-allow-pubsubshard-when-down",
	"cluster-allow-replica-migration", "cluster-migration-barrier", "cluster-replica-validity-factor",
	"cluster-link-sendbuf-limit", "cluster-announce-hostname", "cluster-announce-human-nodename",
	"cluster-preferred-endpoint-type",
	"close-on-oom", "propagation-error-behavior", "lua-replicate-commands",
	"client-query-buffer-limit-ignored", "replica-announced", "maxmemory-clients", "maxmemory-eviction-tenacity"}

func (c *Config) registerParams() {
	c.add("bind", false, func(c *Config) string { return strings.Join(c.Bind, " ") },
		func(c *Config, v string) error { c.Bind = strings.Fields(v); return nil })
	c.add("port", false, func(c *Config) string { return strconv.Itoa(c.Port) },
		func(c *Config, v string) error {
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 || n > 65535 {
				return errors.New("argument must be between 0 and 65535 inclusive")
			}
			c.Port = n
			return nil
		})
	c.add("protobuf-port", false, func(c *Config) string { return strconv.Itoa(c.ProtobufPort) },
		func(c *Config, v string) error {
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 || n > 65535 {
				return errors.New("argument must be between 0 and 65535 inclusive")
			}
			c.ProtobufPort = n
			return nil
		})
	c.add("databases", false, func(c *Config) string { return strconv.Itoa(c.Databases) },
		func(c *Config, v string) error {
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 || n > 1<<20 {
				return errors.New("argument must be between 1 and 1048576 inclusive")
			}
			c.Databases = n
			return nil
		})
	c.add("shards", false, func(c *Config) string { return strconv.Itoa(c.Shards) },
		func(c *Config, v string) error {
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 || n > 65536 || n&(n-1) != 0 {
				return errors.New("argument must be a power of two between 1 and 65536")
			}
			c.Shards = n
			return nil
		})
	c.registerWebParams()
	c.registerClusterParams()
	c.registerTLSParams()
	c.registerPerfParams()
	c.strParam("dir", true, &c.Dir)
	c.add("dbfilename", true, func(c *Config) string { return c.DBFilename },
		func(c *Config, v string) error {
			if strings.ContainsAny(v, `/\`) {
				return errors.New("dbfilename can't be a path, just a filename")
			}
			c.DBFilename = v
			return nil
		})
	c.strParam("appendfilename", false, &c.AppendFilename)
	c.add("enable-debug-command", false, func(c *Config) string { return c.enableDebug },
		func(c *Config, v string) error {
			switch v = strings.ToLower(v); v {
			case "no", "yes", "local":
				c.enableDebug = v
				return nil
			}
			return errors.New("argument(s) must be one of the following: no, yes, local")
		})
	c.add("enable-protected-configs", false, func(c *Config) string { return c.enableProtected },
		func(c *Config, v string) error {
			switch v = strings.ToLower(v); v {
			case "no", "yes", "local":
				c.enableProtected = v
				return nil
			}
			return errors.New("argument(s) must be one of the following: no, yes, local")
		})
	// Writing the snapshot to an arbitrary path is a well-known way to plant
	// files, so these follow Redis's PROTECTED_CONFIG.
	for _, n := range []string{"dir", "dbfilename", "appendfilename"} {
		c.params[n].protected = true
	}
	c.strParam("logfile", false, &c.LogFile)
	c.strParam("pidfile", false, &c.PidFile)
	c.strParam("unixsocket", false, &c.UnixSocket)
	c.add("unixsocketperm", false, func(c *Config) string {
		if c.unixSocketPermStr == "" {
			return "0"
		}
		return c.unixSocketPermStr
	},
		func(c *Config, v string) error {
			n, err := strconv.ParseUint(v, 8, 32)
			if err != nil || n > 0o777 {
				return errors.New("argument must be an octal permission such as 700")
			}
			c.UnixSocketPerm, c.unixSocketPermStr = fs.FileMode(n), v
			return nil
		})
	c.add("loglevel", true, func(c *Config) string { return c.LogLevel },
		func(c *Config, v string) error {
			switch v {
			case "debug", "verbose", "notice", "warning", "nothing":
				c.LogLevel = v
				return nil
			}
			return errors.New("argument(s) must be one of the following: debug, verbose, notice, warning, nothing")
		})
	c.add("appendfsync", true, func(c *Config) string { return c.AppendFsync },
		func(c *Config, v string) error {
			v = strings.ToLower(v)
			switch v {
			case "always", "everysec", "no":
				c.AppendFsync = v
				return nil
			}
			return errors.New("argument(s) must be one of the following: always, everysec, no")
		})
	c.boolParam("appendonly", &c.AppendOnly)
	c.boolParam("protected-mode", &c.ProtectedMode)
	c.add("save", true, func(c *Config) string {
		parts := []string{}
		for _, s := range c.Save {
			parts = append(parts, strconv.FormatInt(s[0], 10), strconv.FormatInt(s[1], 10))
		}
		return strings.Join(parts, " ")
	}, func(c *Config, v string) error {
		f := strings.Fields(v)
		if len(f)%2 != 0 {
			return errors.New("Invalid save parameters")
		}
		var rules [][2]int64
		for i := 0; i < len(f); i += 2 {
			a, e1 := strconv.ParseInt(f[i], 10, 64)
			b, e2 := strconv.ParseInt(f[i+1], 10, 64)
			if e1 != nil || e2 != nil || a < 1 || b < 0 {
				return errors.New("Invalid save parameters")
			}
			rules = append(rules, [2]int64{a, b})
		}
		c.Save = rules
		return nil
	})
	c.memParam("maxmemory", &c.MaxMemory)
	c.registerGCHeapFloor()
	c.registerGCMemoryLimit()
	c.add("maxmemory-policy", true, func(c *Config) string { return PolicyName(c.MaxMemoryPolicy.Load()) },
		func(c *Config, v string) error {
			for i, n := range policyNames {
				if strings.EqualFold(n, v) {
					c.MaxMemoryPolicy.Store(int32(i))
					return nil
				}
			}
			return errors.New("argument(s) must be one of the following: " + strings.Join(policyNames, ", "))
		})
	c.intParam("maxmemory-samples", &c.MaxMemorySamples, 1, 64)
	c.intParam("maxclients", &c.MaxClients, 1, 1<<31)
	c.intParam("timeout", &c.Timeout, 0, 1<<31)
	c.intParam("tcp-keepalive", &c.TCPKeepAlive, 0, 1<<31)
	c.intParam("hz", &c.Hz, 1, 500)
	c.intParam("slowlog-log-slower-than", &c.SlowlogSlowerThan, -1, 1<<62)
	c.intParam("slowlog-max-len", &c.SlowlogMaxLen, 0, 1<<31)
	c.memParam("proto-max-bulk-len", &c.ProtoMaxBulkLen)
	c.memParam("client-query-buffer-limit", &c.ClientQueryBufLimit)
	c.intParam("lua-time-limit", c.LuaTimeLimit, 0, 1<<62)
	c.intParam("busy-reply-threshold", &c.BusyReplyThreshold, 0, 1<<62)
	c.intParam("script-debug-idle-timeout", &c.ScriptDebugIdleTimeout, 0, 1<<31)
	c.intParam("script-debug-max-session", &c.ScriptDebugMaxSession, 0, 1<<31)
	c.intParam("lfu-log-factor", &c.LFULogFactor, 0, 1<<31)
	c.intParam("lfu-decay-time", &c.LFUDecayTime, 0, 1<<31)
	c.intParam("tracking-table-max-keys", &c.TrackingTableMaxKeys, 0, math.MaxInt64)
	c.memParam("repl-backlog-size", &c.ReplBacklogSize)
	c.intParam("repl-backlog-ttl", &c.ReplBacklogTTL, 0, 1<<31)
	c.boolParam("repl-disable-tcp-nodelay", &c.ReplDisableTCPNoDelay)
	c.boolParam("replica-read-only", &c.ReplicaReadOnly)
	c.intParam("replica-apply-workers", &c.ReplicaApplyWorkers, 1, 64)
	c.boolParam("stop-writes-on-bgsave-error", &c.StopWritesOnBgsave)
	c.boolParam("rdbcompression", &c.RDBCompression)
	c.boolParam("lazyfree-lazy-user-del", &c.LazyFreeUserDel)
	c.boolParam("active-expire-enabled", &c.ActiveExpire)
	c.intParam("hash-max-listpack-entries", &c.HashMaxEntries, 0, 1<<62)
	c.intParam("hash-max-listpack-value", &c.HashMaxValue, 0, 1<<62)
	c.intParam("hash-max-ziplist-entries", &c.HashMaxEntries, 0, 1<<62)
	c.intParam("hash-max-ziplist-value", &c.HashMaxValue, 0, 1<<62)
	c.intParam("set-max-intset-entries", &c.SetMaxIntset, 0, 1<<62)
	c.memParam("hll-sparse-max-bytes", &c.HLLSparseMaxBytes)
	c.intParam("set-max-listpack-entries", &c.SetMaxEntries, 0, 1<<62)
	c.intParam("set-max-listpack-value", &c.SetMaxValue, 0, 1<<62)
	c.intParam("zset-max-listpack-entries", &c.ZSetMaxEntries, 0, 1<<62)
	c.intParam("zset-max-listpack-value", &c.ZSetMaxValue, 0, 1<<62)
	c.intParam("zset-max-ziplist-entries", &c.ZSetMaxEntries, 0, 1<<62)
	c.intParam("zset-max-ziplist-value", &c.ZSetMaxValue, 0, 1<<62)
	c.intParam("list-max-listpack-size", &c.ListMaxSize, -5, 1<<62)
	c.intParam("list-max-ziplist-size", &c.ListMaxSize, -5, 1<<62)
	c.intParam("pubsub-max-queued-messages", &c.PubsubBufferLimit, 1, 1<<40)
	c.add("notify-keyspace-events", true, func(c *Config) string { return NotifyFlagsString(c.NotifyFlags.Load()) },
		func(c *Config, v string) error {
			f, ok := ParseNotifyFlags(v)
			if !ok {
				return errors.New("Invalid event class character. Use 'Ag$lshzxeKEtmdn'.")
			}
			c.NotifyFlags.Store(f)
			return nil
		})
	c.registerCredentialParams()
	c.add("replicaof", false, func(c *Config) string { return c.ReplicaOf },
		func(c *Config, v string) error { c.ReplicaOf = v; return nil })
	c.add("slaveof", false, func(c *Config) string { return c.ReplicaOf },
		func(c *Config, v string) error { c.ReplicaOf = v; return nil })
	c.add("rename-command", false, func(c *Config) string { return "" },
		func(c *Config, v string) error {
			f := strings.Fields(v)
			if len(f) != 2 {
				return errors.New("rename-command needs two arguments")
			}
			c.renamed[strings.ToLower(f[0])] = strings.Trim(f[1], "\"")
			return nil
		})
	c.add("client-output-buffer-limit", true, func(c *Config) string { return c.OutputLimits().String() },
		func(c *Config, v string) error {
			l, err := ParseOutputLimits(c.OutputLimits(), v)
			if err != nil {
				return err
			}
			c.outputLimits.Store(&l)
			return nil
		})
	for _, n := range ignoredParams {
		n := n
		var val string
		c.add(n, true, func(c *Config) string { return val }, func(c *Config, v string) error { val = v; return nil })
	}
}

// RequirePass returns the configured password.
func (c *Config) RequirePass() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.pass.value
}

// MasterAuth returns masterauth.
func (c *Config) MasterAuth() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.master.value
}

// Renamed returns the rename-command map.
func (c *Config) Renamed() map[string]string { return c.renamed }

// GetString returns any string field under lock.
func (c *Config) GetString(fn func(c *Config) string) string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return fn(c)
}

// Set changes a parameter. When startup is false immutable params fail.
func (c *Config) Set(name, value string, startup bool) error {
	name = strings.ToLower(name)
	p, ok := c.params[name]
	if !ok {
		return fmt.Errorf("Unknown option or number of arguments for CONFIG SET - '%s'", name)
	}
	if !startup && !p.mutable {
		return fmt.Errorf("CONFIG SET failed (possibly related to argument '%s') - can't set immutable config", name)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	var err error
	if p.setSrc != nil {
		err = p.setSrc(c, value, c.setSource(startup))
	} else {
		err = p.set(c, value)
	}
	if err != nil {
		if startup {
			return fmt.Errorf("'%s %s': %v", name, value, err)
		}
		return fmt.Errorf("CONFIG SET failed (possibly related to argument '%s') - %v", name, err)
	}
	if startup {
		c.markSet(name)
	}
	return nil
}

// markSet records name as given at startup. The caller holds c.mu.
func (c *Config) markSet(name string) {
	if c.set == nil {
		c.set = make(map[string]bool)
	}
	c.set[name] = true
	c.set[rewriteCanonical(name)] = true
}

// setSource is the credential source of a Set call: SourceRuntime for CONFIG
// SET, else the level ParseArgsEnv is applying. A startup Set outside
// ParseArgsEnv (LoadFile, embedders, tests) counts as the config file. The
// caller holds c.mu.
func (c *Config) setSource(startup bool) Source {
	switch {
	case !startup:
		return SourceRuntime
	case c.parsing != SourceDefault:
		return c.parsing
	}
	return SourceConfigFile
}

// IsSet reports whether name (or the alias that maps to it) was set by a
// config file or command-line flag. Defaults and CONFIG SET do not count.
func (c *Config) IsSet(name string) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.set[strings.ToLower(name)]
}

// Validate runs cross-field checks after parsing. It fails when an explicit
// web-port equals port, when protobuf-port or tls-port equals another
// listener's port, or when the tls-* settings are incomplete (see
// TLSSettings.Check).
func (c *Config) Validate() error {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if tp := c.tls.Port; tp != 0 {
		switch tp {
		case c.Port:
			return fmt.Errorf("tls-port %d is the same as port; the TLS listener needs a port of its own", tp)
		case c.ProtobufPort:
			return fmt.Errorf("tls-port %d is the same as protobuf-port", tp)
		case c.WebPort:
			return fmt.Errorf("tls-port %d is the same as web-port; pick another, or web-port 0 to turn the console off", tp)
		}
	}
	if err := c.tls.Check(); err != nil {
		return err
	}
	if c.WebPort != 0 && c.WebPort == c.Port && c.set["web-port"] {
		return fmt.Errorf("web-port %d is the same as port %d; pick another web-port, or 0 to turn the console off: %w",
			c.WebPort, c.Port, ErrWebPortConflict)
	}
	switch {
	case c.ProtobufPort == 0:
	case c.ProtobufPort == c.Port:
		return fmt.Errorf("protobuf-port %d is the same as port; the protobuf listener needs a port of its own", c.ProtobufPort)
	case c.ProtobufPort == c.WebPort:
		return fmt.Errorf("protobuf-port %d is the same as web-port; pick another, or web-port 0 to turn the console off", c.ProtobufPort)
	}
	return nil
}

// WebPortCollides reports the soft case of a web-port equal to port: the port
// was moved but web-port was left at its default.
func (c *Config) WebPortCollides() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.WebPort != 0 && c.WebPort == c.Port && !c.set["web-port"]
}

// EnableDebugCommand returns enable-debug-command: "no", "yes" or "local"
// (allowed for connections from this host only). It is fixed at startup.
func (c *Config) EnableDebugCommand() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.enableDebug
}

// SetFromClient is CONFIG SET from a connection: it refuses protected params
// unless enable-protected-configs is yes, or local and the connection is
// local. arg is the name as the client gave it, for the error text.
func (c *Config) SetFromClient(arg, value string, local bool) error {
	if p, ok := c.params[strings.ToLower(arg)]; ok && p.protected {
		c.mu.RLock()
		mode := c.enableProtected
		c.mu.RUnlock()
		if mode != "yes" && (mode != "local" || !local) {
			return fmt.Errorf("CONFIG SET failed (possibly related to argument '%s') - can't set protected config", arg)
		}
	}
	return c.Set(arg, value, false)
}

// Get returns name/value pairs matching a glob pattern.
func (c *Config) Get(pattern string) [][2]string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	pattern = strings.ToLower(pattern)
	var out [][2]string
	seen := map[string]bool{}
	names := append([]string(nil), c.order...)
	sort.Strings(names)
	for _, n := range names {
		if seen[n] || n == "rename-command" {
			continue
		}
		if ds.Match(pattern, n, true) {
			seen[n] = true
			out = append(out, [2]string{n, c.params[n].get(c)})
		}
	}
	return out
}

// Mutable reports whether CONFIG SET may change the named parameter at run
// time; it is false for an unknown name.
func (c *Config) Mutable(name string) bool {
	p, ok := c.params[strings.ToLower(name)]
	return ok && p.mutable
}

// Protected reports whether CONFIG SET refuses the named parameter unless
// enable-protected-configs allows it; it is false for an unknown name.
func (c *Config) Protected(name string) bool {
	p, ok := c.params[strings.ToLower(name)]
	return ok && p.protected
}

// Has reports whether a parameter exists.
func (c *Config) Has(name string) bool { _, ok := c.params[strings.ToLower(name)]; return ok }

// ErrNoConfigFile is returned by Rewrite when the server was started without
// a config file. Its text is Redis's wire error message.
var ErrNoConfigFile = errors.New("The server is running without a config file")

// LoadFile parses a redis.conf style file and records it as ConfigFile, the
// target of CONFIG REWRITE. Included files are applied but never become
// ConfigFile.
func (c *Config) LoadFile(path string) error {
	c.ConfigFile = path
	return c.loadFile(path)
}

// loadFile applies the directives in path, following include directives.
func (c *Config) loadFile(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }() // best-effort: read-only or teardown
	sc := bufio.NewScanner(f)
	ln := 0
	for sc.Scan() {
		ln++
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		args, ok := resp.SplitArgs(line)
		if !ok || len(args) == 0 {
			return fmt.Errorf("%s:%d: unbalanced quotes", path, ln)
		}
		if strings.EqualFold(args[0], "include") && len(args) == 2 {
			if err := c.loadFile(args[1]); err != nil {
				return err
			}
			continue
		}
		if err := c.applyDirective(args); err != nil {
			return fmt.Errorf("%s:%d: %v", path, ln, err)
		}
	}
	return sc.Err()
}

func (c *Config) applyDirective(args []string) error {
	name := strings.ToLower(args[0])
	if name == "user" {
		return c.addUserDirective(args)
	}
	val := strings.Join(args[1:], " ")
	if name == "rename-command" && len(args) == 3 && args[2] == "" {
		// Joining would lose the empty new name that disables a command;
		// the setter strips these quotes back off.
		val = args[1] + ` ""`
	}
	if name == "save" && !c.saveSeen {
		c.saveSeen = true
		c.Save = nil
		if val == "" || val == `""` {
			return nil
		}
		val = strings.Join(append(strings.Fields(c.saveString()), strings.Fields(val)...), " ")
	} else if name == "save" {
		val = strings.Join(append(strings.Fields(c.saveString()), strings.Fields(val)...), " ")
	}
	return c.Set(name, val, true)
}

func (c *Config) saveString() string { return c.params["save"].get(c) }

// ParseArgs applies redis-server style arguments without an environment; it
// is ParseArgsEnv(args, nil).
func (c *Config) ParseArgs(args []string) error { return c.ParseArgsEnv(args, nil) }

// ParseArgsEnv applies redis-server style arguments (an optional config file
// path followed by --name value pairs; legacy -listenAddr is supported) and
// the DISTCACHE_* environment read through lookup (nil: none). Precedence is
// built-in default < config file (with includes) < environment < command
// line. requirepass and masterauth are resolved last: the highest level
// that gave one wins, a lower-level secret file is never read, and with no
// password source at all the implicit /run/secrets/distcache_password is
// used when it exists. StartupNotes holds what to log about the sources.
func (c *Config) ParseArgsEnv(args []string, lookup func(string) (string, bool)) error {
	c.mu.Lock()
	c.notes = nil
	c.pass.inputs, c.master.inputs = nil, nil
	c.mu.Unlock()
	defer c.setParsing(SourceDefault)
	c.setParsing(SourceConfigFile)
	i := 0
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		if err := c.LoadFile(args[0]); err != nil {
			return err
		}
		i = 1
	}
	if lookup != nil {
		c.setParsing(SourceEnv)
		if err := c.applyEnv(lookup); err != nil {
			return err
		}
	}
	c.setParsing(SourceArgs)
	if err := c.applyArgs(args[i:]); err != nil {
		return err
	}
	c.setParsing(SourceDefault)
	return c.resolveCredentials()
}

// setParsing records the level ParseArgsEnv is applying.
func (c *Config) setParsing(level Source) {
	c.mu.Lock()
	c.parsing = level
	c.mu.Unlock()
}

// applyArgs applies --name value pairs and legacy -listenAddr.
func (c *Config) applyArgs(args []string) error {
	i := 0
	for i < len(args) {
		a := args[i]
		if a == "-listenAddr" || a == "--listenAddr" {
			if i+1 >= len(args) {
				return errors.New("missing value for -listenAddr")
			}
			host, port, ok := strings.Cut(args[i+1], ":")
			if !ok {
				return errors.New("-listenAddr must be host:port")
			}
			if host != "" {
				c.Bind = []string{host}
			}
			if err := c.Set("port", port, true); err != nil {
				return err
			}
			i += 2
			continue
		}
		if !strings.HasPrefix(a, "--") {
			return fmt.Errorf("unexpected argument %q", a)
		}
		name := strings.TrimPrefix(a, "--")
		var vals []string
		i++
		for i < len(args) && !strings.HasPrefix(args[i], "--") {
			vals = append(vals, args[i])
			i++
		}
		if err := c.applyDirective(append([]string{name}, vals...)); err != nil {
			return err
		}
	}
	return nil
}

// Rewrite writes the current configuration to the config file, keeping its
// permission bits. A password from the environment, a secret file or
// generation is never written (see rewriteCredentials).
func (c *Config) Rewrite() error {
	if c.ConfigFile == "" {
		return ErrNoConfigFile
	}
	// lines maps each managed parameter to its rewritten line ("" omits it).
	lines := map[string]string{}
	var names []string
	for _, p := range c.Get("*") {
		// Like Redis, rewrite only the canonical name of an alias.
		if rewriteCanonical(p[0]) != p[0] {
			continue
		}
		names = append(names, p[0])
		switch {
		case p[0] == "save" && p[1] == "":
			lines[p[0]] = `save ""`
		case p[1] != "":
			lines[p[0]] = p[0] + " " + strconv.Quote(p[1])
		default:
			lines[p[0]] = ""
		}
	}
	c.rewriteCredentials(lines)
	if c.rewriteUsers(lines) {
		names = append(names, "user")
	}
	old, err := os.ReadFile(c.ConfigFile)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	// Like Redis's rewriteConfig, keep every line this does not manage
	// (comments, include, rename-command...) and update managed ones in
	// place, then append the parameters the file did not mention.
	const marker = "# Generated by DistCache CONFIG REWRITE"
	var b strings.Builder
	written := map[string]bool{}
	hasMarker := false
	for _, line := range strings.SplitAfter(string(old), "\n") {
		if line == "" {
			continue
		}
		trimmed := strings.TrimSpace(line)
		hasMarker = hasMarker || trimmed == marker
		args, ok := resp.SplitArgs(trimmed)
		if trimmed == "" || trimmed[0] == '#' || !ok || len(args) == 0 {
			b.WriteString(strings.TrimSuffix(line, "\n") + "\n")
			continue
		}
		name := rewriteCanonical(strings.ToLower(args[0]))
		repl, managed := lines[name]
		if !managed {
			b.WriteString(strings.TrimSuffix(line, "\n") + "\n")
			continue
		}
		if !written[name] && repl != "" {
			b.WriteString(repl + "\n")
		}
		written[name] = true
	}
	for _, n := range names {
		if written[n] || lines[n] == "" {
			continue
		}
		if !hasMarker {
			b.WriteString(marker + "\n")
			hasMarker = true
		}
		b.WriteString(lines[n] + "\n")
	}
	return writeKeepingMode(c.ConfigFile, []byte(b.String()))
}

// writeKeepingMode replaces path with data through a temp file and a rename.
// The new file gets the old file's permission bits, or 0600 when path does
// not exist yet (it may hold a password).
func writeKeepingMode(path string, data []byte) error {
	mode := os.FileMode(0o600)
	if fi, err := os.Stat(path); err == nil {
		mode = fi.Mode().Perm()
	}
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Chmod(mode) // the umask, or an old temp file, may differ
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(tmp) // best-effort: the original file is untouched
		return err
	}
	return os.Rename(tmp, path)
}

// rewriteCanonical maps a legacy alias to the parameter name CONFIG REWRITE
// writes for it.
func rewriteCanonical(name string) string {
	switch name {
	case "slaveof":
		return "replicaof"
	case "lua-time-limit":
		return "busy-reply-threshold"
	case "io-threads":
		return "threads"
	}
	return strings.Replace(name, "ziplist", "listpack", 1)
}

// registerWebParams registers the static web console parameters.
func (c *Config) registerWebParams() {
	c.add("web-port", false, func(c *Config) string { return strconv.Itoa(c.WebPort) },
		func(c *Config, v string) error {
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 || n > 65535 {
				return errors.New("argument must be between 0 and 65535 inclusive")
			}
			c.WebPort = n
			return nil
		})
	c.strParam("web-bind", false, &c.WebBind)
	c.add("web-tls", false, func(c *Config) string { return c.WebTLS },
		func(c *Config, v string) error {
			switch m := strings.ToLower(v); m {
			case "auto", "on", "off":
				c.WebTLS = m
				return nil
			}
			return errors.New("argument must be one of the following: auto, on, off")
		})
	c.strParam("web-tls-cert", false, &c.WebTLSCert)
	c.strParam("web-tls-key", false, &c.WebTLSKey)
	c.listParam("web-tls-hosts", &c.WebTLSHosts, nil)
	c.listParam("web-trusted-proxy", &c.WebTrustedProxy, validIPOrCIDR)
	c.add("web-insecure", false, func(c *Config) string { return yesno(c.WebInsecure) },
		func(c *Config, v string) error {
			b, err := parseYesNo(v)
			if err != nil {
				return err
			}
			c.WebInsecure = b
			return nil
		})
	c.add("web-session-timeout", false, func(c *Config) string { return c.WebSessionTimeout.String() },
		func(c *Config, v string) error {
			d, err := parseDuration(v)
			if err != nil {
				return err
			}
			if d < minWebSessionTimeout {
				return errors.New("argument must be at least 1m")
			}
			c.WebSessionTimeout = d
			return nil
		})
}

// listParam registers a static comma-separated list parameter. A repeated
// directive replaces the list. When check is non-nil every entry must pass it.
func (c *Config) listParam(name string, p *[]string, check func(string) error) {
	c.add(name, false, func(c *Config) string { return strings.Join(*p, ",") },
		func(c *Config, v string) error {
			var out []string
			for _, f := range strings.Split(v, ",") {
				if f = strings.TrimSpace(f); f != "" {
					if check != nil {
						if err := check(f); err != nil {
							return err
						}
					}
					out = append(out, f)
				}
			}
			*p = out
			return nil
		})
}

// validIPOrCIDR accepts an IP address or a CIDR block.
func validIPOrCIDR(v string) error {
	if net.ParseIP(v) != nil {
		return nil
	}
	if _, _, err := net.ParseCIDR(v); err == nil {
		return nil
	}
	return fmt.Errorf("invalid IP or CIDR %q", v)
}

// minWebSessionTimeout is the shortest accepted web-session-timeout; shorter
// values would expire sessions before a user could act.
const minWebSessionTimeout = time.Minute

// parseDuration accepts Go duration syntax ("30m") or plain seconds ("1800").
func parseDuration(v string) (time.Duration, error) {
	if n, err := strconv.ParseInt(v, 10, 64); err == nil {
		if n < 0 || n > int64(math.MaxInt64/time.Second) {
			return 0, errors.New("argument is out of range for a duration")
		}
		return time.Duration(n) * time.Second, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < 0 {
		return 0, errors.New("argument must be a duration such as 30m or a number of seconds")
	}
	return d, nil
}
