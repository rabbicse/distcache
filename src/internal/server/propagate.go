// Ordered propagation of write effects to the AOF and the shared replication
// stream that replicas read.

package server

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rabbicse/distcache/src/internal/resp"
	"github.com/rabbicse/distcache/src/internal/storage"
)

// propagator turns executed write commands into a single ordered RESP
// stream that feeds the append-only file and the shared replication stream,
// which holds the PSYNC history and which every connected replica reads
// through its own cursor. It is invoked while the writer still holds its shard
// locks, so commands touching the same key are always logged in execution
// order.
type propagator struct {
	server *Server
	mu     sync.Mutex
	// ioMu orders write(2) calls on aofFile and guards replacing or closing
	// it, so a batch can be written outside mu while commands keep appending
	// to the next one. It is always taken before mu, never after.
	ioMu sync.Mutex

	lastDB int
	offset int64 // master_repl_offset

	// stream is the replication stream: the backlog window for PSYNC and
	// what every replica's writer reads. It is on once a replica has
	// attached. Do not copy it.
	stream   replStream
	replicas map[*replicaConn]struct{}
	// nreplicas mirrors len(replicas) for lock-free checks (the cron).
	nreplicas atomic.Int32
	// noReplicasSince is when the replica count last dropped to 0, in Unix
	// seconds. Guarded by mu.
	noReplicasSince int64

	aofFile *os.File
	aofBuf  []byte
	// aofSpare is the buffer of the batch last written, reused as aofBuf.
	aofSpare  []byte
	aofSignal chan struct{}
	aofErr    error
	// aofErrMsg mirrors aofErr for the lock-free MISCONF check on the
	// command path; nil while the AOF is healthy.
	aofErrMsg atomic.Pointer[string]
	aofSize   int64
	// aofQueued counts every byte ever handed to the AOF (buffered or
	// written), aofWritten those of them already passed to write(2), or
	// dropped because the write failed or the AOF was closed. Both only grow;
	// aofQueued changes under mu, aofWritten under ioMu and mu; ackGate reads
	// them lock-free. A reply may go out
	// once aofWritten has reached the aofQueued value seen after its command
	// ran, so kill -9 cannot lose an acknowledged write.
	aofQueued  atomic.Int64
	aofWritten atomic.Int64
	lastFsync  time.Time
	rewrite    *bytes.Buffer
	// everActive is set the first time the stream gets a consumer (the AOF,
	// a rewrite or the replication backlog). While it is false propagate
	// returns without taking mu, so a server used purely as a cache does not
	// serialize its writes on this lock. It is set under mu at the snapshot
	// point that starts the consumer, while writers are excluded from the
	// shards being captured: a write therefore either lands in that snapshot
	// or sees the flag. expireBacklog clears it (under mu) when the backlog
	// expires with no AOF and no rewrite, and closeAOF when the AOF is turned
	// off with no stream and no rewrite. That is safe: a writer that read
	// true before the clear takes mu and finds !active(), so it skips the
	// write; a writer that read false needs no stream, and any later consumer
	// sets the flag again inside its snapshot cut, so it captures every write
	// that skipped.
	everActive atomic.Bool

	writerOnce sync.Once
	writerDone chan struct{}

	// writerPaused is a test hook: while set, the aofWriter goroutine leaves
	// the buffer alone, so only the reply path can hand it to the kernel.
	writerPaused atomic.Bool
}

func newPropagator(s *Server) *propagator {
	p := &propagator{server: s, lastDB: -1, replicas: map[*replicaConn]struct{}{},
		aofSignal: make(chan struct{}, 1), writerDone: make(chan struct{})}
	p.stream.cond.L = &p.stream.wakeMu
	return p
}

// lock acquires the propagator mutex. Every acquisition of mu goes through
// it, so the locking discipline has a single place to change.
func (p *propagator) lock() { p.mu.Lock() }

// unlock releases the propagator mutex taken by lock.
func (p *propagator) unlock() { p.mu.Unlock() }

// active reports whether the stream has a consumer: the AOF, the
// replication stream or a rewrite. mu is held.
func (p *propagator) active() bool {
	return p.aofFile != nil || p.stream.on || p.rewrite != nil
}

