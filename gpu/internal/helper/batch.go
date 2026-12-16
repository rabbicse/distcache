// This file is the per-mirror worker: it applies one mirror's frames in the
// order they arrived and groups its searches into batches, flushed at
// BatchMax queries or BatchWait after the first, each run as one backend
// Search with the largest K and cut back to each query's own K.

package helper

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/rabbicse/distcache/gpu/internal/backend"
	"github.com/rabbicse/distcache/src/gpuproto"
)

// maxSlot is the highest slot a put may name; it matches the store's largest
// capacity so a bad slot cannot ask for an impossible allocation.
const maxSlot = 1<<31 - 1

// op is one frame queued for a mirror's worker.
type op struct {
	kind  gpuproto.Kind
	reqID uint64
	msg   gpuproto.Message
	at    time.Time // arrival time, for searches
}

// worker owns one mirror id on one connection.
type worker struct {
	c      *conn
	id     uint64
	wake   chan struct{} // signalled when queue gains an op
	queue  []op          // guarded by c.mu
	warned bool          // a failed write on this mirror was logged
}

// pending is a search admitted to the current batch.
type pending struct {
	reqID  uint64
	k      int
	query  []byte
	qrange float32
}

// enqueue hands o to the worker for mirror id, starting it if needed.
func (c *conn) enqueue(id uint64, o op) {
	c.mu.Lock()
	w := c.workers[id]
	if w == nil {
		w = &worker{c: c, id: id, wake: make(chan struct{}, 1)}
		c.workers[id] = w
		c.wg.Add(1)
		go w.run()
	}
	w.queue = append(w.queue, o)
	c.mu.Unlock()
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// take swaps the queue for spare and returns the ops that were waiting.
func (w *worker) take(spare []op) []op {
	w.c.mu.Lock()
	ops := w.queue
	w.queue = spare[:0]
	w.c.mu.Unlock()
	return ops
}

// idleExit retires the worker when nothing is queued and its mirror does not
// exist, so ids that were dropped or never created hold no goroutine.
func (w *worker) idleExit() bool {
	w.c.mu.Lock()
	defer w.c.mu.Unlock()
	if len(w.queue) != 0 {
		return false
	}
	if _, ok := w.c.h.st.Get(w.id); ok {
		return false
	}
	delete(w.c.workers, w.id)
	return true
}

// run applies queued ops until the connection ends. A search joins the
// batch; any other op flushes the batch first, so every search sees exactly
// the writes that arrived before it.
func (w *worker) run() {
	defer w.c.wg.Done()
	cfg := w.c.h.cfg
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	var (
		ops   []op
		batch []pending
		first time.Time // arrival of the batch's first search
	)
	for {
		ops = w.take(ops)
		for i := range ops {
			if w.c.stopped() {
				// Replaced or closing: what is left must not reach the store.
				return
			}
			o := &ops[i]
			if o.kind != gpuproto.KindSearch {
				if len(batch) > 0 {
					batch = w.flush(batch)
				}
				w.apply(o)
				continue
			}
			p, ok := w.admit(o)
			if !ok {
				continue
			}
			if len(batch) == 0 {
				first = o.at
			}
			batch = append(batch, p)
			if len(batch) >= cfg.BatchMax {
				batch = w.flush(batch)
			}
		}
		clear(ops)
		ops = ops[:0]
		if w.c.stopped() {
			return
		}

		if len(batch) > 0 {
			wait := cfg.BatchWait - time.Since(first)
			if wait <= 0 {
				batch = w.flush(batch)
				continue
			}
			timer.Reset(wait)
			select {
			case <-w.wake:
			case <-timer.C:
				batch = w.flush(batch)
			case <-w.c.quit:
				return
			}
			timer.Stop()
			continue
		}
		if w.idleExit() {
			return
		}
		select {
		case <-w.wake:
		case <-w.c.quit:
			return
		}
	}
}

// admit checks a search against the mirror. It answers the search at once
// and reports false when there is nothing to batch: no mirror, a query of the
// wrong length, or K 0.
func (w *worker) admit(o *op) (pending, bool) {
	s := o.msg.(*gpuproto.Search)
	_, q, dim, ok := w.c.h.st.Mirror(w.id)
	switch {
	case !ok:
		w.c.out.send(gpuproto.KindError, o.reqID, &gpuproto.Error{Code: gpuproto.ErrNoMirror, Text: "no mirror"})
		return pending{}, false
	case len(s.Query) != backend.VecBytes(q, dim):
		w.c.out.send(gpuproto.KindError, o.reqID, &gpuproto.Error{
			Code: gpuproto.ErrInternal,
			Text: fmt.Sprintf("query has %d bytes, want %d", len(s.Query), backend.VecBytes(q, dim)),
		})
		return pending{}, false
	case s.K == 0:
		w.c.out.send(gpuproto.KindResults, o.reqID, &gpuproto.Results{})
		return pending{}, false
	}
	return pending{reqID: o.reqID, k: int(min(s.K, maxSlot)), query: s.Query, qrange: s.QRange}, true
}

// flush runs the batch as one backend Search and replies to each query. It
// returns the batch emptied for reuse.
func (w *worker) flush(batch []pending) []pending {
	h := w.c.h
	m, _, _, ok := h.st.Mirror(w.id)
	if !ok {
		for _, p := range batch {
			w.c.out.send(gpuproto.KindError, p.reqID, &gpuproto.Error{Code: gpuproto.ErrNoMirror, Text: "no mirror"})
		}
		return clearBatch(batch)
	}
	queries := make([][]byte, len(batch))
	qranges := make([]float32, len(batch))
	k := 0
	for i, p := range batch {
		queries[i], qranges[i] = p.query, p.qrange
		k = max(k, p.k)
	}
	start := time.Now()
	slots, dists, err := m.Search(queries, qranges, k)
	took := time.Since(start)
	h.batches.Add(1)
	h.queries.Add(uint64(len(batch)))
	h.gpuNanos.Add(uint64(took.Nanoseconds()))
	if h.log.Enabled(context.Background(), slog.LevelDebug) {
		h.log.Debug("batch", "mirror", w.id, "queries", len(batch), "k", k, "took", took)
	}
	if err != nil {
		h.log.Warn("search failed", "mirror", w.id, "queries", len(batch), "err", err)
		for _, p := range batch {
			w.c.out.send(gpuproto.KindError, p.reqID, &gpuproto.Error{Code: gpuproto.ErrInternal, Text: "search failed"})
		}
		return clearBatch(batch)
	}
	for i, p := range batch {
		s, d := slots[i], dists[i]
		if len(s) > p.k {
			s, d = s[:p.k], d[:p.k]
		}
		w.c.out.send(gpuproto.KindResults, p.reqID, &gpuproto.Results{Slots: s, Dists: d})
	}
	return clearBatch(batch)
}

// clearBatch drops the batch's references to queries and empties it.
func clearBatch(batch []pending) []pending {
	clear(batch)
	return batch[:0]
}

// apply runs a create, put, free or drop. Puts and frees have no reply: one
// that fails drops the mirror, and the server learns of it from ErrNoMirror
// on its next search and uploads the set again.
func (w *worker) apply(o *op) {
	st := w.c.h.st
	switch m := o.msg.(type) {
	case *gpuproto.MirrorCreate:
		ack := &gpuproto.MirrorAck{Mirror: m.Mirror, OK: true}
		if err := st.Create(m.Mirror, m.Quant, m.Dim, m.Capacity); err != nil {
			ack.OK, ack.Reason = false, err.Error()
		} else {
			w.warned = false
		}
		w.c.out.send(gpuproto.KindMirrorAck, o.reqID, ack)
	case *gpuproto.MirrorPut:
		mir, q, dim, ok := st.Mirror(w.id)
		if !ok {
			return
		}
		err := checkPut(m, q, dim)
		if err == nil {
			err = mir.Put(m)
		}
		if err != nil {
			w.fail(mir, "put", err)
		}
	case *gpuproto.MirrorFree:
		mir, _, _, ok := st.Mirror(w.id)
		if !ok {
			return
		}
		if err := mir.Free(m.Slots); err != nil {
			w.fail(mir, "free", err)
		}
	case *gpuproto.MirrorDrop:
		st.Drop(w.id)
	}
}

// fail drops the mirror after a write it could not apply, logging the first
// failure of each mirror. It releases its own handle rather than dropping by
// id, so a mirror re-created under the same id is never the one dropped.
func (w *worker) fail(mir backend.Mirror, what string, err error) {
	if !w.warned {
		w.warned = true
		w.c.h.log.Warn("mirror write failed, dropping the mirror", "mirror", w.id, "op", what, "err", err)
	}
	mir.Release()
}

// checkPut validates a put's lengths and slots against the mirror's shape,
// which the frame decoder cannot know.
func checkPut(p *gpuproto.MirrorPut, q gpuproto.Quant, dim int) error {
	n := len(p.Slots)
	if len(p.Live) != n {
		return fmt.Errorf("%d live flags for %d slots", len(p.Live), n)
	}
	if want := n * backend.VecBytes(q, dim); len(p.Vecs) != want {
		return fmt.Errorf("%d vector bytes, want %d", len(p.Vecs), want)
	}
	wantRanges := 0
	if q == gpuproto.QuantQ8 {
		wantRanges = n
	}
	if len(p.Ranges) != wantRanges {
		return fmt.Errorf("%d ranges, want %d", len(p.Ranges), wantRanges)
	}
	for _, s := range p.Slots {
		if s > maxSlot {
			return fmt.Errorf("slot %d out of range", s)
		}
	}
	return nil
}
