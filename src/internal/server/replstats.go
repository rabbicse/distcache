// Command statistics of the replica's master-link clients, gathered per
// client and added to the shared counters once per applied run of commands.

package server

import "time"

// applyStats gathers the statistics that call and runHandler count for every
// command of a master-link client (the replica's applier and each of its
// parallel-apply workers): per-command calls, run time and failures, and the
// server's processed-command, write and changes-since-save totals. The
// shared counters are atomics that every applying goroutine would otherwise
// write for every command; with several workers they are the cache lines
// all of them contend for. flush adds the gathered values to them, so the
// totals are exactly what per-command counting gives; they only become
// visible once per run (at most one batch, replReadBufSize bytes of stream)
// instead of per command. Error replies are still counted at once.
//
// Only the goroutine that runs the client's commands touches it.
type applyStats struct {
	// cmds holds one entry per distinct command since the last flush; a
	// replication stream rarely has more than a few in one batch.
	cmds []applyCmdStats
	// last is the index in cmds of the entry used last, checked first.
	last int
	// commands, writes and dirty are the totals for s.stats.commands,
	// totalWritesProc and dirtySinceSave.
	commands, writes, dirty int64
}

// applyCmdStats is the gathered statistics of one command.
type applyCmdStats struct {
	cmd                  *Command
	calls, nanos, failed int64
}

// count records one call of cmd that ran for dur, and failed when errored.
func (a *applyStats) count(cmd *Command, dur time.Duration, errored bool) {
	a.commands++
	i := a.last
	if i >= len(a.cmds) || a.cmds[i].cmd != cmd {
		i = 0
		for i < len(a.cmds) && a.cmds[i].cmd != cmd {
			i++
		}
		if i == len(a.cmds) {
			a.cmds = append(a.cmds, applyCmdStats{cmd: cmd})
		}
		a.last = i
	}
	e := &a.cmds[i]
	e.calls++
	e.nanos += int64(dur)
	if errored {
		e.failed++
	}
}

// flush adds everything gathered since the last flush to the shared
// counters of s and starts over.
func (a *applyStats) flush(s *Server) {
	for i := range a.cmds {
		e := &a.cmds[i]
		e.cmd.Calls.Add(e.calls)
		e.cmd.Nanos.Add(e.nanos)
		if e.failed > 0 {
			e.cmd.Failed.Add(e.failed)
		}
	}
	// Few distinct commands: keep the capacity, drop the references.
	clear(a.cmds)
	a.cmds = a.cmds[:0]
	a.last = 0
	if a.commands != 0 {
		s.hot.of(nil).commands.Add(a.commands)
	}
	if a.writes != 0 {
		s.stats.totalWritesProc.Add(a.writes)
	}
	if a.dirty != 0 {
		s.stats.dirtySinceSave.Add(a.dirty)
	}
	a.commands, a.writes, a.dirty = 0, 0, 0
}
