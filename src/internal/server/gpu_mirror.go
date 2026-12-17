// Mirrors: the copies of large vector sets that the distcache-gpu helper
// keeps in GPU memory, and the server side that creates, uploads, keeps
// current and frees them.
//
// A mirror belongs to one *vectorset.Set (not its uid, which Set.Clone
// keeps), found through a weak pointer, and has a server-assigned id that
// names it in every frame. The first eligible VSIM (gpuMirrorFor) starts it;
// one goroutine per mirror then creates it on the helper, uploads the set and
// keeps it current. Each upload or update step takes the key's shard read
// lock, checks the key still holds the set, drains the set's change log and
// copies the next chunk of slots, releases the lock and only then sends.
// Changes need the write lock, so after each step the helper holds, for the
// slots sent so far, exactly what the set held at that step. A sweeper drops
// mirrors whose key no longer holds their set, and a helper disconnect drops
// them all.

package server

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"
	"weak"

	"github.com/rabbicse/distcache/src/gpuproto"
	"github.com/rabbicse/distcache/src/internal/ds/vectorset"
	"github.com/rabbicse/distcache/src/internal/storage"
)

// Mirror states.
const (
	// gpuMirrorUploading: the first upload is under way.
	gpuMirrorUploading int32 = iota
	// gpuMirrorCurrent: uploaded; updates follow the change log.
	gpuMirrorCurrent
	// gpuMirrorStale: the change log overflowed and the set is being
	// uploaded again.
	gpuMirrorStale
)

// Timing of the mirror goroutines.
const (
	// gpuMirrorDrainEvery is how often a mirror's sender looks at its log.
	gpuMirrorDrainEvery = 2 * time.Millisecond
	// gpuMirrorSweepEvery is how often the sweeper checks every mirror's key.
	gpuMirrorSweepEvery = 2 * time.Second
	// gpuMirrorCreateTimeout bounds the wait for a MirrorAck.
	gpuMirrorCreateTimeout = 5 * time.Second
	// gpuMirrorQueueWait is the pause between looks at a full send queue.
	gpuMirrorQueueWait = time.Millisecond
)

// Sizes of what a mirror sends.
const (
	// gpuMirrorChunkSlots is the most slots one upload step copies.
	gpuMirrorChunkSlots = 65536
	// gpuMirrorChunkBytes bounds the bytes one upload step copies under the
	// lock, which lowers the chunk for large dimensions.
	gpuMirrorChunkBytes = 16 << 20
	// gpuMirrorFrameBytes bounds the body of each MirrorPut and MirrorFree
	// frame, far under gpuproto.MaxFrame; larger ones are split.
	gpuMirrorFrameBytes = 4 << 20
	// gpuMirrorQueueBudget is the unsent bytes on the connection above
	// which mirror frames wait, so uploads never fill the queue that
	// gpuMaxQueued bounds and searches stay behind little.
	gpuMirrorQueueBudget = gpuMaxQueued / 2
)

// gpuMirrorMaxPending is the change-log bound of new mirrors, 0 for the
// vectorset default. Tests shrink it.
var gpuMirrorMaxPending atomic.Int64

// gpuMirrorTestChunk, when positive, replaces the upload chunk size, and
// gpuMirrorTestStepPause, when positive, is a pause (in nanoseconds) after
// each upload step, outside the lock. Tests set them so uploads take many
// steps with writes in between.
var gpuMirrorTestChunk, gpuMirrorTestStepPause atomic.Int64

// errGPUMirrorStopped is returned by a send of a mirror that was dropped or
// of a server shutting down.
var errGPUMirrorStopped = errors.New("gpu mirror stopped")

// gpuMirror is the server's state for one mirror. It is in s.gpuMirrors under
// its set's weak pointer.
type gpuMirror struct {
	id   uint64 // names the mirror in frames; unique within the server
	db   int
	key  string
	set  weak.Pointer[vectorset.Set]
	log  *vectorset.ChangeLog
	conn *gpuConn // the helper connection the mirror lives on

	// Set at creation, under the read lock.
	quant    gpuproto.Quant
	dim      int
	capacity int // Slots
	size     int // Len, remembered on refusal

	// sentVersion is the set version the frames sent so far bring the
	// helper's copy to.
	sentVersion atomic.Uint64
	// state is gpuMirrorUploading, gpuMirrorCurrent or gpuMirrorStale.
	state atomic.Int32

	mu       sync.Mutex // guards stopped and installing the log
	stopped  bool
	stopOnce sync.Once
	done     chan struct{} // closed by stop
}