// backlogLimit is the replication stream's history window in bytes:
// repl-backlog-size, at least 16 KiB. It is read on every append, so a
// CONFIG SET acts on the live window.
func (p *propagator) backlogLimit() int64 {
	return max(p.server.cfg.ReplBacklogSize.Load(), 16<<10)
}

// addReplicaLocked attaches rc. mu is held.
func (p *propagator) addReplicaLocked(rc *replicaConn) {
	if _, ok := p.replicas[rc]; ok {
		return
	}
	p.replicas[rc] = struct{}{}
	p.nreplicas.Store(int32(len(p.replicas)))
}

// removeReplicaLocked detaches rc and notes when the last replica left. mu
// is held.
func (p *propagator) removeReplicaLocked(rc *replicaConn) {
	if _, ok := p.replicas[rc]; !ok {
		return
	}
	delete(p.replicas, rc)
	n := len(p.replicas)
	p.nreplicas.Store(int32(n))
	if n == 0 {
		p.noReplicasSince = time.Now().Unix()
	}
}

// detachReplicasLocked marks every attached replica dead, detaches it and
// returns it, so the caller can reset the stream (no writer reads past a
// reset) and close the links once mu is released. mu is held.
func (p *propagator) detachReplicasLocked() []*replicaConn {
	reps := make([]*replicaConn, 0, len(p.replicas))
	for rc := range p.replicas {
		rc.dead.Store(true)
		reps = append(reps, rc)
		p.removeReplicaLocked(rc)
	}
	return reps
}

// replBuffers reports the replication stream's memory: total is every byte
// still held, from the oldest position any live replica has yet to send (or
// the backlog start if later) to the end (INFO mem_total_replication_buffers);
// lagging is the part beyond the backlog window, kept only for replicas that
// are behind it (INFO mem_clients_slaves, as in Redis 7). Replicas not yet
// attached (sent below 0) hold nothing. It takes mu, so it runs on admin
// paths and in the cron, never per command.
func (p *propagator) replBuffers() (total, lagging int64) {
	p.lock()
	defer p.unlock()
	if !p.stream.on {
		return 0, 0
	}
	first := p.stream.first()
	oldest := first
	for rc := range p.replicas {
		if rc.dead.Load() {
			continue
		}
		if sent := rc.sent.Load(); sent >= 0 && sent < oldest {
			oldest = sent
		}
	}
	end := p.stream.end.Load()
	return end - oldest, first - oldest
}

// appendReplicasLocked appends b to the replication stream only: PING and
// GETACK, which never reach the AOF. mu is held and the stream is on; the
// caller calls stream.wake after releasing mu.
func (p *propagator) appendReplicasLocked(b []byte) {
	p.offset += int64(len(b))
	p.stream.append(b, p.backlogLimit())
}

var (
	bMulti = []byte("MULTI")
	bExec  = []byte("EXEC")
)

// propagate encodes and distributes commands. wrap forces MULTI/EXEC.
func (p *propagator) propagate(cmds []propagatedCommand, wrap bool) {
	if len(cmds) == 0 || !p.everActive.Load() {
		return
	}
	wrap = wrap || len(cmds) > 1
	bp := getEncodeBuf()
	buf := encodeUnit((*bp)[:selectRoom], cmds, wrap)
	inline := p.server.cfg.AppendFsync == "always"
	if inline {
		p.ioMu.Lock()
		defer p.ioMu.Unlock()
	}
	p.lock()
	if p.active() {
		from := selectRoom
		if cmds[0].db != p.lastDB {
			from = putSelect(buf, cmds[0].db)
		}
		p.lastDB = cmds[len(cmds)-1].db
		// One contiguous feed: one AOF write in always mode.
		p.feedLocked(buf[from:], inline)
	}
	p.unlock()
	p.stream.wake()
	// feedLocked copies every byte it keeps and the inline AOF write is
	// synchronous, so the buffer can be reused once mu is released.
	*bp = buf
	putEncodeBuf(bp)
}

// selectRoom is the headroom at the front of every encode buffer; the longest
// SELECT frame (a 19-digit db) is 42 bytes.
const selectRoom = 64

// selectFrames holds the pre-encoded SELECT frames for databases 0-15.
var selectFrames = func() (f [16][]byte) {
	for i := range f {
		f[i] = resp.AppendCommand(nil, bSelect, []byte(strconv.Itoa(i)))
	}
	return f
}()

