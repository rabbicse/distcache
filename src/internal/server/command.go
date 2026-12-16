// Command descriptors, flags and the per-invocation Ctx passed to handlers.

package server

import (
	"bytes"
	"math"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/rabbicse/distcache/src/internal/acl"
	"github.com/rabbicse/distcache/src/internal/ds/vectorset"
	"github.com/rabbicse/distcache/src/internal/resp"
	"github.com/rabbicse/distcache/src/internal/storage"
)

// Flag describes command properties (mirrors Redis command flags).
type Flag uint64

const (
	// FlagWrite marks a command that may modify the dataset (write shard locks, propagation).
	FlagWrite Flag = 1 << iota
	// FlagReadonly marks a command that only reads data (read shard locks).
	FlagReadonly
	// FlagDenyOOM rejects the command with OOM when maxmemory is exceeded after eviction.
	FlagDenyOOM
	// FlagAdmin marks administrative commands (CONFIG, DEBUG, SHUTDOWN ...).
	FlagAdmin
	// FlagPubSub marks Pub/Sub commands, which are allowed in subscribed RESP2 context.
	FlagPubSub
	// FlagNoScript forbids the command inside Lua scripts and functions.
	FlagNoScript
	// FlagBlocking marks a command that may block the client (BLPOP, XREAD BLOCK ...).
	FlagBlocking
	// FlagLoading allows the command while the dataset is loading.
	FlagLoading
	// FlagStale allows the command on a replica with a stale link to its master.
	FlagStale
	// FlagSkipMonitor hides the command from MONITOR output.
	FlagSkipMonitor
	// FlagSkipSlowlog excludes the command from the slow log.
	FlagSkipSlowlog
	// FlagFast marks an O(1) or O(log N) command (Redis "fast").
	FlagFast
	// FlagNoAuth allows the command before the client has authenticated.
	FlagNoAuth
	// FlagMayReplicate marks a command that may propagate effects although not a write.
	FlagMayReplicate
	// FlagNoMulti forbids queueing the command inside MULTI.
	FlagNoMulti
	// FlagAllowBusy allows the command while a script is running (BUSY state).
	FlagAllowBusy
	// FlagGlobal: the handler walks the whole keyspace and locks shards
	// itself when executed standalone (KEYS, SCAN, RANDOMKEY ...).
	FlagGlobal
	// FlagLockAll: the command must hold every shard lock (FLUSHALL, SWAPDB,
	// EVAL ...) and runs inside the snapshot barrier.
	FlagLockAll
	// FlagTxControl: MULTI/EXEC/DISCARD/WATCH/QUIT/RESET are never queued.
	FlagTxControl
	// FlagNoPropagate: never written to AOF/replicas even if dirty.
	FlagNoPropagate
	// FlagExclusive takes write shard locks for a command that is not a
	// write: PFCOUNT stores the cardinality it computes in the HLL header.
	// It is internal and not reported by COMMAND INFO.
	FlagExclusive
	// FlagNoCombine keeps a single-shard write off the shard combiner
	// (storage.Keyspace.Combine), which may run it on another client's
	// goroutine: MIGRATE waits on the network there and would stall that
	// unrelated client. It is internal and not reported by COMMAND INFO.
	FlagNoCombine
	// FlagAsking marks commands a cluster node serves for a slot it is
	// importing as if the client had sent ASKING (RESTORE-ASKING).
	FlagAsking
	// FlagModule marks a command of a Redis 8 module (BF.ADD, JSON.SET ...);
	// addModuleCommands sets it. COMMAND INFO reports it as "module".
	FlagModule
)

var flagNames = map[string]Flag{
	"write": FlagWrite, "readonly": FlagReadonly, "denyoom": FlagDenyOOM, "admin": FlagAdmin,
	"pubsub": FlagPubSub, "noscript": FlagNoScript, "blocking": FlagBlocking, "loading": FlagLoading,
	"stale": FlagStale, "skip_monitor": FlagSkipMonitor, "skip_slowlog": FlagSkipSlowlog, "fast": FlagFast,
	"no_auth": FlagNoAuth, "may_replicate": FlagMayReplicate, "no_multi": FlagNoMulti,
	"allow_busy": FlagAllowBusy, "global": FlagGlobal, "lockall": FlagLockAll, "txctl": FlagTxControl,
	"noprop": FlagNoPropagate, "exclusive": FlagExclusive, "nocombine": FlagNoCombine,
	"asking": FlagAsking,
}

// Handler executes a command.
type Handler func(c *Ctx)

// KeysFunc extracts key argument positions. lockAll=true forces locking the
// entire keyspace (e.g. SORT with BY/GET patterns).
type KeysFunc func(args [][]byte) (pos []int, lockAll bool)