// gpuMirrorRuntime is the server's mirror machinery other than the map.
type gpuMirrorRuntime struct {
	ctx    context.Context // cancelled at shutdown
	cancel context.CancelFunc
	wg     sync.WaitGroup // sweeper and senders

	mu      sync.Mutex // guards stopped and wg.Add
	stopped bool

	ids atomic.Uint64 // last mirror id
	// refusals maps the weak pointer of a set the helper refused to the
	// set's Len at the time; it is not offered again before it doubles.
	refusals sync.Map
	// sendMu makes waiting for queue room and queueing one step, so mirrors
	// uploading together cannot overrun the budget between them.
	sendMu sync.Mutex

	uploads   atomic.Uint64 // uploads started, first ones and re-uploads
	reuploads atomic.Uint64 // re-uploads after an overflow
}

// gpuMirrorBufs are the reusable messages of one mirror's sender.
type gpuMirrorBufs struct {
	put, chunk gpuproto.MirrorPut
	free       gpuproto.MirrorFree
}

// gpuMirrorStepResult is what one locked step found.
type gpuMirrorStepResult struct {
	version    uint64 // the set version the drained frames bring the copy to
	copied     int    // slots copied into the chunk
	overflowed bool   // the log overflowed: nothing drained, upload again
	gone       bool   // the key no longer holds the set, or the mirror stopped
}

// initGPUMirrors sets up the mirror machinery and owns the client's
// disconnect hook. Called from New.
func (s *Server) initGPUMirrors() {
	rt := &s.gpuMirrorRT
	rt.ctx, rt.cancel = context.WithCancel(context.Background())
	s.gpu.setOnDisconnect(s.gpuMirrorsDisconnected)
}

// startGPUMirrors starts the sweeper. Called from Start.
func (s *Server) startGPUMirrors() {
	rt := &s.gpuMirrorRT
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.stopped {
		return
	}
	rt.wg.Add(1)
	go s.gpuMirrorSweep()
}

// stopGPUMirrors ends the sweeper and every sender and waits for them. It is
// idempotent. Called at shutdown, before the client stops.
func (s *Server) stopGPUMirrors() {
	rt := &s.gpuMirrorRT
	rt.mu.Lock()
	rt.stopped = true
	rt.mu.Unlock()
	rt.cancel()
	rt.wg.Wait()
}

// gpuMirrorFor returns the mirror of set, which is at (db, key), and whether
// it is current: the helper has been sent every change, so a search queued
// now sees the set as it is. When there is no mirror and the set qualifies
// (vset-gpu-min-size elements or more, a quantization the helper supports, a
// helper connected and no refusal since the set last doubled) it starts one
// in the background and returns nil. A set under vset-gpu-min-size is not
// searched on the helper even if it once had a mirror, and costs only that
// check: no weak pointer is made for it. The caller holds at least the key's
// shard read lock; nothing here waits.
func (s *Server) gpuMirrorFor(set *vectorset.Set, db int, key string) (m *gpuMirror, current bool) {
	c := s.gpu.cur.Load()
	if c == nil {
		return nil, false
	}
	n := set.Len()
	if int64(n) < vsetGPUMinSize.Get(s.cfg) {
		return nil, false
	}
	quant, ok := set.GPUQuant()
	if !ok {
		return nil, false
	}
	wp := weak.Make(set)
	if v, ok := s.gpuMirrors.Load(wp); ok {
		m := v.(*gpuMirror)
		return m, m.db == db && m.key == key && m.current(set)
	}
	if v, ok := s.gpuMirrorRT.refusals.Load(wp); ok && n < 2*v.(int) {
		return nil, false
	}
	s.gpuMirrorStart(c, wp, set, quant, db, key)
	return nil, false
}

// current reports whether m holds every change of set. The caller holds at
// least the read lock.
func (m *gpuMirror) current(set *vectorset.Set) bool {
	return m.state.Load() == gpuMirrorCurrent && m.sentVersion.Load() == set.Version() &&
		m.log.Pending() == 0 && !m.log.Overflowed()
}

// gpuMirrorStart registers a new mirror of set on connection c and starts its
// sender, unless another VSIM got there first. The caller holds the read
// lock.
func (s *Server) gpuMirrorStart(c *gpuConn, wp weak.Pointer[vectorset.Set], set *vectorset.Set, quant gpuproto.Quant, db int, key string) {
	rt := &s.gpuMirrorRT
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.stopped {
		return
	}
	m := &gpuMirror{
		id: rt.ids.Add(1), db: db, key: key, set: wp, conn: c,
		log:   vectorset.NewChangeLog(int(gpuMirrorMaxPending.Load())),
		quant: quant, dim: set.Dim(), capacity: set.Slots(), size: set.Len(),
		done: make(chan struct{}),
	}
	m.state.Store(gpuMirrorUploading)
	if _, loaded := s.gpuMirrors.LoadOrStore(wp, m); loaded {
		return
	}
	s.gpuMirrorCount.Add(1)
	rt.wg.Add(1)
	go s.gpuMirrorRun(m)
}