// bSelect is the SELECT command name.
var bSelect = []byte("SELECT")

// putSelect writes the SELECT db frame into buf so that it ends at index
// selectRoom, and returns the index where it starts.
func putSelect(buf []byte, db int) int {
	if uint(db) < uint(len(selectFrames)) {
		f := selectFrames[db]
		start := selectRoom - len(f)
		copy(buf[start:selectRoom], f)
		return start
	}
	var digits [20]byte
	var frame [selectRoom]byte
	f := resp.AppendCommand(frame[:0], bSelect, strconv.AppendInt(digits[:0], int64(db), 10))
	start := selectRoom - len(f)
	copy(buf[start:selectRoom], f)
	return start
}

// encodeUnit appends the RESP encoding of cmds to dst, which already holds
// selectRoom bytes of headroom. It appends MULTI when wrap, a SELECT before
// each command whose db differs from the previous command's (never before
// cmds[0]; the caller prepends that one with putSelect), and EXEC when wrap.
func encodeUnit(dst []byte, cmds []propagatedCommand, wrap bool) []byte {
	if wrap {
		dst = resp.AppendCommand(dst, bMulti)
	}
	for i, c := range cmds {
		if i > 0 && c.db != cmds[i-1].db {
			dst = resp.AppendCommand(dst, bSelect, []byte(strconv.Itoa(c.db)))
		}
		dst = resp.AppendCommand(dst, c.args...)
	}
	if wrap {
		dst = resp.AppendCommand(dst, bExec)
	}
	return dst
}

// encodeBufs pools the buffers units are encoded into.
var encodeBufs = sync.Pool{New: func() any {
	b := make([]byte, 0, 512)
	return &b
}}

// poisonEncodeBufs is a test hook: returned buffers are filled with 0xEE so a
// use after release shows up as garbage.
var poisonEncodeBufs atomic.Bool

// getEncodeBuf returns an empty pooled encode buffer.
func getEncodeBuf() *[]byte { return encodeBufs.Get().(*[]byte) }

// putEncodeBuf returns bp to the pool, dropping buffers over 64 KiB.
func putEncodeBuf(bp *[]byte) {
	if cap(*bp) > 64<<10 {
		return
	}
	if poisonEncodeBufs.Load() {
		b := (*bp)[:cap(*bp)]
		for i := range b {
			b[i] = 0xEE
		}
	}
	encodeBufs.Put(bp)
}

// feedRaw forwards bytes received from our master verbatim (replica side),
// tracking SELECTs so the database context stays consistent.
func (p *propagator) feedRaw(buf []byte, selectDB int) {
	inline := p.server.cfg.AppendFsync == "always"
	if inline {
		p.ioMu.Lock()
		defer p.ioMu.Unlock()
	}
	p.lock()
	if selectDB >= 0 {
		p.lastDB = selectDB
	}
	if !p.active() {
		p.offset += int64(len(buf))
		p.unlock()
		return
	}
	p.feedLocked(buf, inline)
	p.unlock()
	p.stream.wake()
}

// feedApplied publishes a batch of commands the replica's apply loop took
// from its master: n is the batch's wire length and selectDB the database of
// its last SELECT, or -1. It takes mu once. Without a consumer the offset
// just advances by n; with one, raw, the batch re-encoded (len(raw) == n for
// the canonical RESP masters send), is fed exactly as feedRaw feeds a
// command. raw is nil only when everActive was false at the start of the
// batch; a consumer starts only inside a snapshot cut, which waits for
// replication.applyMu, so none can appear before the batch is published.
func (p *propagator) feedApplied(n int64, raw []byte, selectDB int) {
	inline := raw != nil && p.server.cfg.AppendFsync == "always"
	if inline {
		p.ioMu.Lock()
		defer p.ioMu.Unlock()
	}
	p.lock()
	if selectDB >= 0 {
		p.lastDB = selectDB
	}
	if raw == nil || !p.active() {
		p.offset += n
		p.unlock()
		return
	}
	p.feedLocked(raw, inline)
	p.unlock()
	p.stream.wake()
}

