// The limit on what one command may allocate for a value. A Go program whose
// allocation fails dies, where Redis replies with an error, so a request is
// refused before it is made. Used by the filter commands (BF.*, CF.*) and by
// RESTORE of a module value.

package server

import (
	"slices"

	"github.com/rabbicse/distcache/src/internal/storage"
)

const (
	// maxCommandAlloc is the most one command may allocate.
	maxCommandAlloc = 4 << 30
	// smallAlloc is what a command may allocate without regard to
	// maxmemory, so that a server running at its limit, evicting as it
	// goes, still creates small filters.
	smallAlloc = 1 << 20
)

// allocGuard returns the guard of one command: it is asked before each
// allocation and accepts it unless the command's total would pass
// maxCommandAlloc, or, past smallAlloc, would take the used memory past
// maxmemory. What comes over the master link or from the AOF being loaded
// has been applied once already and is not held to maxmemory.
func (c *Ctx) allocGuard() func(bytes uint64) bool {
	var granted uint64
	return func(n uint64) bool {
		if n > maxCommandAlloc-granted {
			return false
		}
		total := granted + n
		if limit := c.server.cfg.MaxMemory.Load(); limit > 0 && total > smallAlloc && !c.isMaster {
			used := uint64(max(c.server.evictionMemory(), 0))
			if used > uint64(limit) || total > uint64(limit)-used {
				return false
			}
		}
		granted = total
		return true
	}
}

// restoreAllowed reports whether the command may decode the DUMP payload p.
// Only module values are checked: they can be large, and decoding one
// allocates about as much as the payload holds.
func (c *Ctx) restoreAllowed(p []byte) bool {
	return len(p) == 0 || !storage.IsModuleTag(p[0]) || c.allocGuard()(uint64(len(p)))
}

// appliedItems follows which items of a multi-item insert took effect.
// Nothing is recorded until one is refused memory.
type appliedItems struct {
	refused bool
	kept    [][]byte // the items that took effect, once one was refused
}

// refuse records that items[i] could not be added.
func (a *appliedItems) refuse(items [][]byte, i int) {
	if !a.refused {
		a.refused, a.kept = true, slices.Clone(items[:i])
	}
}

// keep records that item was processed.
func (a *appliedItems) keep(item []byte) {
	if a.refused {
		a.kept = append(a.kept, item)
	}
}

// propagateApplied marks an insert of items, the last arguments of the
// command, as a change. If some were refused memory, the command is
// propagated with the others only: a replica, or the AOF being loaded, is not
// held to maxmemory and would add the refused ones too. A refused item leaves
// the filter as it was, so the others have the same effect on their own. If
// all were refused there is nothing to propagate: a command that created the
// key always keeps its first item, which an empty filter has room for.
func (c *Ctx) propagateApplied(items [][]byte, a appliedItems) {
	if a.refused {
		if len(a.kept) == 0 {
			return
		}
		c.Rewrite(slices.Concat(c.Args[:len(c.Args)-len(items)], a.kept)...)
	}
	c.Dirty(1)
}
