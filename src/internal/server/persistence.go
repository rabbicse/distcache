// Snapshot (SAVE/BGSAVE), AOF loading, rewriting and startup recovery.

package server

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/rabbicse/distcache/src/internal/storage"
)

func (s *Server) snapshotPath() string { return filepath.Join(s.cfg.Dir, s.cfg.DBFilename) }

// loadData restores the dataset at startup: from the AOF when appendonly is
// enabled (like Redis), otherwise from the snapshot file.
//
// With appendonly enabled, no AOF file and a snapshot, it loads the snapshot
// and then writes an AOF holding that data (a rewrite with a snapshot
// preamble, as BGREWRITEAOF makes) before any client is served. Otherwise the
// snapshot's keys would be served now but missing from the AOF, and the next
// restart, which loads only the AOF, would drop them. Redis 8.4 instead
// ignores the RDB file in this case and starts empty.
func (s *Server) loadData() error {
	s.loading.Store(true)
	defer s.loading.Store(false)
	start := time.Now()
	aofMissing := false
	if s.cfg.AppendOnly.Load() {
		_, err := os.Stat(s.propagator.aofPath())
		if err == nil {
			if err := s.loadAOF(s.propagator.aofPath()); err != nil {
				return err
			}
			s.log.Info("dataset loaded", "source", "aof", "seconds", time.Since(start).Seconds())
			return nil
		}
		aofMissing = os.IsNotExist(err)
	}
	f, err := os.Open(s.snapshotPath())
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	defer func() { _ = f.Close() }() // best-effort: read-only or teardown
	n, err := s.loadSnapshot(bufio.NewReaderSize(f, 1<<16))
	if err != nil {
		return fmt.Errorf("loading %s: %w", s.snapshotPath(), err)
	}
	s.log.Info("DB loaded from disk", "keys", n, "seconds", time.Since(start).Seconds())
	if aofMissing {
		if err := s.rewriteAOF(); err != nil {
			return fmt.Errorf("writing the AOF from %s: %w", s.snapshotPath(), err)
		}
		s.log.Info("appendonly is on but there was no AOF file: wrote a new AOF from the snapshot before serving clients",
			"snapshot", s.snapshotPath(), "aof", s.propagator.aofPath(), "keys", n)
	}
	return nil
}

