// Script flags: the "#!lua flags=..." shebang line of EVAL scripts and the
// flags of library functions, and the checks Redis 8.4 makes from them
// before a script runs (eval.c evalExtractShebangFlags, script.c
// scriptPrepareForRun).

package server

import (
	"errors"
	"strings"
)

// scriptFlags is a set of script flags (Redis's SCRIPT_FLAG_*).
type scriptFlags uint8

// The script flags. scriptCompat marks an EVAL script without a shebang
// line, which keeps the behaviour of scripts before Redis 7.
const (
	scriptNoWrites scriptFlags = 1 << iota
	scriptAllowOOM
	scriptAllowStale
	scriptNoCluster
	scriptCrossSlot
	scriptCompat
)

// scriptFlagNames maps the flag names of a shebang line or a function to
// their flags.
var scriptFlagNames = map[string]scriptFlags{
	"no-writes": scriptNoWrites, "allow-oom": scriptAllowOOM, "allow-stale": scriptAllowStale,
	"no-cluster": scriptNoCluster, "allow-cross-slot-keys": scriptCrossSlot,
}

// parseShebang reads the shebang line of an EVAL script. Without one the
// flags are scriptCompat and code is body. With one, code is body without
// the shebang line but with its line feed, so line numbers stay right. The
// error is the reply Redis gives for a malformed line.
func parseShebang(body string) (flags scriptFlags, code string, err error) {
	if !strings.HasPrefix(body, "#!") {
		return scriptCompat, body, nil
	}
	nl := strings.IndexByte(body, '\n')
	if nl < 0 {
		return 0, "", errors.New("ERR Invalid script shebang")
	}
	parts := strings.Fields(body[:nl])
	if len(parts) == 0 {
		return 0, "", errors.New("ERR Invalid engine in script shebang")
	}
	if parts[0] != "#!lua" {
		return 0, "", errors.New("ERR Unexpected engine in script shebang: " + parts[0])
	}
	for _, p := range parts[1:] {
		list, ok := strings.CutPrefix(p, "flags=")
		if !ok {
			return 0, "", errors.New("ERR Unknown lua shebang option: " + p)
		}
		if list == "" {
			continue
		}
		for _, name := range strings.Split(list, ",") {
			f, ok := scriptFlagNames[name]
			if !ok {
				return 0, "", errors.New("ERR Unexpected flag in script shebang: " + name)
			}
			flags |= f
		}
	}
	return flags, body[nl:], nil
}

// functionFlags returns the flags a library function was registered with.
func functionFlags(f *luaFunction) scriptFlags {
	var flags scriptFlags
	for _, name := range f.flags {
		flags |= scriptFlagNames[name]
	}
	return flags
}

// scriptPrepare makes the checks of Redis's scriptPrepareForRun for a script
// with flags, run by EVAL_RO, EVALSHA_RO or FCALL_RO when ro is set. It
// replies with the error and reports false when the script must not run.
// A script without a shebang line (scriptCompat) is not checked.
//
// Redis turns a script's flags into command flags, so its processCommand
// refuses a writing script on a read-only replica, under MISCONF or over
// maxmemory with the ordinary replies; the same replies are given here. The
// maxmemory test does not try to evict first, since the script already holds
// the shard locks.
func scriptPrepare(c *Ctx, flags scriptFlags, ro bool) bool {
	if flags&scriptCompat != 0 {
		return true
	}
	s := c.server
	if flags&scriptNoCluster != 0 && s.cluster != nil {
		c.Err(errNoClusterFlag)
		return false
	}
	if flags&scriptNoWrites == 0 && !c.isMaster {
		if s.replication.isReplica() && s.cfg.ReplicaReadOnly.Load() {
			c.Err(errReadonly)
			return false
		}
		if s.cfg.StopWritesOnBgsave.Load() && !s.stats.lastBgsaveOK.Load() && len(s.cfg.Save) > 0 {
			c.Err("MISCONF Errors writing to disk; write commands are disabled. Check logs for details.")
			return false
		}
		if msg := s.propagator.aofWriteError(); msg != "" {
			c.Err("MISCONF Errors writing to the AOF file: " + msg)
			return false
		}
	}
	if flags&scriptNoWrites == 0 && ro {
		c.Err("ERR Can not execute a script with write flag using *_ro command.")
		return false
	}
	if flags&(scriptAllowOOM|scriptNoWrites) == 0 && !c.isMaster {
		if limit := s.cfg.MaxMemory.Load(); limit > 0 && s.evictionMemory() > limit {
			c.Err(errOOM)
			return false
		}
	}
	return true
}