// feedLocked appends buf to the stream. mu is held, and ioMu too when inline
// (appendfsync always) asks for the AOF to be written and fsynced now. The
// replication stream copies buf, so the caller may reuse it once mu is
// released; it then calls stream.wake.
func (p *propagator) feedLocked(buf []byte, inline bool) {
	p.offset += int64(len(buf))
	if p.aofFile != nil {
		p.writeAOF(buf, inline)
	}
	if p.rewrite != nil {
		p.rewrite.Write(buf)
	}
	if p.stream.on {
		p.stream.append(buf, p.backlogLimit())
	}
}

// ---- AOF ----

func (p *propagator) aofPath() string {
	return filepath.Join(p.server.cfg.Dir, p.server.cfg.AppendFilename)
}

func (p *propagator) openAOF() error {
	p.lock()
	defer p.unlock()
	if p.aofFile != nil {
		return nil
	}
	f, err := os.OpenFile(p.aofPath(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, dataFileMode)
	if err != nil {
		return err
	}
	st, _ := f.Stat()
	if st != nil {
		p.aofSize = st.Size()
	}
	p.everActive.Store(true)
	p.aofFile = f
	p.lastDB = -1
	p.writerOnce.Do(func() { go p.aofWriter() })
	return nil
}

// writeAOF hands buf to the AOF: written and fsynced at once when inline
// (ioMu held), otherwise buffered for the next batch. mu is held.
func (p *propagator) writeAOF(buf []byte, inline bool) {
	if inline {
		if len(p.aofBuf) > 0 {
			p.flushAOFLocked()
		}
		n, err := p.aofFile.Write(buf)
		if err == nil {
			err = p.aofFile.Sync()
		}
		p.aofSize += int64(n)
		p.setAOFErrLocked(err)
		p.aofWritten.Store(p.aofQueued.Add(int64(len(buf))))
		return
	}
	// everysec and no: the bytes reach the kernel in one write(2) per batch,
	// by the first of the aofWriter goroutine and a client about to send a
	// reply (ackGate), whichever comes first.
	p.aofBuf = append(p.aofBuf, buf...)
	p.aofQueued.Add(int64(len(buf)))
	select {
	case p.aofSignal <- struct{}{}:
	default:
	}
}

// flushAOFLocked writes the buffer while holding both ioMu and mu, for the
// paths that must finish with nothing buffered (closing or swapping the file,
// a change to always, WAITAOF).
func (p *propagator) flushAOFLocked() {
	// Whatever happens below, nothing buffered is left to wait for.
	defer p.aofWritten.Store(p.aofQueued.Load())
	if len(p.aofBuf) == 0 {
		return
	}
	if p.aofFile == nil {
		p.aofBuf = p.aofBuf[:0] // the AOF was closed under these bytes
		return
	}
	n, err := p.aofFile.Write(p.aofBuf)
	p.aofSize += int64(n)
	if err != nil {
		// Cleared only once a later write is fsynced (setAOFErrLocked(nil)).
		p.setAOFErrLocked(err)
	} else if p.server.cfg.AppendFsync == "no" {
		p.setAOFErrLocked(nil)
	}
	if cap(p.aofBuf) > 4<<20 {
		p.aofBuf = nil
	} else {
		p.aofBuf = p.aofBuf[:0]
	}
}

// ackGate is every client writer's resp.Writer.AckGate: replies go out only
// after the AOF bytes of the writes they acknowledge are in the kernel, as in
// Redis, which writes the AOF buffer in beforeSleep before sending replies.
// Only everysec and no ever have bytes buffered; always writes inline.
//
// With wait set (an explicit flush, no shard locks held) a client that finds
// bytes pending writes the whole buffer itself (writeBatch), so the clients
// waiting at the same moment share one write(2): the first one in writes for
// all, the rest find their bytes written. Without wait (the auto-flush of a
// large reply, which can run under shard locks) it only reports whether
// sending is safe yet.
func (p *propagator) ackGate(wait bool) bool {
	queued := p.aofQueued.Load()
	if p.aofWritten.Load() >= queued {
		return true
	}
	if !wait {
		return false
	}
	p.writeBatch(queued)
	return true
}

// writeBatch writes everything buffered, unless the first target bytes are
// already written by the time ioMu is free. The write(2) runs outside mu:
// the buffer is swapped out first, so commands keep running and fill the
// next batch meanwhile. ioMu keeps batches in order.
func (p *propagator) writeBatch(target int64) {
	p.ioMu.Lock()
	defer p.ioMu.Unlock()
	if p.aofWritten.Load() >= target {
		return
	}
	p.lock()
	f, buf, end := p.aofFile, p.aofBuf, p.aofQueued.Load()
	if f == nil || len(buf) == 0 {
		p.flushAOFLocked()
		p.unlock()
		return
	}
	p.aofBuf, p.aofSpare = p.aofSpare[:0], nil
	p.unlock()

	n, err := f.Write(buf)

	p.lock()
	p.aofSize += int64(n)
	if err != nil {
		// Cleared only once a later write is fsynced (setAOFErrLocked(nil)).
		p.setAOFErrLocked(err)
	} else if p.server.cfg.AppendFsync == "no" {
		p.setAOFErrLocked(nil)
	}
	if cap(buf) <= 4<<20 {
		p.aofSpare = buf[:0]
	}
	p.aofWritten.Store(end)
	p.unlock()
}

// aofWriter performs group commit: buffered commands are written as soon as
// possible (sub-millisecond) and fsynced every second for "everysec".
func (p *propagator) aofWriter() {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-p.server.done:
			return
		case <-p.aofSignal:
			if p.writerPaused.Load() {
				continue
			}
			p.writeBatch(p.aofQueued.Load())
		case <-t.C:
			if p.writerPaused.Load() {
				continue
			}
			p.writeBatch(p.aofQueued.Load())
			p.lock()
			f := p.aofFile
			fsync := p.server.cfg.AppendFsync == "everysec"
			p.unlock()
			if f != nil && fsync {
				err := f.Sync()
				p.lock()
				// Clear a recorded error only if nothing failed to reach f.
				if p.aofFile == f && (err != nil || len(p.aofBuf) == 0) {
					p.setAOFErrLocked(err)
				}
				p.unlock()
			}
		}
	}
}