// Command is an entry in the command table.
type Command struct {
	Name  string
	Arity int
	Flags Flag
	First int
	Last  int
	Step  int
	Group string
	Keys  KeysFunc
	// LockKeys, when set, returns positions of keys the handler reads that
	// the key spec does not declare (a key addressed through a subcommand,
	// such as MEMORY USAGE key). They are locked like declared keys, also by
	// EXEC, but are not reported by COMMAND GETKEYS.
	LockKeys KeysFunc
	Handler  Handler
	// prepare is moduleCommand.Prepare.
	prepare func(*Ctx)
	Subs    []string
	// Calls and Nanos count the calls of a command outside the command
	// table; a table command counts in the server's stripes instead
	// (stripedStats.countCall), and callsOf adds both up.
	Calls atomic.Int64
	// Nanos is the total run time of the calls, in nanoseconds. INFO
	// commandstats reports it in microseconds; keeping nanoseconds costs the
	// same single add and lets sub-microsecond commands count.
	Nanos    atomic.Int64
	Rejected atomic.Int64
	Failed   atomic.Int64
	// Notification metadata.
	NotifyClass int64
	Event       string
	// Module is the module name of a module command ("bf"), empty for a
	// built-in. Summary, Complexity, Since and History are its COMMAND DOCS
	// fields (module.go); its ACL categories are in acl.
	Module                     string
	Summary, Complexity, Since string
	History                    [][2]string
	// Args is the argument table COMMAND DOCS reports for a module command
	// (module_args.go); built-ins have theirs in redisCommandDocs.
	Args []moduleArg
	// docs caches the encoded COMMAND DOCS value, [0] in RESP2 and [1] in
	// RESP3 (command_docs.go).
	docs [2]atomic.Pointer[[]byte]
	// noTrack keeps a read-only command's keys out of the client-side
	// caching table: EVAL_RO, EVALSHA_RO and FCALL_RO, whose commands are
	// remembered instead, as in Redis.
	noTrack bool
	// batch marks a command whose pipelined repeats may run as one batch
	// (batch.go).
	batch bool
	// evalScript marks EVAL and EVAL_RO (evalByBody) and EVALSHA and
	// EVALSHA_RO (evalBySha), which may run on their declared keys' shards
	// only (scripting_keys.go); 0 for every other command.
	evalScript uint8
	// shardChannels marks SPUBLISH, SSUBSCRIBE and SUNSUBSCRIBE, whose shard
	// channels cluster mode routes like keys (cluster_route.go).
	shardChannels bool
	// transientArgs marks a command that keeps no reference to its argument
	// slice or bytes once call returns, so the connection reads a later
	// request into the same memory; see transientArgCommands.
	transientArgs bool
	// trackWrites says which of a write's keys it changes, for client-side
	// caching invalidation: all of them, or only its destination.
	trackWrites uint8
	// statIdx numbers the command for its striped call counters, from 1
	// (stripedStats.initCommands); 0 means it counts in Calls and Nanos.
	statIdx int32
	// loopLeave says whether, and why, the command always moves its client
	// from an event loop to a goroutine first (net-mode epoll;
	// markLoopHandOff).
	loopLeave loopReason
	// loopAOF marks the commands whose reply waits for the AOF when they
	// write (writes and EXEC): under appendfsync always they leave the loop.
	loopAOF bool
	// acl is the command's ACL view (categories, key and channel specs,
	// subcommands), under its original name; set by buildACL.
	acl *acl.Command
}

// Values of Command.trackWrites.
const (
	trackWritesAll   uint8 = iota // every key
	trackWritesFirst              // the first key (SINTERSTORE dst ..., BITOP op dst ...)
	trackWritesLast               // the last key (COPY src dst, SORT ... STORE dst)
)

// Has reports whether f is set.
func (c *Command) Has(f Flag) bool { return c.Flags&f != 0 }

// KeyPositions returns the key argument indexes.
func (c *Command) KeyPositions(args [][]byte) ([]int, bool) {
	if c.Keys != nil {
		return c.Keys(args)
	}
	if c.First == 0 {
		return nil, false
	}
	last := c.Last
	if last < 0 {
		last = len(args) + last
	}
	var pos []int
	for i := c.First; i <= last && i < len(args); i += c.Step {
		pos = append(pos, i)
	}
	return pos, false
}

func parseFlags(s string) Flag {
	var f Flag
	for _, n := range strings.Fields(s) {
		v, ok := flagNames[n]
		if !ok {
			panic("unknown flag " + n)
		}
		f |= v
	}
	return f
}