// stop ends the mirror: its sender returns and the set's log is removed, if
// it is still m's. It is idempotent and does not wait.
func (m *gpuMirror) stop() {
	m.stopOnce.Do(func() {
		m.mu.Lock()
		m.stopped = true
		if set := m.set.Value(); set != nil && set.ChangeLog() == m.log {
			set.SetChangeLog(nil)
		}
		m.mu.Unlock()
		close(m.done)
	})
}

// gpuMirrorRemove stops m and takes it out of the map, and out of
// gpuMirrorCount when it was still there.
func (s *Server) gpuMirrorRemove(m *gpuMirror) {
	m.stop()
	if s.gpuMirrors.CompareAndDelete(m.set, m) {
		s.gpuMirrorCount.Add(-1)
	}
}

// gpuMirrorsDisconnected is the client's disconnect hook: the helper lost
// every mirror of the connection that ended, so they are removed (their
// senders exit), and refusals are forgotten, since a new helper may have
// room.
func (s *Server) gpuMirrorsDisconnected() {
	cur := s.gpu.cur.Load()
	s.gpuMirrors.Range(func(_, v any) bool {
		if m := v.(*gpuMirror); m.conn != cur {
			s.gpuMirrorRemove(m)
		}
		return true
	})
	s.gpuMirrorRT.refusals.Clear()
}

// gpuMirrorRun is a mirror's sender: it creates the mirror on the helper,
// uploads the set and keeps the copy current until the mirror stops, then
// drops it on the helper.
func (s *Server) gpuMirrorRun(m *gpuMirror) {
	rt := &s.gpuMirrorRT
	defer rt.wg.Done()
	sendDrop := false
	defer func() {
		s.gpuMirrorRemove(m)
		if sendDrop && rt.ctx.Err() == nil && s.gpu.cur.Load() == m.conn {
			_ = m.conn.enqueue(gpuproto.KindMirrorDrop, s.gpu.reqID.Add(1), &gpuproto.MirrorDrop{Mirror: m.id}) // best effort: the connection may be ending
		}
	}()
	ctx, cancel := context.WithTimeout(rt.ctx, gpuMirrorCreateTimeout)
	msg, err := m.conn.call(ctx, gpuproto.KindMirrorCreate, &gpuproto.MirrorCreate{
		Mirror: m.id, Quant: m.quant, Dim: uint32(m.dim), Capacity: uint32(m.capacity)})
	cancel()
	if err != nil {
		// A late MirrorAck may still create it.
		sendDrop = errors.Is(err, context.DeadlineExceeded)
		s.log.Debug("distcache-gpu mirror not created", "mirror", m.id, "err", err)
		return
	}
	if ack, ok := msg.(*gpuproto.MirrorAck); !ok || !ack.OK {
		reason := "unexpected reply"
		if ok {
			reason = ack.Reason
		} else if e, ok := msg.(*gpuproto.Error); ok {
			reason = e.Text
		}
		rt.refusals.Store(m.set, m.size)
		s.log.Info("distcache-gpu helper refused a vector set mirror; not offered again until the set doubles",
			"mirror", m.id, "elements", m.size, "dim", m.dim, "reason", reason)
		return
	}
	sendDrop = true
	var b gpuMirrorBufs
	b.put.Mirror, b.chunk.Mirror, b.free.Mirror = m.id, m.id, m.id
	if !s.gpuMirrorUpload(m, &b, true) {
		return
	}
	s.gpuMirrorKeep(m, &b)
}

// gpuMirrorUpload sends the whole set, chunk by chunk, each with the changes
// drained in the same locked step, then marks the mirror current. install
// puts the log on the set in the first step. It returns false when the
// mirror must end.
func (s *Server) gpuMirrorUpload(m *gpuMirror, b *gpuMirrorBufs, install bool) bool {
	s.gpuMirrorRT.uploads.Add(1)
	chunk := gpuMirrorChunk(m.quant, m.dim)
	var next uint32
	for {
		r := s.gpuMirrorStep(m, b, install, next, chunk)
		install = false
		if r.gone {
			return false
		}
		if r.overflowed {
			// Changes to slots already sent were lost: start again.
			m.state.Store(gpuMirrorStale)
			s.gpuMirrorRT.reuploads.Add(1)
			next = 0
			continue
		}
		if !s.gpuMirrorSendStep(m, b, r.copied > 0) {
			return false
		}
		if r.copied == 0 {
			m.sentVersion.Store(r.version)
			m.state.Store(gpuMirrorCurrent)
			return true
		}
		next += uint32(r.copied)
		if d := gpuMirrorTestStepPause.Load(); d > 0 && !s.gpuMirrorPause(m, time.Duration(d)) {
			return false
		}
	}
}

