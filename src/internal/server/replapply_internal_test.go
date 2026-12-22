// Internal tests of the replica's apply fast path: the reader's
// classification of master-stream commands (classifyReplCmd) matches the
// name checks the applier made before, and applyMaster leaves a server in
// exactly the state processCommand does for the same master-link commands:
// the same reply bytes per command, the same dataset, the same selected
// database and the same command statistics, also for unknown commands, wrong
// arities, transactions and CLIENT REPLY, which take the general path. The
// fast client there also gathers its statistics in applyStats, and
// TestApplyStats_CountsMatchAfterFlush checks that a flush adds exactly what
// was gathered.

package server

import (
	"net"
	"runtime"
	"strconv"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
)

// TestClassifyReplCmd checks the kind the reader gives each command name.
func TestClassifyReplCmd(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want replKind
	}{
		{[]string{"PING"}, replSkip},
		{[]string{"ping"}, replSkip},
		{[]string{"REPLCONF", "GETACK", "*"}, replSkip},
		{[]string{"replconf", "ack", "1"}, replSkip},
		{[]string{"SELECT", "3"}, replSelect},
		{[]string{"select", "0"}, replSelect},
		{[]string{"SELECT"}, replRun},           // wrong arity: run, which answers the error
		{[]string{"SELECT", "1", "2"}, replRun}, // likewise
		{[]string{"REPLICAOF", "NO", "ONE"}, replReplicaOf},
		{[]string{"slaveof", "h", "1"}, replReplicaOf},
		{[]string{"SET", "k", "v"}, replRun},
		{[]string{"PINGX"}, replRun},
		{[]string{"nosuch"}, replRun},
	} {
		args := make([][]byte, len(tc.args))
		for i, a := range tc.args {
			args[i] = []byte(a)
		}
		if got := classifyReplCmd(args); got != tc.want {
			t.Errorf("%v: kind %d, want %d", tc.args, got, tc.want)
		}
	}
}

// masterStreamScript is a stream as a master sends it, with the error cases
// a fast path must hand to processCommand mixed in.
func masterStreamScript() [][]string {
	future := strconv.FormatInt(time.Now().Add(time.Hour).UnixMilli(), 10)
	return [][]string{
		{"SET", "a", "1"},
		{"SET", "b", "2", "PXAT", future},
		{"INCR", "c"},
		{"MULTI"},
		{"INCR", "c"},
		{"SET", "d", "x"},
		{"EXEC"},
		{"SELECT", "3"},
		{"SET", "e", "3"},
		{"HSET", "h", "f", "v"},
		{"SELECT", "0"},
		{"RPUSH", "l", "a", "b", "c"},
		{"DEL", "a"},
		{"PEXPIREAT", "d", future},
		{"nosuchcommand", "x"},
		{"GET"},
		{"SET", "k"},
		{"MULTI"},
		{"nosuchcommand"},
		{"SET", "m", "1"},
		{"EXEC"},
		{"XADD", "s", "1-1", "f", "v"},
		{"ZADD", "z", "1", "m"},
		{"CLIENT", "REPLY", "OFF"},
		{"SET", "r", "1"},
		{"CLIENT", "REPLY", "ON"},
		{"SWAPDB", "0", "3"},
		{"SET", "after-swap", "1"},
		{"SELECT", "3"},
		{"MSET", "p", "1", "q", "2"},
	}
}

