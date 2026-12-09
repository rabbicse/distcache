// Undo log: a way to run commands against the live keyspace and then take
// every change back, at a cost proportional to the keys the commands wrote.
//
// It reuses the copy-on-write overlay of point-in-time snapshots: while it is
// on, DB.Preserve (called before every write command, and by FLUSHDB-style
// operations) records a deep copy of each key's first prior state, or nil for
// a key that did not exist. Rolling back puts those copies back in memory, so
// it cannot fail halfway: there is no encoding or decoding step. The Lua
// debugger's YES mode uses it.

package storage

import "errors"

// undoStage is the log up to a SWAPDB: databases are swapped under the keys
// recorded before it, so the log is split there and unwound in reverse.
type undoStage struct {
	a, b     int
	overlays []map[int]map[string]*Entry // one per shard
}

type undoLog struct {
	stages []undoStage
	// realised marks pre-session records of already-expired keys whose
	// expiry has been carried out for real (announced and propagated), so a
	// TTL the script later gives a re-created key is not a second one.
	realised map[undoKey]struct{}
}

// undoKey names one record: the stage it lives in (the number of stages
// closed so far for the current overlay), the database as numbered in that
// stage, and the key.
type undoKey struct {
	stage, db int
	key       string
}

// BeginUndo starts recording. The caller holds the snapshot barrier and every
// shard write lock, and keeps them until EndUndo. It fails, changing
// nothing, while a snapshot or another undo log is active.
func (ks *Keyspace) BeginUndo() error {
	if ks.snapActive.Load() || ks.undo != nil {
		return errors.New("storage: a snapshot is already active")
	}
	for _, sh := range ks.shards {
		sh.pending = true
		sh.overlay = make(map[int]map[string]*Entry)
	}
	ks.undo = &undoLog{}
	ks.snapActive.Store(true)
	return nil
}

// EndUndo stops recording and, when rollback is true, restores every key
// written since BeginUndo (and every swapped database) to its state then,
// with its TTL and LRU/LFU data. The caller holds the same locks as for
// BeginUndo.
func (ks *Keyspace) EndUndo(rollback bool) {
	if ks.undo == nil {
		return
	}
	log := ks.undo
	current := make([]map[int]map[string]*Entry, len(ks.shards))
	for i, sh := range ks.shards {
		current[i] = sh.overlay
		sh.pending = false
		sh.overlay = nil
	}
	ks.undo = nil
	ks.snapActive.Store(false)
	if !rollback {
		return
	}
	ks.restoreOverlays(current)
	for i := len(log.stages) - 1; i >= 0; i-- {
		st := log.stages[i]
		ks.swapDBs(st.a, st.b)
		ks.restoreOverlays(st.overlays)
	}
}

// restoreOverlays puts recorded states back: a nil record removes the key.
func (ks *Keyspace) restoreOverlays(overlays []map[int]map[string]*Entry) {
	for _, byDB := range overlays {
		for idx, m := range byDB {
			db := &DB{KS: ks, Idx: idx, Write: true}
			for key, prior := range m {
				db.Delete(key)
				if prior != nil {
					db.Set(key, prior)
				}
			}
		}
	}
}

// logSwap closes the current log stage before databases a and b swap.
func (ks *Keyspace) logSwap(a, b int) {
	st := undoStage{a: a, b: b, overlays: make([]map[int]map[string]*Entry, len(ks.shards))}
	for i, sh := range ks.shards {
		st.overlays[i] = sh.overlay
		sh.overlay = make(map[int]map[string]*Entry)
	}
	ks.undo.stages = append(ks.undo.stages, st)
}

// undoRecord finds the record EndUndo will restore for key of database idx:
// the oldest one, since EndUndo restores the current overlay first and then
// each older stage over it, mapping the database back through every SWAPDB.
// It returns the map holding the record and the record's name, or nil when
// the session never preserved the key. The caller holds the key's shard lock.
func (ks *Keyspace) undoRecord(idx int, key string) (map[string]*Entry, undoKey) {
	var found map[string]*Entry
	var name undoKey
	if ks.undo == nil {
		return nil, name
	}
	si := ks.ShardOf(key)
	if m := ks.shards[si].overlay[idx]; m != nil {
		if _, ok := m[key]; ok {
			found, name = m, undoKey{len(ks.undo.stages), idx, key}
		}
	}
	// Before a SWAPDB the key sat in the other database of the pair.
	d := idx
	for i := len(ks.undo.stages) - 1; i >= 0; i-- {
		st := ks.undo.stages[i]
		switch d {
		case st.a:
			d = st.b
		case st.b:
			d = st.a
		}
		if m := st.overlays[si][d]; m != nil {
			if _, ok := m[key]; ok {
				found, name = m, undoKey{i, d, key}
			}
		}
	}
	return found, name
}

// undoMadeExpiry reports whether key of database idx, found expired now, is
// one the undo log will restore to a state that was not expired: its TTL, or
// the key itself, comes from the session being rolled back. A key that was
// already expired before the session started (or that the session never
// touched) expires for real, once: the record is marked so that a TTL the
// script later gives a re-created key is not counted as a second real expiry.
// The caller holds the key's shard lock.
func (ks *Keyspace) undoMadeExpiry(idx int, key string, now int64) bool {
	m, name := ks.undoRecord(idx, key)
	if m == nil {
		return false
	}
	if _, done := ks.undo.realised[name]; done {
		return true
	}
	prior := m[key]
	if prior == nil || prior.ExpireAt == 0 || prior.ExpireAt > now {
		return true
	}
	if ks.undo.realised == nil {
		ks.undo.realised = make(map[undoKey]struct{})
	}
	ks.undo.realised[name] = struct{}{}
	return false
}