// ---- execution context ----

// Ctx carries everything a handler needs. It is valid only until the
// handler returns: the client reuses it for its next command, so anything
// that runs later, such as a goroutine the handler starts, must copy the
// fields it needs instead of keeping the Ctx.
type Ctx struct {
	server *Server
	client *Client
	Cmd    *Command
	Args   [][]byte
	W      *resp.Writer
	DB     *storage.DB

	unit  *executionUnit
	dirty int64
	// prop replaces the propagated commands when set.
	prop    [][][]byte
	propSet bool
	// noSignal marks a change Redis counts and propagates without calling
	// signalModifiedKey: WATCH, client-side caching, blocked clients and
	// keyspace events are left alone (XACK, an XACKDEL that deleted nothing).
	noSignal bool
	// memExact marks a write whose handler stored every key it changed with
	// a storage call that accounts memory itself (Set, SetValue, Overwrite,
	// Delete) and changed no value after that, so runHandler skips the
	// recount with DB.Updated (a second map lookup per key).
	memExact bool
	keys     []string
	// keyFirst and keyStep describe keys when it was taken straight from the
	// command's key range: keys[j] is argument keyFirst+j*keyStep. Arg then
	// returns the string already built instead of converting again. keyStep
	// is 0 when keys came from anywhere else.
	keyFirst, keyStep int
	allLocks          bool // every shard is already locked (lockall command, EXEC with LockAll, script not on its keys only)
	// keysLocked reports that the shards of keysOf(Cmd, Args) are already
	// locked by call or by the enclosing EXEC, so withKeys must not relock.
	keysLocked bool
	// writeLocked reports that the shard locks held for this command are
	// write locks, so a non-write command (FlagExclusive) may mutate values.
	writeLocked bool
	inMulti     bool
	inScript    bool
	isMaster    bool // replication stream from our master

	// blocking support
	canBlock        bool
	blocked         bool
	blockKeys       []string
	blockTimeout    int64 // ms, 0 = forever
	blockWakeMs     int64 // unix ms to re-run the command at without a write, 0 = never
	timeoutReply    func(w *resp.Writer)
	blockState      any
	blockDeadlineMs int64
	errored         bool

	// start is the clock reading call took when the command began; its
	// duration is measured from it.
	start time.Time
	// ranFor is the duration of a command run through its shard's combiner,
	// measured when it finished (Ctx.RunLocked): the combiner goes on to run
	// other clients' commands, which are not this one's time. Zero means
	// call measures the duration itself when the command returns.
	ranFor time.Duration
	// follow holds the pipelined repeats of this command that run with it
	// under one lock acquisition (batch.go).
	follow [][][]byte
	// prepared is the search VADD ... CAS made before taking its lock.
	prepared *vectorset.Insertion
	// gpuPrepared is the answer the distcache-gpu helper gave a VSIM before
	// it took its lock (prepareVSim); nil when the search runs on the CPU.
	gpuPrepared *gpuPrepared
	// script is the cached script an EVAL-family call found before taking
	// its locks (scriptOnKeys), so the handler does not look it up again;
	// nil when it was not looked up or not cached.
	script *cachedScript

	// Storage for values every command needs, kept inside the context so a
	// command costs one allocation for all of them: the database handle DB
	// points to, the execution unit of a top-level command with room for
	// its propagated form, the first command a handler propagates in place
	// of itself (Rewrite), and the names of up to two keys.
	db      storage.DB
	ownUnit executionUnit
	unitBuf [1]propagatedCommand
	propBuf [1][][]byte
	keyBuf  [2]string
}

// NowMs returns the command's frozen data-path time in Unix milliseconds. It
// comes from the server's injectable clock (Server.SetClock) and is fixed for
// the duration of the call, as Redis does for a command or script.
func (c *Ctx) NowMs() int64 { return c.DB.Now }

// NowTime returns NowMs as a time.Time.
func (c *Ctx) NowTime() time.Time { return time.UnixMilli(c.DB.Now) }

// executionUnit groups propagation for one atomic execution (command, EXEC,
// script) so it is written to AOF/replicas as a single block.
type executionUnit struct {
	db       int
	commands []propagatedCommand
	writes   int
	// writeLocked is set by EXEC when it took write locks, so the queued
	// commands' contexts know they may mutate (see Ctx.writeLocked).
	writeLocked bool
	// scriptWriteLocked is set by runScript when the running script may
	// write and holds write locks (CF.COMPACT, which is not a write command,
	// needs both).
	scriptWriteLocked bool
	// allLocks is set by EXEC when it locked every shard, so the queued
	// commands' contexts may walk the whole keyspace.
	allLocks bool
	// scriptShards, set for a script that runs on its declared keys only
	// (runScriptOnKeys), are the shards it holds, sorted. The commands it
	// runs then have neither allLocks nor anything outside these shards.
	scriptShards []int
}