// applyScript runs script on a fresh server through one master client, with
// fast choosing applyMaster or processCommand, and returns the server, the
// client and each command's reply bytes. The fast client gathers its
// statistics (applyStats) and flushes them once at the end, as the link does
// per batch, and runs on a server in replica mode (replica-read-only yes),
// where single-shard writes bypass the combiner; the other counts every
// command at once and runs on a master, through the combiner, as before.
func applyScript(t *testing.T, script [][]string, fast bool) (*Server, *Client, []string) {
	t.Helper()
	s := New(config.Default(), nil)
	c1, c2 := net.Pipe()
	t.Cleanup(func() {
		_ = c1.Close()
		_ = c2.Close()
	})
	mc := s.replication.newMasterClient(c1)
	if fast {
		// A read-only replica, so single-shard writes also take the direct
		// shard lock instead of the combiner (runShardLocked).
		s.replication.replicaMode.Store(true)
	} else {
		mc.applyStats = nil
	}
	defer func() {
		if mc.applyStats != nil {
			mc.applyStats.flush(s)
		}
	}()
	replies := make([]string, len(script))
	for i, cmd := range script {
		args := make([][]byte, len(cmd))
		for j, a := range cmd {
			args[j] = []byte(a)
		}
		if fast {
			s.applyMaster(mc, s.lookupCommand(args[0]), args)
		} else {
			s.processCommand(mc, args)
		}
		replies[i] = string(mc.writer.Bytes())
		mc.writer.Reset()
	}
	return s, mc, replies
}

// TestApplyMaster_MatchesProcessCommand checks that applyMaster and
// processCommand leave the same replies, dataset, database and statistics.
func TestApplyMaster_MatchesProcessCommand(t *testing.T) {
	script := masterStreamScript()
	slow, slowMC, slowReplies := applyScript(t, script, false)
	fast, fastMC, fastReplies := applyScript(t, script, true)
	for i := range script {
		if fastReplies[i] != slowReplies[i] {
			t.Errorf("%v: reply %q, processCommand %q", script[i], fastReplies[i], slowReplies[i])
		}
	}
	dSlow, err := slow.digest()
	if err != nil {
		t.Fatal(err)
	}
	dFast, err := fast.digest()
	if err != nil {
		t.Fatal(err)
	}
	if dFast != dSlow {
		t.Errorf("dataset digest %s, processCommand %s", dFast, dSlow)
	}
	if fastMC.db != slowMC.db {
		t.Errorf("selected db %d, processCommand %d", fastMC.db, slowMC.db)
	}
	if f, s := fast.hot.commands(), slow.hot.commands(); f != s {
		t.Errorf("commands processed %d, processCommand %d", f, s)
	}
	if f, s := fast.stats.errorReplies.Load(), slow.stats.errorReplies.Load(); f != s {
		t.Errorf("error replies %d, processCommand %d", f, s)
	}
	if f, s := fast.stats.totalWritesProc.Load(), slow.stats.totalWritesProc.Load(); f != s {
		t.Errorf("writes processed %d, processCommand %d", f, s)
	}
	if f, s := fast.stats.dirtySinceSave.Load(), slow.stats.dirtySinceSave.Load(); f != s {
		t.Errorf("changes since save %d, processCommand %d", f, s)
	}
	if slow.hot.commands() == 0 || slow.stats.dirtySinceSave.Load() == 0 {
		t.Fatal("the script counted nothing")
	}
	for name, sc := range slow.commands {
		fc := fast.commands[name]
		// processCommand counts calls in the client's stripe, the apply path
		// on the command itself: compare the sums.
		fCalls, fNanos := fast.hot.callsOf(fc)
		sCalls, sNanos := slow.hot.callsOf(sc)
		if fCalls != sCalls || fc.Failed.Load() != sc.Failed.Load() || fc.Rejected.Load() != sc.Rejected.Load() {
			t.Errorf("%s: calls/failed/rejected %d/%d/%d, processCommand %d/%d/%d", name,
				fCalls, fc.Failed.Load(), fc.Rejected.Load(), sCalls, sc.Failed.Load(), sc.Rejected.Load())
		}
		// Windows' clock moves once per timer tick, so a fast command can
		// measure 0 ns on one path and not on the other.
		if runtime.GOOS != "windows" && (fNanos == 0) != (sNanos == 0) {
			t.Errorf("%s: run time %d ns, processCommand %d ns", name, fNanos, sNanos)
		}
	}
}