func (p *propagator) cron() {}

// closeAOF flushes, fsyncs and closes the AOF (CONFIG SET appendonly no and
// shutdown), clears its write error and, when neither the replication stream
// nor a rewrite needs the serialized path, clears everActive.
func (p *propagator) closeAOF() {
	p.ioMu.Lock()
	defer p.ioMu.Unlock()
	p.lock()
	defer p.unlock()
	if p.aofFile != nil {
		p.flushAOFLocked()
		if err := errors.Join(p.aofFile.Sync(), p.aofFile.Close()); err != nil {
			p.server.log.Warn("closing the AOF failed", "err", err)
		}
		p.aofFile = nil
	}
	// With the AOF off its write state no longer gates writes.
	p.setAOFErrLocked(nil)
	// With no other consumer, writes go back to propagate's early return.
	// Safe for the reasons given on everActive.
	if !p.stream.on && p.rewrite == nil {
		p.everActive.Store(false)
	}
}

// setAOFErrLocked records the outcome of an AOF write or fsync: an error
// makes write commands fail with MISCONF until a later write reaches the disk,
// like Redis' aof_last_write_status. p.mu must be held.
func (p *propagator) setAOFErrLocked(err error) {
	if err == nil {
		if p.aofErr != nil {
			p.server.log.Info("AOF write error state cleared")
		}
		p.aofErr = nil
		p.aofErrMsg.Store(nil)
		return
	}
	if p.aofErr == nil {
		p.server.log.Warn("error writing to the AOF file", "err", err)
	}
	p.aofErr = err
	msg := err.Error()
	p.aofErrMsg.Store(&msg)
}

// aofWriteError returns the last AOF write or fsync error message, or "" when
// the AOF is healthy. It is lock-free for the command path.
func (p *propagator) aofWriteError() string {
	if m := p.aofErrMsg.Load(); m != nil {
		return *m
	}
	return ""
}

func (p *propagator) aofStats() (size int64, enabled bool, err error) {
	p.lock()
	defer p.unlock()
	return p.aofSize, p.aofFile != nil, p.aofErr
}

var errAOFRewriteInProgress = errors.New("Background append only file rewriting already in progress")