// enableAOF turns the AOF on at runtime (CONFIG SET appendonly yes): a
// rewrite writes the current dataset as the AOF's preamble and then keeps
// the file open for appending. If another rewrite is running it waits for it
// and tries again, so the AOF is never left off while appendonly says yes.
func (s *Server) enableAOF() {
	for s.cfg.AppendOnly.Load() {
		err := s.rewriteAOF()
		if !errors.Is(err, errAOFRewriteInProgress) {
			if err != nil {
				s.log.Warn("enabling AOF failed", "err", err)
			}
			return
		}
		select {
		case <-s.done:
			return
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// loadSnapshot loads a snapshot into an empty keyspace, replacing the module
// states with the ones it holds. It returns the number of keys loaded.
func (s *Server) loadSnapshot(r *bufio.Reader) (int, error) {
	s.resetModuleStates()
	n := 0
	err := storage.DecodeWithAux(r, func(db int, key string, v any, exp int64) error {
		if s.loadKey(db, key, v, exp) {
			n++
		}
		return nil
	}, s.loadAux)
	return n, err
}

// loadKey inserts a decoded key; caller must ensure exclusive access (startup
// or all shards locked). Already expired keys are skipped on masters.
func (s *Server) loadKey(db int, key string, v any, exp int64) bool {
	if db >= s.keyspace.NumDB {
		return false
	}
	now := s.Now().UnixMilli()
	if exp != 0 && exp <= now && !s.replication.isReplica() {
		return false
	}
	d := storage.DB{KS: s.keyspace, Idx: db, Now: now, Write: true}
	e := s.keyspace.NewEntry(v)
	e.ExpireAt = exp
	d.Set(key, e)
	if s.keyObservers != nil {
		s.observeKey(db, key, v)
	}
	return true
}

// newSnapshotEncoder returns an encoder writing to w, compressed or not.
func newSnapshotEncoder(w io.Writer, compress bool) *storage.Encoder {
	if compress {
		return storage.NewCompressedEncoder(w)
	}
	return storage.NewEncoder(w)
}

// writeSnapshot writes a point-in-time snapshot to w, compressed when
// compress is set. cut runs at the snapshot instant with all shards locked; a
// snapshot with a cut starts a stream consumer, so it begins through
// beginSnapshotCut. Encoding and compression run without shard locks.
func (s *Server) writeSnapshot(w io.Writer, compress bool, cut func()) error {
	// Module states are encoded at the same instant the keys are frozen.
	var aux []moduleAuxRecord
	var auxErr error
	save := func() { aux, auxErr = s.saveModuleAux() }
	if cut != nil {
		s.beginSnapshotCut(func() {
			save()
			cut()
		})
	} else {
		s.keyspace.BeginSnapshot(save)
	}
	enc := newSnapshotEncoder(w, compress)
	writeModuleAux(enc, aux)
	for i := 0; i < s.keyspace.NumShards(); i++ {
		s.keyspace.SnapshotShard(i, func(db int, key string, e *storage.Entry) { enc.WriteEntry(db, key, e) })
	}
	s.keyspace.EndSnapshot()
	for _, code := range s.scripts.libraryCodes() {
		enc.WriteAux("function", []byte(code))
	}
	return errors.Join(auxErr, enc.Close())
}

// beginSnapshotCut begins a snapshot whose cut starts a consumer of the
// propagation stream (a sub-replica's full sync, an AOF rewrite). It holds
// replication.applyMu across BeginSnapshot, so on a replica the cut falls
// between two published batches of the master's stream, never inside one:
// every command in the snapshot is counted in the offset the consumer starts
// from, and every command after it is fed to the consumer. The lock is
// released once the cut is taken; the snapshot itself is written without
// it. Lock order: applyMu, then the snapshot barrier and the shard locks,
// then propagator.mu (inside cut). On a master applyMu is never contended.
func (s *Server) beginSnapshotCut(cut func()) {
	s.replication.applyMu.Lock()
	defer s.replication.applyMu.Unlock()
	s.keyspace.BeginSnapshot(cut)
}

// saveSync performs SAVE. Thanks to copy-on-write snapshots, unlike Redis'
// SAVE it does not block other clients while writing.
func (s *Server) saveSync() error {
	path := s.snapshotPath()
	tmp := filepath.Join(s.cfg.Dir, fmt.Sprintf("temp-%d.dcs", time.Now().UnixNano()))
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, dataFileMode)
	if err != nil {
		s.stats.lastBgsaveOK.Store(false)
		return err
	}
	start := time.Now()
	dirtyBefore := s.stats.dirtySinceSave.Load()
	err = s.writeSnapshot(f, s.cfg.RDBCompression.Load(), nil)
	if err == nil {
		err = f.Sync()
	}
	cerr := f.Close()
	if err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err == nil {
		if derr := syncDir(s.cfg.Dir); derr != nil {
			s.log.Warn("fsync of the snapshot directory failed", "err", derr)
		}
	}
	if err != nil {
		_ = os.Remove(tmp) // best-effort: cleanup after failure or teardown
		s.stats.lastBgsaveOK.Store(false)
		s.log.Warn("failed saving the DB", "err", err)
		return err
	}
	s.stats.dirtySinceSave.Add(-dirtyBefore)
	s.stats.lastSaveTime.Store(time.Now().Unix())
	s.stats.lastBgsaveOK.Store(true)
	s.stats.lastBgsaveSeconds.Store(int64(time.Since(start).Seconds()))
	s.log.Info("DB saved on disk", "path", path, "seconds", time.Since(start).Seconds())
	return nil
}

var errBgsaveInProgress = errors.New("Background save already in progress")

// bgSave runs saveSync in the background.
func (s *Server) bgSave() error {
	if !s.bgsave.CompareAndSwap(false, true) {
		return errBgsaveInProgress
	}
	go func() {
		defer s.bgsave.Store(false)
		_ = s.saveSync()
	}()
	return nil
}
