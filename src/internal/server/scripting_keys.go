// Scripts on their declared keys: an EVAL or EVALSHA whose script can only
// name keys from KEYS runs holding the locks of those keys' shards, like a
// multi-key command, instead of every shard lock and the snapshot barrier.

package server

import (
	"slices"

	"github.com/rabbicse/distcache/src/internal/lua"
)

// A script that may write takes the snapshot barrier and every shard lock
// (scripting_gate.go), so scripts run one at a time even when they touch
// unrelated keys. Redis lets a script touch keys it did not declare, so that
// is the only safe default. But most scripts name every key through KEYS,
// and for those the declared keys' shards are all a run needs:
//
//   - lua.KeysOnly proves, from the script's syntax, that every key the
//     script can pass to redis.call or redis.pcall is an element of KEYS,
//     and that it calls only commands whose keys a fixed key range gives
//     (scriptKeySpec): no KEYS, SCAN, FLUSHALL, SORT BY, EVAL..., nothing
//     that reads keyspace-wide state. The result is cached with the script.
//   - The run locks the declared keys' shards in ascending order before its
//     first statement and releases them after its effects are propagated,
//     the two-phase locking a multi-key command or EXEC uses. Any command
//     touching one of those keys waits for the whole script, and commands on
//     other shards cannot see or change anything the script reads or writes,
//     so the script is as atomic as under every lock: there is a serial order
//     of all commands and scripts that gives the same replies and data.
//   - Its commands therefore run exactly as inside EXEC: keysLocked, no
//     allLocks, write locks when the script may write. A write command keeps
//     calling DB.Preserve for its keys, which is what BGSAVE's copy-on-write
//     needs; the barrier only exists for commands that touch keys they do not
//     declare, which such a script cannot run. A snapshot that starts takes
//     every shard lock, so it falls before or after the whole script.
//   - As a defence, redisCall checks every command against the held shards
//     (withinShards) before running it and refuses one outside them with an
//     error instead of touching an unlocked shard. It is unreachable while
//     KeysOnly is right.
//
// Everything else is unchanged: propagation of effects as one unit, WATCH,
// keyspace events, client tracking, BUSY and SCRIPT KILL, ACL checks, the
// cluster slot rules. Scripts without declared keys, debugged scripts,
// scripts run by the master link or inside MULTI, FCALL, and scripts not yet
// in the cache keep the gate and every lock.

// Values of Command.evalScript.
const (
	evalByBody uint8 = iota + 1 // EVAL, EVAL_RO: the script is argument 1
	evalBySha                   // EVALSHA, EVALSHA_RO: its SHA-1 is argument 1
)

// errScriptUndeclared is redisCall's reply to a command outside the shards a
// script on its declared keys holds. lua.KeysOnly makes it unreachable.
const errScriptUndeclared = "ERR Script attempted to access a key outside the keys it declared"

// scriptOnKeys reports whether the EVAL-family command in ctx may run on the
// shards of its declared keys only: a cached script that lua.KeysOnly
// accepted, declaring at least one key, from an ordinary client that is not
// debugging scripts. It records the cached script it found in ctx, so the
// handler does not look it up again. It runs before any lock is taken.
func (s *Server) scriptOnKeys(ctx *Ctx, keys []string) bool {
	c := ctx.client
	if c == nil || c.isMaster || c.luaDebug != ldbOff || len(keys) == 0 || len(ctx.Args) < 2 {
		return false
	}
	sc := s.scripts.cached(ctx.Args[1], ctx.Cmd.evalScript == evalBySha)
	ctx.script = sc
	return sc != nil && sc.keysOnly
}

// runScriptOnKeys runs the script command in ctx holding the locks (write
// locks when write is set) of the shards of keys, its declared keys, and
// propagates its effects before releasing them.
func (s *Server) runScriptOnKeys(ctx *Ctx, keys []string, write bool) {
	idx := s.keyspace.ShardSet(keys, nil)
	ctx.ownUnit.scriptShards = idx
	ctx.keysLocked = true
	s.keyspace.Lock(idx, write)
	s.keyspace.CountOps(idx)
	s.runHandler(ctx)
	s.flushUnit(ctx)
	s.keyspace.Unlock(idx, write)
}

// scriptKeySpec is lua.KeysOnly's view of the command table: the key range of
// the command a script calls by name, or false for one a script on its
// declared keys must not call. Refused are unknown commands, those scripts
// may not run, those that walk or lock the keyspace themselves (global,
// lockall), those whose keys depend on their arguments' values (a KeysFunc)
// or include keys they do not declare (LockKeys), and every command without
// keys except PING, ECHO and TIME, which read nothing of the keyspace.
func (s *Server) scriptKeySpec(name string) (lua.KeySpec, bool) {
	cmd := s.lookupCommand([]byte(name))
	if cmd == nil || cmd.Flags&(FlagNoScript|FlagGlobal|FlagLockAll) != 0 || cmd.Keys != nil || cmd.LockKeys != nil {
		return lua.KeySpec{}, false
	}
	if cmd.First == 0 {
		return lua.KeySpec{}, keylessInScript(cmd)
	}
	if cmd.Step <= 0 {
		return lua.KeySpec{}, false
	}
	return lua.KeySpec{First: cmd.First, Last: cmd.Last, Step: cmd.Step}, true
}

// keylessInScript reports whether cmd, a command without keys, may run in a
// script on its declared keys: only those that read nothing of the keyspace
// or of other clients (DBSIZE, INFO, SELECT, PUBLISH... may not).
func keylessInScript(cmd *Command) bool {
	switch cmd.Name {
	case "ping", "echo", "time":
		return true
	}
	return false
}

// scriptKeysOnly reports whether the script code (without its shebang line)
// may run on its declared keys' shards.
func (s *Server) scriptKeysOnly(code string) bool { return lua.KeysOnly(code, s.scriptKeySpec) }

// withinShards reports whether cmd with args touches only keys in held, the
// sorted shards a script on its declared keys holds: the runtime twin of
// scriptKeySpec. A command that walks or locks the keyspace itself, or one
// without keys that reads shared state, never does.
func (s *Server) withinShards(cmd *Command, args [][]byte, held []int) bool {
	if cmd.Flags&(FlagGlobal|FlagLockAll) != 0 {
		return false
	}
	ks := s.keyspace
	if cmd.Keys != nil || cmd.LockKeys != nil {
		keys, all := keysSlow(cmd, args)
		if all {
			return false
		}
		for _, k := range keys {
			if _, ok := slices.BinarySearch(held, ks.ShardOf(k)); !ok {
				return false
			}
		}
		return true
	}
	if cmd.First == 0 {
		return keylessInScript(cmd)
	}
	if cmd.Step <= 0 {
		return false
	}
	last := cmd.Last
	if last < 0 {
		last += len(args)
	}
	for i := cmd.First; i <= last && i < len(args); i += cmd.Step {
		if _, ok := slices.BinarySearch(held, ks.ShardOfBytes(args[i])); !ok {
			return false
		}
	}
	return true
}
