// What the server needs to keep a copy ("mirror") of a vector set in the
// distcache-gpu helper and to answer VSIM from it: the set's version, an
// optional change log that the write methods fill under the write lock,
// copying and draining slots into gpuproto messages, the query in the
// stored byte form, and turning the helper's (slot, distance) answer into
// results exactly as Search would.

package vectorset

import (
	"encoding/binary"
	"math"
	"sync"

	"github.com/rabbicse/distcache/src/gpuproto"
)

// maxPending is the default bound of a ChangeLog: the number of distinct
// slots it records before it overflows and the mirror must be uploaded
// again. 4096 Q8 vectors of dimension 768 drain into a 3 MB put.
const maxPending = 4096

// ChangeLog records the slots of a set whose stored vector changed since
// the last Drain: put slots hold a new vector, free slots none. Only the last
// change of a slot is kept, and the vector of a put is read at Drain time, so
// replaying the drained messages onto a mirror brings it to the set's state.
// It has its own mutex, so writers under the set's write lock and Drain under
// the read lock may run in any order.
type ChangeLog struct {
	mu         sync.Mutex
	limit      int
	ops        map[uint32]bool // slot -> true for put, false for free
	order      []uint32        // slots of ops in first-recorded order
	overflowed bool
}

// NewChangeLog returns an empty log bounded to limit slots, or to
// maxPending when limit is not positive.
func NewChangeLog(limit int) *ChangeLog {
	if limit <= 0 {
		limit = maxPending
	}
	return &ChangeLog{limit: limit, ops: make(map[uint32]bool)}
}

// record notes that slot was put (a new vector stored) or freed. Once the
// log holds limit slots, a new slot sets the overflow flag instead and
// nothing more is recorded until Drain.
func (l *ChangeLog) record(slot uint32, put bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.overflowed {
		return
	}
	if _, ok := l.ops[slot]; !ok {
		if len(l.order) >= l.limit {
			l.overflowed = true
			clear(l.ops)
			l.order = l.order[:0]
			return
		}
		l.order = append(l.order, slot)
	}
	l.ops[slot] = put
}

// Overflowed reports whether the log filled up since the last Drain.
func (l *ChangeLog) Overflowed() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.overflowed
}

// Pending returns the number of slots recorded since the last Drain.
func (l *ChangeLog) Pending() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.order)
}

// Drain moves the pending changes into put and free, replacing their slot
// lists (Mirror is left alone), reads the current vector and Q8 range of
// each put slot from s, empties the log and returns the version of s the
// messages bring a mirror to. When the log had overflowed, it fills nothing,
// clears the flag and returns overflowed true: the mirror must be uploaded
// again, and changes made from now on are recorded for after that upload.
// The caller holds at least the read lock of s.
func (l *ChangeLog) Drain(s *Set, put *gpuproto.MirrorPut, free *gpuproto.MirrorFree) (version uint64, overflowed bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	resetPut(put)
	free.Slots = free.Slots[:0]
	overflowed = l.overflowed
	if !overflowed {
		for _, slot := range l.order {
			if l.ops[slot] {
				s.appendSlot(put, slot)
			} else {
				free.Slots = append(free.Slots, slot)
			}
		}
	}
	clear(l.ops)
	l.order = l.order[:0]
	l.overflowed = false
	return s.version, overflowed
}

// UID returns the set's unique id, the vset-uid of VINFO.
func (s *Set) UID() uint64 { return s.uid }

// Version returns the set's version, raised by every change of a stored
// vector or of the slot that holds it. The caller holds at least the read
// lock.
func (s *Set) Version() uint64 { return s.version }

// SetChangeLog installs l as the set's change log, or removes it when l is
// nil. It may be called under the read lock only: the field is atomic.
func (s *Set) SetChangeLog(l *ChangeLog) { s.log.Store(l) }

// ChangeLog returns the installed change log, nil without one.
func (s *Set) ChangeLog() *ChangeLog { return s.log.Load() }

// changed raises the version and, when a change log is installed, records
// the slot freed (when freed) and then the slot put (when put). A slot freed
// and put again by one update ends up recorded as put.
func (s *Set) changed(freedSlot uint32, freed bool, putSlot uint32, put bool) {
	s.version++
	l := s.log.Load()
	if l == nil {
		return
	}
	if freed {
		l.record(freedSlot, false)
	}
	if put {
		l.record(putSlot, true)
	}
}

