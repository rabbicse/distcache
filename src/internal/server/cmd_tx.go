// Transaction commands: MULTI, EXEC, DISCARD, WATCH, UNWATCH.

package server

import "github.com/rabbicse/distcache/src/internal/acl"

// execDenialReason is the reason EXEC gives for a queued command the user
// may no longer run.
func execDenialReason(r acl.Result) string {
	switch r {
	case acl.DeniedCmd:
		return "no permission to execute the command or subcommand"
	case acl.DeniedKey:
		return "no permission to touch the specified keys"
	case acl.DeniedChannel:
		return "no permission to access one of the channels used as arguments"
	}
	return "no permission"
}

type queuedCmd struct {
	cmd  *Command
	args [][]byte
}

type multiState struct {
	cmds  []queuedCmd
	dirty bool
}

func cmdMulti(c *Ctx) {
	cl := c.client
	if cl.multi != nil {
		c.Err("ERR MULTI calls can not be nested")
		return
	}
	cl.multi = &multiState{}
	cl.multiLen.Store(0)
	c.W.WriteOK()
}

func cmdDiscard(c *Ctx) {
	cl := c.client
	if cl.multi == nil {
		c.Err("ERR DISCARD without MULTI")
		return
	}
	cl.multi = nil
	cl.multiLen.Store(-1)
	c.server.watches.unwatchAll(cl)
	c.W.WriteOK()
}

func cmdWatch(c *Ctx) {
	cl := c.client
	if cl.multi != nil {
		c.Err("ERR WATCH inside MULTI is not allowed")
		return
	}
	for _, k := range c.Args[1:] {
		c.server.watches.watch(cl, cl.db, string(k))
	}
	c.W.WriteOK()
}

func cmdUnwatch(c *Ctx) {
	c.server.watches.unwatchAll(c.client)
	c.W.WriteOK()
}

// cmdExec runs the queued commands atomically: it locks the union of all
// shards touched by the queued commands and the WATCHed keys, re-checks the
// optimistic locks under those shard locks, then executes everything.
func cmdExec(c *Ctx) {
	s := c.server
	cl := c.client
	if cl.multi == nil {
		c.Err("ERR EXEC without MULTI")
		return
	}
	m := cl.multi
	cl.multi = nil
	cl.multiLen.Store(-1)
	defer s.watches.unwatchAll(cl)
	if m.dirty {
		c.Err("EXECABORT Transaction discarded because of previous errors.")
		return
	}
	if cl.casDirty.Load() {
		c.W.WriteNullArray()
		return
	}
	var keys []string
	lockAll := false
	write := false
	for _, q := range m.cmds {
		ks, all := keysOf(q.cmd, q.args)
		if all || q.cmd.Has(FlagGlobal) {
			lockAll = true
		}
		if q.cmd.Has(FlagWrite) || q.cmd.Has(FlagExclusive) {
			write = true
		}
		keys = append(keys, ks...)
	}
	for _, wk := range cl.watched {
		keys = append(keys, wk.key)
	}
	barrier := lockAll && write
	if barrier {
		s.keyspace.HoldSnapshots()
		defer s.keyspace.ReleaseSnapshots()
	}
	var idx []int
	if lockAll {
		s.keyspace.LockAll(write)
		defer s.keyspace.UnlockAll(write)
	} else if len(keys) > 0 {
		idx = s.keyspace.ShardSet(keys, nil)
		s.keyspace.Lock(idx, write)
		defer s.keyspace.Unlock(idx, write)
	}
	if cl.casDirty.Load() {
		c.W.WriteNullArray()
		return
	}
	unit := &executionUnit{db: -1, writeLocked: write, allLocks: lockAll}
	c.W.WriteArrayLen(len(m.cmds))
	for _, q := range m.cmds {
		// Permissions are checked again: ACL rules may have changed since
		// the command was queued.
		if r, idx, ac := aclCheck(cl.perms.Load(), q.cmd, q.args); r != acl.OK {
			s.aclLogDenial(cl, r, acl.CtxMulti, ac, q.args, idx, cl.userName())
			c.W.WriteError("NOPERM ACLs rules changed between the moment the transaction was accumulated and the " +
				"EXEC call. This command is no longer allowed for the following reason: " + execDenialReason(r))
			continue
		}
		if q.cmd.Has(FlagWrite) && s.replication.isReplica() && s.cfg.ReplicaReadOnly.Load() && !cl.isMaster {
			c.W.WriteError(errReadonly)
			continue
		}
		s.feedMonitors(cl, q.args)
		s.call(cl, q.cmd, q.args, c.W, unit, true, false)
	}
	if len(unit.commands) > 0 {
		cl.noteAckTarget(s.propagator.propagate(unit.commands, true))
	}
}