// gpuMirrorPause waits d, and returns false if the mirror stops or the
// server shuts down first.
func (s *Server) gpuMirrorPause(m *gpuMirror, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-m.done:
		return false
	case <-s.gpuMirrorRT.ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// gpuMirrorKeep sends the set's changes every gpuMirrorDrainEvery while there
// are any, and uploads the set again after an overflow, until the mirror
// stops.
func (s *Server) gpuMirrorKeep(m *gpuMirror, b *gpuMirrorBufs) {
	ctx := s.gpuMirrorRT.ctx
	t := time.NewTicker(gpuMirrorDrainEvery)
	defer t.Stop()
	for {
		select {
		case <-m.done:
			return
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if m.log.Pending() == 0 && !m.log.Overflowed() {
			continue
		}
		r := s.gpuMirrorStep(m, b, false, 0, 0)
		if r.gone {
			return
		}
		if r.overflowed {
			m.state.Store(gpuMirrorStale)
			s.gpuMirrorRT.reuploads.Add(1)
			if !s.gpuMirrorUpload(m, b, false) {
				return
			}
			continue
		}
		if !s.gpuMirrorSendStep(m, b, false) {
			return
		}
		m.sentVersion.Store(r.version)
	}
}

// gpuMirrorStep is the locked part of an upload or update step: under the
// key's shard read lock it checks the key still holds the set, installs the
// log when install is set, drains it into b.put and b.free and, when chunk
// is positive and the log had not overflowed, copies up to chunk slots from
// first into b.chunk.
func (s *Server) gpuMirrorStep(m *gpuMirror, b *gpuMirrorBufs, install bool, first uint32, chunk int) (r gpuMirrorStepResult) {
	ks := s.keyspace
	i := ks.ShardOf(m.key)
	ks.LockShard(i, false)
	defer ks.UnlockShard(i, false)
	set := s.gpuMirrorHolds(m)
	if set == nil {
		r.gone = true
		return r
	}
	if install {
		m.mu.Lock()
		stopped := m.stopped
		if !stopped {
			set.SetChangeLog(m.log)
		}
		m.mu.Unlock()
		if stopped {
			r.gone = true
			return r
		}
	}
	r.version, r.overflowed = m.log.Drain(set, &b.put, &b.free)
	if !r.overflowed && chunk > 0 {
		r.copied = set.CopySlots(first, chunk, &b.chunk)
	}
	return r
}

// gpuMirrorHolds returns m's set when (db, key) still holds it, unexpired,
// and nil otherwise. The caller holds the key's shard lock.
func (s *Server) gpuMirrorHolds(m *gpuMirror) *vectorset.Set {
	set := m.set.Value()
	if set == nil {
		return nil
	}
	db := storage.DB{KS: s.keyspace, Idx: m.db, Now: s.Now().UnixMilli()}
	e := db.Peek(m.key)
	if e == nil || db.IsExpired(e) {
		return nil
	}
	if v, ok := e.Value.(*vectorset.Set); !ok || v != set {
		return nil
	}
	return set
}

// gpuMirrorSendStep sends what a step drained, MirrorFree then MirrorPut,
// then the copied chunk when withChunk is set. It returns false when the
// mirror must end.
func (s *Server) gpuMirrorSendStep(m *gpuMirror, b *gpuMirrorBufs, withChunk bool) bool {
	rt := &s.gpuMirrorRT
	rt.sendMu.Lock()
	defer rt.sendMu.Unlock()
	if s.gpuMirrorSendFree(m, &b.free) != nil || s.gpuMirrorSendPut(m, &b.put) != nil {
		return false
	}
	return !withChunk || s.gpuMirrorSendPut(m, &b.chunk) == nil
}

// gpuMirrorSendFree sends f in frames of at most gpuMirrorFrameBytes.
// rt.sendMu is held.
func (s *Server) gpuMirrorSendFree(m *gpuMirror, f *gpuproto.MirrorFree) error {
	per := (gpuMirrorFrameBytes - gpuFrameHeader - 16) / 4
	for i := 0; i < len(f.Slots); i += per {
		part := gpuproto.MirrorFree{Mirror: m.id, Slots: f.Slots[i:min(len(f.Slots), i+per)]}
		if err := s.gpuMirrorEnqueue(m, gpuproto.KindMirrorFree, &part); err != nil {
			return err
		}
	}
	return nil
}

// gpuMirrorSendPut sends p in frames of at most gpuMirrorFrameBytes.
// rt.sendMu is held.
func (s *Server) gpuMirrorSendPut(m *gpuMirror, p *gpuproto.MirrorPut) error {
	n := len(p.Slots)
	if n == 0 {
		return nil
	}
	vb := len(p.Vecs) / n
	q8 := len(p.Ranges) > 0
	per := max(1, (gpuMirrorFrameBytes-gpuFrameHeader-32)/gpuMirrorSlotBytes(vb, q8))
	for i := 0; i < n; i += per {
		j := min(n, i+per)
		part := gpuproto.MirrorPut{Mirror: m.id, Slots: p.Slots[i:j], Live: p.Live[i:j], Vecs: p.Vecs[i*vb : j*vb]}
		if q8 {
			part.Ranges = p.Ranges[i:j]
		}
		if err := s.gpuMirrorEnqueue(m, gpuproto.KindMirrorPut, &part); err != nil {
			return err
		}
	}
	return nil
}

// gpuMirrorEnqueue queues one frame of m on its connection once the unsent
// bytes leave room under gpuMirrorQueueBudget, waiting outside every shard
// lock. rt.sendMu is held.
func (s *Server) gpuMirrorEnqueue(m *gpuMirror, kind gpuproto.Kind, msg interface{ AppendTo([]byte) []byte }) error {
	ctx := s.gpuMirrorRT.ctx
	size := gpuFrameLen(msg)
	for {
		select {
		case <-m.done:
			return errGPUMirrorStopped
		case <-ctx.Done():
			return errGPUMirrorStopped
		default:
		}
		n, closed := m.conn.unsent()
		if closed {
			return errGPUDisconnected
		}
		if n == 0 || n+size <= gpuMirrorQueueBudget {
			return m.conn.enqueue(kind, s.gpu.reqID.Add(1), msg)
		}
		t := time.NewTimer(gpuMirrorQueueWait)
		select {
		case <-m.done:
		case <-ctx.Done():
		case <-t.C:
		}
		t.Stop()
	}
}

// gpuMirrorSlotBytes is the MirrorPut size of one slot whose vector takes vb
// bytes: its index, live flag, vector and, for Q8, range.
func gpuMirrorSlotBytes(vb int, q8 bool) int {
	n := 4 + 1 + vb
	if q8 {
		n += 4
	}
	return n
}

// gpuMirrorChunk returns the slots one upload step copies for a set of quant
// and dim: gpuMirrorChunkSlots, fewer when they would pass
// gpuMirrorChunkBytes, or the test override.
func gpuMirrorChunk(quant gpuproto.Quant, dim int) int {
	if n := gpuMirrorTestChunk.Load(); n > 0 {
		return int(n)
	}
	vb := dim
	if quant == gpuproto.QuantF32 {
		vb = 4 * dim
	}
	per := gpuMirrorSlotBytes(vb, quant == gpuproto.QuantQ8)
	return max(1, min(gpuMirrorChunkSlots, gpuMirrorChunkBytes/per))
}

// gpuMirrorSweep stops, every gpuMirrorSweepEvery, the mirrors whose key no
// longer holds their set (deleted, renamed, overwritten, flushed, expired or
// collected), and forgets refusals of collected sets, until shutdown.
func (s *Server) gpuMirrorSweep() {
	rt := &s.gpuMirrorRT
	defer rt.wg.Done()
	t := time.NewTicker(gpuMirrorSweepEvery)
	defer t.Stop()
	for {
		select {
		case <-rt.ctx.Done():
			return
		case <-t.C:
		}
		s.gpuMirrors.Range(func(_, v any) bool {
			m := v.(*gpuMirror)
			ks := s.keyspace
			i := ks.ShardOf(m.key)
			ks.LockShard(i, false)
			held := s.gpuMirrorHolds(m) != nil
			ks.UnlockShard(i, false)
			if !held {
				m.stop() // the sender drops it on the helper and removes it
			}
			return true
		})
		rt.refusals.Range(func(k, _ any) bool {
			if k.(weak.Pointer[vectorset.Set]).Value() == nil {
				rt.refusals.Delete(k)
			}
			return true
		})
	}
}