// Slots returns the number of slots, live or free: the capacity a mirror
// must have.
func (s *Set) Slots() int { return len(s.g.nodes) }

// GPUQuant returns the gpuproto format of the set's vectors, and false for
// BIN, which the helper does not support.
func (s *Set) GPUQuant() (gpuproto.Quant, bool) {
	switch s.g.quant {
	case QuantNone:
		return gpuproto.QuantF32, true
	case QuantQ8:
		return gpuproto.QuantQ8, true
	}
	return 0, false
}

// resetPut empties the slot lists of m, keeping their memory and Mirror.
func resetPut(m *gpuproto.MirrorPut) {
	m.Slots = m.Slots[:0]
	m.Live = m.Live[:0]
	m.Vecs = m.Vecs[:0]
	m.Ranges = m.Ranges[:0]
}

// appendSlot appends slot to m: its live flag, its stored vector and, for
// Q8, its range. A free slot is sent as a zero vector with range 0, so a
// copy does not depend on what an earlier element left in the slot.
func (s *Set) appendSlot(m *gpuproto.MirrorPut, slot uint32) {
	n := &s.g.nodes[slot]
	m.Slots = append(m.Slots, slot)
	m.Live = append(m.Live, n.live)
	if n.live {
		m.Vecs = s.g.appendVector(m.Vecs, slot)
	} else {
		m.Vecs = append(m.Vecs, make([]byte, s.g.vecBytes())...)
	}
	if s.g.quant == QuantQ8 {
		m.Ranges = append(m.Ranges, n.qrange)
	}
}

// CopySlots replaces the slot lists of m (Mirror is left alone) with slots
// first to first+n-1, as far as the set has them: live flags, stored vectors
// and Q8 ranges. It returns the number of slots copied, 0 past the end. The
// caller holds at least the read lock.
func (s *Set) CopySlots(first uint32, n int, m *gpuproto.MirrorPut) int {
	resetPut(m)
	end := min(int64(first)+int64(max(n, 0)), int64(len(s.g.nodes)))
	for slot := int64(first); slot < end; slot++ {
		s.appendSlot(m, uint32(slot))
	}
	return len(m.Slots)
}

// QueryVector returns vec (of the set's dimension, already projected)
// normalised and quantized exactly as a search prepares it, in the stored
// byte form (int8s for Q8, little-endian float32s otherwise), and its Q8
// range (0 for other quantizations).
func (s *Set) QueryVector(vec []float32) (data []byte, qrange float32) {
	q := s.g.query(vec)
	data = make([]byte, 0, s.g.vecBytes())
	switch s.g.quant {
	case QuantNone:
		for _, f := range q.f {
			data = binary.LittleEndian.AppendUint32(data, math.Float32bits(f))
		}
	case QuantQ8:
		for _, v := range q.q {
			data = append(data, byte(v))
		}
	case QuantBin:
		for _, w := range q.b {
			data = binary.LittleEndian.AppendUint64(data, w)
		}
	}
	return data, q.r
}

// ResultsFromSlots turns a nearest-first list of slots and their distances,
// as the helper answers a search, into the results Search would return,
// applying o.Count and o.Epsilon the same way. It returns false, for the
// caller to search on the CPU instead, when a slot is not live, the lists
// differ in length, or o has a filter, which the helper does not apply. The
// caller holds at least the read lock.
func (s *Set) ResultsFromSlots(slots []uint32, dists []float32, o SearchOptions) ([]Result, bool) {
	if len(slots) != len(dists) || o.Filter != nil {
		return nil, false
	}
	for _, slot := range slots {
		if int(slot) >= len(s.g.nodes) || !s.g.nodes[slot].live {
			return nil, false
		}
	}
	out := make([]Result, 0, min(len(slots), max(o.Count, 0)))
	for i, slot := range slots {
		if len(out) >= o.Count {
			break
		}
		if o.Epsilon != nil && dists[i]/2 > *o.Epsilon {
			break
		}
		n := &s.g.nodes[slot]
		out = append(out, Result{Name: n.name, Dist: dists[i], Attr: n.attr, HasAttr: n.hasAttr})
	}
	return out, true
}