// propagatedCommand is one command queued in an executionUnit together with
// the database it must be replayed in.
type propagatedCommand struct {
	db   int
	args [][]byte
}

// Arg returns argument i as a string. For a key argument it returns the
// string that keysInto already built.
func (c *Ctx) Arg(i int) string {
	if c.keyStep != 0 {
		if d := i - c.keyFirst; d >= 0 && d%c.keyStep == 0 {
			if j := d / c.keyStep; j < len(c.keys) {
				return c.keys[j]
			}
		}
	}
	return string(c.Args[i])
}

// setKeys replaces the keys this command is treated as touching (a blocking
// multi-key command narrows them to the key it served).
func (c *Ctx) setKeys(keys ...string) {
	c.keys = keys
	c.keyStep = 0
}

// NArgs returns the number of arguments including the command name.
func (c *Ctx) NArgs() int { return len(c.Args) }

// Is reports a case-insensitive argument match.
func (c *Ctx) Is(i int, s string) bool { return strings.EqualFold(string(c.Args[i]), s) }

// Dirty marks the command as having modified the dataset n times.
func (c *Ctx) Dirty(n int64) { c.dirty += n }

// Rewrite replaces what is propagated for this command; called again, it
// adds another command to propagate. The first one is kept in the context, so
// a handler that rewrites itself once (XADD's ID, SET's relative expiry)
// does not allocate for the list. runHandler copies each command out before
// the context is cleared or reused.
func (c *Ctx) Rewrite(args ...[]byte) {
	if c.prop == nil {
		c.prop = c.propBuf[:0]
	}
	c.prop = append(c.prop, args)
	c.propSet = true
}

// RewriteStrings is Rewrite with string args.
func (c *Ctx) RewriteStrings(args ...string) {
	b := make([][]byte, len(args))
	for i, a := range args {
		b[i] = []byte(a)
	}
	c.Rewrite(b...)
}

// NoPropagate suppresses propagation of this command.
func (c *Ctx) NoPropagate() { c.propSet = true }

// Error replies.
const (
	errWrongType   = "WRONGTYPE Operation against a key holding the wrong kind of value"
	errNotInt      = "ERR value is not an integer or out of range"
	errNotFloat    = "ERR value is not a valid float"
	errSyntax      = "ERR syntax error"
	errNoSuchKey   = "ERR no such key"
	errOutOfRange  = "ERR index out of range"
	errOverflow    = "ERR increment or decrement would overflow"
	errNaN         = "ERR resulting score is not a number (NaN)"
	errMinMaxFloat = "ERR min or max is not a float"
	errLexRange    = "ERR min or max not valid string range item"
	errTimeout     = "ERR timeout is not a float or out of range"
	errNegTimeout  = "ERR timeout is negative"
	errDBIndex     = "ERR DB index is out of range"
	errBitOffset   = "ERR bit offset is not an integer or out of range"
	errBitValue    = "ERR bit is not an integer or out of range"
	errNoAuth      = "NOAUTH Authentication required."
	errOOM         = "OOM command not allowed when used memory > 'maxmemory'."
	errReadonly    = "READONLY You can't write against a read only replica."
	errCountNeg    = "ERR value is out of range, must be positive"
)

// Err writes an error reply.
func (c *Ctx) Err(msg string) {
	c.errored = true
	c.W.WriteError(msg)
}

// WrongType writes the WRONGTYPE error.
func (c *Ctx) WrongType() { c.Err(errWrongType) }

// SyntaxErr writes a syntax error.
func (c *Ctx) SyntaxErr() { c.Err(errSyntax) }

// WrongArgs replies with the wrong number of arguments error.
func (c *Ctx) WrongArgs() {
	c.Err("ERR wrong number of arguments for '" + strings.ToLower(c.Cmd.Name) + "' command")
}

// Int parses argument i as a 64-bit integer, replying with an error on
// failure.
func (c *Ctx) Int(i int) (int64, bool) {
	n, ok := parseInt(c.Args[i])
	if !ok {
		c.Err(errNotInt)
	}
	return n, ok
}

// IntRange parses an integer within [min, max].
func (c *Ctx) IntRange(i int, min, max int64, msg string) (int64, bool) {
	n, ok := parseInt(c.Args[i])
	if !ok {
		c.Err(errNotInt)
		return 0, false
	}
	if n < min || n > max {
		if msg == "" {
			msg = errNotInt
		}
		c.Err(msg)
		return 0, false
	}
	return n, true
}