// TestApplyStats_CountsMatchAfterFlush checks that applyStats keeps nothing
// back once flushed and counts every distinct command, also when they
// alternate, and that a flush with nothing gathered adds nothing.
func TestApplyStats_CountsMatchAfterFlush(t *testing.T) {
	s := New(config.Default(), nil)
	set, get, incr := s.lookupCommand([]byte("set")), s.lookupCommand([]byte("get")), s.lookupCommand([]byte("incr"))
	var a applyStats
	for i := range 10 {
		a.count(set, time.Microsecond, false)
		a.count(get, 2*time.Microsecond, i%2 == 0)
		if i%3 == 0 {
			a.count(incr, time.Microsecond, false)
		}
	}
	a.writes, a.dirty = 7, 9
	if set.Calls.Load() != 0 {
		t.Fatal("counted before the flush")
	}
	a.flush(s)
	a.flush(s)
	for _, tc := range []struct {
		cmd                  *Command
		calls, nanos, failed int64
	}{
		{set, 10, 10_000, 0},
		{get, 10, 20_000, 5},
		{incr, 4, 4_000, 0},
	} {
		if c, n, f := tc.cmd.Calls.Load(), tc.cmd.Nanos.Load(), tc.cmd.Failed.Load(); c != tc.calls || n != tc.nanos || f != tc.failed {
			t.Errorf("%s: calls/nanos/failed %d/%d/%d, want %d/%d/%d", tc.cmd.Name, c, n, f, tc.calls, tc.nanos, tc.failed)
		}
	}
	if got := s.hot.commands(); got != 24 {
		t.Errorf("commands %d, want 24", got)
	}
	if w, d := s.stats.totalWritesProc.Load(), s.stats.dirtySinceSave.Load(); w != 7 || d != 9 {
		t.Errorf("writes %d, dirty %d, want 7 and 9", w, d)
	}
	if len(a.cmds) != 0 || a.commands != 0 {
		t.Errorf("flush kept %d entries, %d commands", len(a.cmds), a.commands)
	}
}

// TestRunShardLocked_ReleasesOnPanic checks that runShardLocked releases
// the shard's write lock when the command panics outside its handler (here
// a context without a command), as Combine does, so a failed master-link
// command cannot leave a shard locked.
func TestRunShardLocked_ReleasesOnPanic(t *testing.T) {
	s := New(config.Default(), nil)
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("runShardLocked did not panic")
			}
		}()
		s.runShardLocked(&Ctx{server: s}, 3)
	}()
	locked := make(chan struct{})
	go func() {
		s.keyspace.LockShard(3, true)
		s.keyspace.UnlockShard(3, true)
		close(locked)
	}()
	select {
	case <-locked:
	case <-time.After(5 * time.Second):
		t.Fatal("shard 3 is still locked after the panic")
	}
}

// BenchmarkApplyMasterSet measures one master-link SET: through
// processCommand (Process), through applyMaster on a master node, which
// still combines (Fast), and through applyMaster on a read-only replica,
// which takes the shard lock directly (FastReplica).
func BenchmarkApplyMasterSet(b *testing.B) {
	for _, mode := range []string{"Process", "Fast", "FastReplica"} {
		fast := mode != "Process"
		b.Run(mode, func(b *testing.B) {
			s := New(config.Default(), nil)
			s.replication.replicaMode.Store(mode == "FastReplica")
			c1, c2 := net.Pipe()
			defer func() { _ = c1.Close() }()
			defer func() { _ = c2.Close() }()
			mc := s.replication.newMasterClient(c1)
			cmd := s.lookupCommand([]byte("SET"))
			const keys = 1 << 16
			argv := make([][][]byte, keys)
			for i := range argv {
				argv[i] = [][]byte{[]byte("SET"), []byte("k" + strconv.Itoa(i)), []byte("v")}
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				args := argv[i&(keys-1)]
				if fast {
					s.applyMaster(mc, cmd, args)
				} else {
					s.processCommand(mc, args)
				}
				mc.writer.Reset()
			}
		})
	}
}
