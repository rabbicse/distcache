// Read-only statistics API consumed by the web console dashboard. It reads
// the same atomics INFO reports so the two never disagree.
package server

import (
	"runtime"
	"time"

	"github.com/rabbicse/distcache/src/internal/storage"
)

// ShardStat is one shard's statistics in a StatsSnapshot.
type ShardStat struct {
	Keys int64 // keys across every database in the shard
	// Ops counts top-level keyed commands that locked the shard. Commands that
	// lock every shard (FLUSHALL, EVAL, MULTI/EXEC...), commands queued in a
	// transaction or run from a script, and keyspace walks such as KEYS/SCAN
	// are not counted per shard; they still count in StatsSnapshot.Commands.
	Ops      int64
	LockWait time.Duration // total time spent blocked acquiring the shard lock
}

// CmdStat is one command's totals in a StatsSnapshot, as INFO commandstats
// reports them.
type CmdStat struct {
	Name         string
	Calls, Nanos int64
	Write        bool // the command may modify the dataset
}

// StatsSnapshot is a point-in-time view of server statistics. Every field is
// read from a counter or flag the server already maintains (the same ones
// INFO reports); building a snapshot adds no work to the command path.
type StatsSnapshot struct {
	Time       time.Time
	OpsPerSec  int64
	Commands   int64
	Clients    int64
	UsedMemory int64
	MaxMemory  int64
	Hits       int64
	Misses     int64
	Evicted    int64
	Expired    int64
	NetIn      int64
	NetOut     int64
	Role       string        // "master" | "replica"
	Uptime     time.Duration // since the server started
	Shards     []ShardStat

	// Writes counts write commands processed (INFO total_writes_processed);
	// Commands minus Writes is reads and everything else.
	Writes int64
	// CmdCalls and CmdNanos total the calls and run time of every top-level
	// command (INFO commandstats); their deltas give the mean latency.
	CmdCalls, CmdNanos int64
	// CPUUser and CPUSys are the process CPU times in seconds (INFO
	// used_cpu_user and used_cpu_sys); zero where the OS does not report them.
	CPUUser, CPUSys float64
	// Cores is GOMAXPROCS, the cores commands can run on at once.
	Cores int
	// Blocked counts clients waiting in a blocking command.
	Blocked int64

	// Persistence, as INFO persistence reports it.
	AOFEnabled       bool  // appendonly is on
	AOFRewriting     bool  // an AOF rewrite is running
	BgsaveRunning    bool  // a BGSAVE is running
	LastBgsaveOK     bool  // the last background save succeeded
	LastSave         int64 // Unix time of the last successful save
	ChangesSinceSave int64 // writes since the last save

	// Replication. Replicas is the number of connected replicas; the
	// MasterLink fields are meaningful only when Role is "replica".
	Replicas     int
	MasterLinkUp bool
	MasterLastIO int64 // Unix time of the last I/O on the master link

	// Cmds lists every command called at least once since start (or since
	// CONFIG RESETSTAT), in no particular order.
	Cmds []CmdStat
}

// Stats returns a snapshot of server statistics. Shards are read one at a
// time, so per-shard values are not mutually consistent, but no global lock
// is taken. It is meant for a periodic sampler: it walks the client list and
// the command table, so it costs O(clients + commands).
func (s *Server) Stats() StatsSnapshot {
	role := "master"
	if s.replication.isReplica() {
		role = "replica"
	}
	counters := s.keyspace.ShardStats(make([]storage.ShardCounters, 0, s.keyspace.NumShards()))
	shards := make([]ShardStat, len(counters))
	for i, sc := range counters {
		shards[i] = ShardStat{Keys: sc.Keys, Ops: sc.Ops, LockWait: time.Duration(sc.LockWaitNanos)}
	}
	var calls, nanos int64
	var cmds []CmdStat
	for _, cmd := range s.commands {
		c, n := cmd.Calls.Load(), cmd.Nanos.Load()
		calls += c
		nanos += n
		if c > 0 {
			cmds = append(cmds, CmdStat{Name: cmd.Name, Calls: c, Nanos: n, Write: cmd.Has(FlagWrite)})
		}
	}
	user, sys := cpuTimes()
	return StatsSnapshot{
		Time:             s.Now(),
		OpsPerSec:        s.stats.instantaneousOps.Load(),
		Commands:         s.stats.commands.Load(),
		Clients:          int64(s.clientCount()),
		UsedMemory:       s.usedMemory(),
		MaxMemory:        s.cfg.MaxMemory.Load(),
		Hits:             s.stats.keyspaceHits.Load(),
		Misses:           s.stats.keyspaceMisses.Load(),
		Evicted:          s.stats.evictedKeys.Load(),
		Expired:          s.stats.expiredKeys.Load(),
		NetIn:            s.stats.netInput.Load(),
		NetOut:           s.stats.netOutput.Load(),
		Role:             role,
		Uptime:           time.Since(s.startTime),
		Shards:           shards,
		Writes:           s.stats.totalWritesProc.Load(),
		CmdCalls:         calls,
		CmdNanos:         nanos,
		CPUUser:          user,
		CPUSys:           sys,
		Cores:            runtime.GOMAXPROCS(0),
		Blocked:          s.blockedClients(),
		AOFEnabled:       s.cfg.AppendOnly.Load(),
		AOFRewriting:     s.aofRewriting.Load(),
		BgsaveRunning:    s.bgsave.Load(),
		LastBgsaveOK:     s.stats.lastBgsaveOK.Load(),
		LastSave:         s.stats.lastSaveTime.Load(),
		ChangesSinceSave: s.stats.dirtySinceSave.Load(),
		Replicas:         int(s.propagator.nreplicas.Load()),
		MasterLinkUp:     s.replication.linkUp.Load(),
		MasterLastIO:     s.replication.lastIO.Load(),
		Cmds:             cmds,
	}
}

// blockedClients counts clients waiting in a blocking command (INFO
// blocked_clients), without sorting the client list as INFO does.
func (s *Server) blockedClients() int64 {
	s.clientsMu.RLock()
	defer s.clientsMu.RUnlock()
	var n int64
	for _, c := range s.clients {
		if c.blockedNow.Load() {
			n++
		}
	}
	return n
}