// Float parses argument i as a float.
func (c *Ctx) Float(i int) (float64, bool) {
	f, ok := parseFloat(c.Args[i])
	if !ok {
		c.Err(errNotFloat)
	}
	return f, ok
}

// parseInt parses a strict base-10 int64 like Redis' string2ll.
func parseInt(b []byte) (int64, bool) {
	if len(b) == 0 || len(b) > 20 {
		return 0, false
	}
	if len(b) == 1 && b[0] == '0' {
		return 0, true
	}
	neg := b[0] == '-'
	i := 0
	if neg {
		i = 1
		if len(b) == 1 {
			return 0, false
		}
	}
	if b[i] < '1' || b[i] > '9' {
		return 0, false
	}
	var n uint64
	for ; i < len(b); i++ {
		d := b[i]
		if d < '0' || d > '9' {
			return 0, false
		}
		if n > (math.MaxUint64-uint64(d-'0'))/10 {
			return 0, false
		}
		n = n*10 + uint64(d-'0')
	}
	if neg {
		if n > 1<<63 {
			return 0, false
		}
		return -int64(n), true
	}
	if n > math.MaxInt64 {
		return 0, false
	}
	return int64(n), true
}

// parseFloat parses a float like Redis' string2ld (rejecting NaN, spaces).
func parseFloat(b []byte) (float64, bool) {
	if f, ok := parseDecimalFloat(b); ok {
		return f, true
	}
	if len(b) == 0 || len(b) > 5000 {
		return 0, false
	}
	if b[0] == ' ' || b[len(b)-1] == ' ' || bytes.ContainsAny(b, "\t\n\r\x00") {
		return 0, false
	}
	s := string(b)
	switch strings.ToLower(s) {
	case "inf", "+inf", "infinity", "+infinity":
		return math.Inf(1), true
	case "-inf", "-infinity":
		return math.Inf(-1), true
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		// Accept values that overflow? Redis rejects ERANGE.
		return 0, false
	}
	if math.IsNaN(f) {
		return 0, false
	}
	// Reject hex floats and underscores that Go accepts but C strtold does not.
	if strings.ContainsAny(s, "_xXpP") {
		return 0, false
	}
	return f, true
}

// parseDecimalFloat is parseFloat's fast path for the most common score, a
// plain integer such as "42" or "-7": up to 15 digits, which a float64 holds
// exactly, so the result is the one strtod gives. It reports false for
// anything else, including "-0", whose sign the slow path keeps.
func parseDecimalFloat(b []byte) (float64, bool) {
	digits := b
	if len(b) > 0 && b[0] == '-' {
		digits = b[1:]
	}
	if len(digits) == 0 || len(digits) > 15 {
		return 0, false
	}
	var v int64
	for _, ch := range digits {
		if ch < '0' || ch > '9' {
			return 0, false
		}
		v = v*10 + int64(ch-'0')
	}
	if len(digits) < len(b) {
		if v == 0 {
			return 0, false
		}
		v = -v
	}
	return float64(v), true
}

func formatInt(n int64) []byte { return strconv.AppendInt(nil, n, 10) }

// lookupNoTouch is Lookup without the access-time and LFU update, for a
// write that replaces the entry's access data anyway (a plain SET, see
// cmdSet). Expiry is handled exactly as by Lookup. It is only for write
// commands, so it counts no keyspace hit or miss.
func (c *Ctx) lookupNoTouch(key string) *storage.Entry {
	noTouch := c.DB.NoTouch
	c.DB.NoTouch = true
	e := c.DB.Lookup(key)
	c.DB.NoTouch = noTouch
	return e
}

// Lookup returns the live entry for key using the context DB.
func (c *Ctx) Lookup(key string) *storage.Entry {
	e := c.DB.Lookup(key)
	if c.Cmd.Has(FlagReadonly) && !c.inScript {
		if e == nil {
			c.server.hot.of(c.client).misses.Add(1)
		} else {
			c.server.hot.of(c.client).hits.Add(1)
		}
	}
	return e
}

// countLookups adds to the keyspace hit and miss counters what a read-only
// command that looked keys up through DB.Lookup found, as Lookup does one key
// at a time: once per command, since every connection adds to them.
func (c *Ctx) countLookups(hits, misses int64) {
	if !c.Cmd.Has(FlagReadonly) || c.inScript {
		return
	}
	if hits > 0 {
		c.server.hot.of(c.client).hits.Add(hits)
	}
	if misses > 0 {
		c.server.hot.of(c.client).misses.Add(misses)
	}
}