// rewriteAOF builds a compact AOF: a point-in-time snapshot preamble
// followed by the commands executed while it was being written.
func (s *Server) rewriteAOF() error {
	if !s.aofRewriting.CompareAndSwap(false, true) {
		return errAOFRewriteInProgress
	}
	defer s.aofRewriting.Store(false)
	p := s.propagator
	dir := s.cfg.Dir
	tmp := filepath.Join(dir, fmt.Sprintf("temp-rewriteaof-%d.aof", time.Now().UnixNano()))
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, dataFileMode)
	if err != nil {
		s.stats.lastAofRewriteOK.Store(false)
		return err
	}
	s.beginSnapshotCut(func() {
		p.lock()
		p.everActive.Store(true)
		p.rewrite = &bytes.Buffer{}
		p.lastDB = -1
		p.unlock()
	})
	enc := storage.NewEncoder(f)
	for i := 0; i < s.keyspace.NumShards(); i++ {
		s.keyspace.SnapshotShard(i, func(db int, key string, e *storage.Entry) { enc.WriteEntry(db, key, e) })
	}
	s.keyspace.EndSnapshot()
	for _, code := range s.scripts.libraryCodes() {
		enc.WriteAux("function", []byte(code))
	}
	err = enc.Close()
	if err == nil {
		// Drain the rewrite buffer in steps to keep the final switch short.
		for {
			p.ioMu.Lock() // swapAOFLocked replaces aofFile
			p.lock()
			if p.rewrite.Len() < 1<<20 {
				_, err = f.Write(p.rewrite.Bytes())
				if err == nil {
					err = f.Sync()
				}
				if err == nil {
					err = p.swapAOFLocked(f, tmp)
				}
				p.rewrite = nil
				p.unlock()
				p.ioMu.Unlock()
				break
			}
			p.ioMu.Unlock()
			chunk := append([]byte(nil), p.rewrite.Bytes()...)
			p.rewrite.Reset()
			p.unlock()
			if _, err = f.Write(chunk); err != nil {
				p.lock()
				p.rewrite = nil
				p.unlock()
				break
			}
		}
	} else {
		p.lock()
		p.rewrite = nil
		p.unlock()
	}
	if err != nil {
		_ = f.Close()      // best-effort: cleanup after failure or teardown
		_ = os.Remove(tmp) // best-effort: cleanup after failure or teardown
		s.stats.lastAofRewriteOK.Store(false)
		s.log.Warn("AOF rewrite failed", "err", err)
		return err
	}
	if !s.cfg.AppendOnly.Load() {
		// Rewrite requested while AOF is off: keep the file but stop logging.
		p.ioMu.Lock()
		p.lock()
		if f := p.aofFile; f != nil {
			p.flushAOFLocked()
			p.aofFile = nil
			if cerr := f.Close(); cerr != nil {
				s.log.Warn("closing AOF after rewrite failed", "err", cerr)
			}
		}
		p.unlock()
		p.ioMu.Unlock()
	}
	s.stats.aofRewrites.Add(1)
	s.stats.lastAofRewriteOK.Store(true)
	s.log.Info("Background AOF rewrite finished successfully")
	return nil
}

// swapAOFLocked installs the finished rewrite tmp (written through f) as the
// AOF. Every handle on either file is closed before the rename, which Windows
// requires, and the AOF is reopened for appending afterwards. p.ioMu and p.mu
// are held throughout, so no write can land between the two files: the bytes still
// buffered for the old file are already part of the rewrite.
func (p *propagator) swapAOFLocked(f *os.File, tmp string) error {
	if err := f.Close(); err != nil {
		return err
	}
	hadOld := p.aofFile != nil
	if hadOld {
		p.flushAOFLocked()
		if err := p.aofFile.Close(); err != nil {
			p.server.log.Warn("closing the old AOF failed", "err", err)
		}
		p.aofFile = nil
	}
	path := p.aofPath()
	renameErr := os.Rename(tmp, path)
	if renameErr == nil {
		if err := syncDir(filepath.Dir(path)); err != nil {
			p.server.log.Warn("fsync of the AOF directory failed", "err", err)
		}
	} else if !hadOld {
		return renameErr
	}
	// After a failed rename the old file is reopened, so logging carries on
	// where it was.
	nf, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, dataFileMode)
	if err != nil {
		p.setAOFErrLocked(err)
		p.server.log.Warn("reopening the AOF failed, AOF logging stopped", "err", err)
		return errors.Join(renameErr, err)
	}
	p.everActive.Store(true)
	p.aofFile = nf
	if st, err := nf.Stat(); err == nil {
		p.aofSize = st.Size()
	}
	if renameErr == nil {
		p.setAOFErrLocked(nil) // the new file was written and fsynced
	}
	p.writerOnce.Do(func() { go p.aofWriter() })
	return renameErr
}

