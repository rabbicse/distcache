// Package store holds the helper's mirrors by id and enforces the device
// memory budget: a mirror is refused when it would not fit, and a mirror that
// grows on a Put is checked against the same budget.
package store

import (
	"fmt"
	"slices"
	"sync"

	"github.com/rabbicse/distcache/gpu/internal/backend"
	"github.com/rabbicse/distcache/src/gpuproto"
)

// Store is the set of live mirrors and the bytes they hold.
type Store struct {
	b     backend.Backend
	limit uint64

	mu      sync.Mutex
	used    uint64
	mirrors map[uint64]*entry
}

// entry is one mirror and the bytes the store has reserved for it.
type entry struct {
	wmu      sync.Mutex // serializes Put and Free so reservations match the backend
	id       uint64
	s        *Store
	inner    backend.Mirror
	quant    gpuproto.Quant
	dim      int
	capacity int    // capacity the reservation covers
	reserved uint64 // bytes counted in Store.used
	dropped  bool
}

// New returns an empty store that allows at most limit bytes across mirrors.
// A limit of 0 means no limit.
func New(b backend.Backend, limit uint64) *Store {
	return &Store{b: b, limit: limit, mirrors: map[uint64]*entry{}}
}

// fits reports whether need more bytes fit next to used. The caller holds s.mu.
func (s *Store) fits(used, need uint64) bool {
	return s.limit == 0 || used+need <= s.limit
}

// Limit is the byte budget across mirrors; 0 means no limit.
func (s *Store) Limit() uint64 { return s.limit }

// Create allocates mirror id, or returns an error giving the reason it was
// refused: a duplicate id, a bad shape, the budget, or the backend failing.
func (s *Store) Create(id uint64, q gpuproto.Quant, dim, capacity uint32) error {
	if dim == 0 || dim > 1<<20 || capacity > 1<<31 {
		return fmt.Errorf("store: bad shape dim %d capacity %d", dim, capacity)
	}
	need := backend.BytesFor(q, int(dim), int(capacity))
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.mirrors[id]; ok {
		return fmt.Errorf("store: mirror %d exists", id)
	}
	if !s.fits(s.used, need) {
		return fmt.Errorf("store: memory budget exceeded: need %d bytes, %d used of %d", need, s.used, s.limit)
	}
	m, err := s.b.Alloc(q, int(dim), int(capacity))
	if err != nil {
		return err
	}
	s.mirrors[id] = &entry{id: id, s: s, inner: m, quant: q, dim: int(dim), capacity: int(capacity), reserved: need}
	s.used += need
	return nil
}

// Get returns mirror id. The result checks the budget when a Put grows it.
func (s *Store) Get(id uint64) (backend.Mirror, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.mirrors[id]
	if !ok {
		return nil, false
	}
	return e, true
}

// Mirror returns mirror id with its quantization and dimension, so a caller
// can validate frames against the shape before handing them to the backend.
func (s *Store) Mirror(id uint64) (m backend.Mirror, q gpuproto.Quant, dim int, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.mirrors[id]
	if !ok {
		return nil, 0, 0, false
	}
	return e, e.quant, e.dim, true
}

// Count is the number of live mirrors.
func (s *Store) Count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.mirrors)
}

// Drop releases mirror id, if it exists.
func (s *Store) Drop(id uint64) {
	s.mu.Lock()
	e, ok := s.mirrors[id]
	s.mu.Unlock()
	if ok {
		s.dropEntry(e)
	}
}

// dropEntry releases e only if it is still the mirror registered under its
// id, so a stale handle cannot drop a mirror re-created with the same id.
func (s *Store) dropEntry(e *entry) {
	s.mu.Lock()
	ok := s.mirrors[e.id] == e
	if ok {
		s.remove(e)
	}
	s.mu.Unlock()
	if ok {
		e.wmu.Lock()
		e.inner.Release()
		e.wmu.Unlock()
	}
}

// DropAll releases every mirror. Like dropEntry it takes each entry's write
// mutex first, so a Put still running from an older connection finishes
// before the backend memory goes away.
func (s *Store) DropAll() {
	s.mu.Lock()
	var gone []*entry
	for _, e := range s.mirrors {
		s.remove(e)
		gone = append(gone, e)
	}
	s.mu.Unlock()
	for _, e := range gone {
		e.wmu.Lock()
		e.inner.Release()
		e.wmu.Unlock()
	}
}

// remove forgets e and returns its bytes. The caller holds s.mu.
func (s *Store) remove(e *entry) {
	e.dropped = true
	s.used -= e.reserved
	e.reserved = 0
	delete(s.mirrors, e.id)
}

// Used is the bytes held by all mirrors.
func (s *Store) Used() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.used
}

// Put implements backend.Mirror, reserving the growth a slot past the
// capacity needs before the write and refusing it when over budget.
func (e *entry) Put(p *gpuproto.MirrorPut) error {
	e.wmu.Lock()
	defer e.wmu.Unlock()
	if len(p.Slots) > 0 {
		hi := slices.Max(p.Slots)
		s := e.s
		s.mu.Lock()
		if e.dropped {
			s.mu.Unlock()
			return fmt.Errorf("store: mirror %d dropped", e.id)
		}
		if c := backend.GrownCapacity(e.capacity, hi); c != e.capacity {
			need := backend.BytesFor(e.quant, e.dim, c)
			if !s.fits(s.used-e.reserved, need) {
				s.mu.Unlock()
				return fmt.Errorf("store: memory budget exceeded: growing mirror %d to %d slots needs %d bytes, %d used of %d", e.id, c, need, s.used, s.limit)
			}
			s.used += need - e.reserved
			e.reserved, e.capacity = need, c
		}
		s.mu.Unlock()
	}
	err := e.inner.Put(p)
	if err != nil {
		e.settle()
	}
	return err
}

// settle sets the reservation to what the backend actually holds, undoing a
// growth reserved for a Put the backend then rejected.
func (e *entry) settle() {
	got := e.inner.Bytes()
	s := e.s
	s.mu.Lock()
	defer s.mu.Unlock()
	if e.dropped || got >= e.reserved {
		return
	}
	s.used -= e.reserved - got
	e.reserved = got
	e.capacity = int(got / backend.BytesFor(e.quant, e.dim, 1))
}

// Free implements backend.Mirror.
func (e *entry) Free(slots []uint32) error {
	e.wmu.Lock()
	defer e.wmu.Unlock()
	return e.inner.Free(slots)
}

// Search implements backend.Mirror.
func (e *entry) Search(queries [][]byte, qranges []float32, k int) ([][]uint32, [][]float32, error) {
	return e.inner.Search(queries, qranges, k)
}

// Bytes implements backend.Mirror.
func (e *entry) Bytes() uint64 { return e.inner.Bytes() }

// Release implements backend.Mirror by dropping the mirror from its store.
func (e *entry) Release() { e.s.dropEntry(e) }