// loadAOF replays the append-only file.
func (s *Server) loadAOF(path string) error {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	defer func() { _ = f.Close() }() // best-effort: read-only file
	cr := &posReader{r: f}
	br := bufio.NewReaderSize(cr, 1<<16)
	peek, _ := br.Peek(6)
	keys := 0
	if string(peek) == "DCSNAP" {
		err := storage.DecodeWithAux(br, func(db int, key string, v any, exp int64) error {
			s.loadKey(db, key, v, exp)
			keys++
			return nil
		}, s.loadAux)
		if err != nil {
			return fmt.Errorf("bad AOF preamble: %w", err)
		}
	}
	// The loader replays the server's own log, so it counts as authenticated;
	// otherwise requirepass would make every replayed command fail with NOAUTH.
	fake := &Client{s: s, isMaster: true, proto: 2, authed: true, user: "default"}
	fake.writer = resp.NewWriter(nil, 2)
	fake.name.Store("aof-loader")
	fake.setLastCmd("")
	r := resp.NewReader(br, 1<<16)
	r.MaxBulkLen = resp.Unlimited
	r.MaxMultiBulk = resp.Unlimited
	// pos is the file offset of the next unparsed byte. r normally wraps br
	// itself (bufio returns a large enough reader unchanged), in which case
	// its buffer must not be counted twice.
	pos := func() int64 {
		n := cr.n - int64(br.Buffered())
		if r.Underlying() != br {
			n -= int64(r.Buffered())
		}
		return n
	}
	cmds := 0
	refused := 0
	var firstRefusal string
	var inMulti bool
	lastGood := pos()    // end of the last complete command
	var multiStart int64 // offset of the MULTI that opened the current block
	for {
		args, err := r.ReadCommand()
		if err == io.EOF && pos() == lastGood {
			break
		}
		if err != nil {
			// Any EOF past lastGood, even inside a "*N" or "$N" header, is a
			// tail cut by a crash.
			if err != io.EOF && !errors.Is(err, io.ErrUnexpectedEOF) {
				return fmt.Errorf("bad AOF format: %w", err)
			}
			s.log.Warn("AOF truncated, discarding incomplete tail", "valid_bytes", lastGood)
			break
		}
		start := lastGood
		lastGood = pos()
		if len(args) == 0 {
			continue
		}
		name := string(bytes.ToLower(args[0]))
		switch name {
		case "multi":
			inMulti = true
			multiStart = start
		case "exec":
			inMulti = false
		}
		s.processCommand(fake, args)
		// The log holds only commands that succeeded once, so an error reply
		// here means data is being dropped. Never let that pass silently.
		if reply := fake.writer.Bytes(); len(reply) > 0 && reply[0] == '-' {
			if refused == 0 {
				firstRefusal = string(bytes.TrimRight(reply, "\r\n"))
			}
			refused++
		}
		fake.writer.Reset()
		cmds++
	}
	if refused > 0 {
		s.log.Error("AOF replay: commands were refused and their writes are missing from the dataset",
			"refused", refused, "first_error", firstRefusal)
	}
	if inMulti {
		// Unterminated transaction: discard it, like Redis does, and drop it
		// from the file so later appends are not swallowed into it.
		fake.multi = nil
		s.log.Warn("AOF ends inside MULTI, reverting the incomplete transaction", "valid_bytes", multiStart)
		lastGood = multiStart
	}
	if st, err := f.Stat(); err == nil && st.Size() > lastGood {
		if err := os.Truncate(path, lastGood); err != nil {
			return fmt.Errorf("truncating AOF tail: %w", err)
		}
	}
	s.log.Info("DB loaded from append only file", "preamble_keys", keys, "commands", cmds)
	return nil
}

type posReader struct {
	r io.Reader
	n int64
}

func (p *posReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	p.n += int64(n)
	return n, err
}
