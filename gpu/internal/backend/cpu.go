// This file is the pure-Go CPU backend: a brute-force exact search over
// flat arrays, split across goroutines. It is the reference the CUDA backend
// is tested against and what CI runs.

package backend

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"slices"
	"sync"

	"github.com/rabbicse/distcache/src/gpuproto"
)

// cpuBackend is the Backend that runs on the host CPU.
type cpuBackend struct {
	threads int
}

// NewCPU returns the CPU backend, searching with the given number of
// goroutines (at least 1).
func NewCPU(threads int) Backend {
	return &cpuBackend{threads: max(threads, 1)}
}

// Name implements Backend.
func (b *cpuBackend) Name() string { return "cpu" }

// Device implements Backend. The CPU has no separate memory pool.
func (b *cpuBackend) Device() (string, uint16, uint64, uint64) { return "cpu", 0, 0, 0 }

// Alloc implements Backend.
func (b *cpuBackend) Alloc(q gpuproto.Quant, dim, capacity int) (Mirror, error) {
	if q != gpuproto.QuantQ8 && q != gpuproto.QuantF32 {
		return nil, fmt.Errorf("backend: unknown quantization %d", q)
	}
	if dim <= 0 || capacity < 0 {
		return nil, errors.New("backend: bad dimension or capacity")
	}
	m := &cpuMirror{threads: b.threads, quant: q, dim: dim}
	m.resize(capacity)
	return m, nil
}

// cpuMirror is a Mirror held in host memory. Vector components are decoded
// once at Put time, into q8 or f32 by quantization.
type cpuMirror struct {
	threads int
	quant   gpuproto.Quant
	dim     int

	mu     sync.RWMutex
	live   []bool
	q8     []int8
	f32    []float32
	ranges []float32
}

// resize grows the arrays to hold capacity slots. The caller holds mu or owns m.
func (m *cpuMirror) resize(capacity int) {
	m.live = slices.Grow(m.live, capacity-len(m.live))[:capacity]
	if m.quant == gpuproto.QuantQ8 {
		m.q8 = slices.Grow(m.q8, capacity*m.dim-len(m.q8))[:capacity*m.dim]
		m.ranges = slices.Grow(m.ranges, capacity-len(m.ranges))[:capacity]
	} else {
		m.f32 = slices.Grow(m.f32, capacity*m.dim-len(m.f32))[:capacity*m.dim]
	}
}

// Put implements Mirror.
func (m *cpuMirror) Put(p *gpuproto.MirrorPut) error {
	n := len(p.Slots)
	if len(p.Live) != n {
		return fmt.Errorf("backend: %d live flags for %d slots", len(p.Live), n)
	}
	if len(p.Vecs) != n*VecBytes(m.quant, m.dim) {
		return fmt.Errorf("backend: %d vector bytes for %d slots of dim %d", len(p.Vecs), n, m.dim)
	}
	if m.quant == gpuproto.QuantQ8 && len(p.Ranges) != n {
		return fmt.Errorf("backend: %d ranges for %d slots", len(p.Ranges), n)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if n > 0 {
		hi := slices.Max(p.Slots)
		if c := GrownCapacity(len(m.live), hi); c != len(m.live) {
			m.resize(c)
		}
	}
	d := m.dim
	for i, s := range p.Slots {
		m.live[s] = p.Live[i]
		if m.quant == gpuproto.QuantQ8 {
			dst := m.q8[int(s)*d : (int(s)+1)*d]
			for j, b := range p.Vecs[i*d : (i+1)*d] {
				dst[j] = int8(b)
			}
			m.ranges[s] = p.Ranges[i]
		} else {
			dst := m.f32[int(s)*d : (int(s)+1)*d]
			src := p.Vecs[i*4*d:]
			for j := range dst {
				dst[j] = math.Float32frombits(binary.LittleEndian.Uint32(src[4*j:]))
			}
		}
	}
	return nil
}

// Free implements Mirror.
func (m *cpuMirror) Free(slots []uint32) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range slots {
		if int64(s) < int64(len(m.live)) {
			m.live[s] = false
		}
	}
	return nil
}

// Bytes implements Mirror.
func (m *cpuMirror) Bytes() uint64 {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return BytesFor(m.quant, m.dim, len(m.live))
}

// Release implements Mirror.
func (m *cpuMirror) Release() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.live, m.q8, m.f32, m.ranges = nil, nil, nil, nil
}

// hit is one candidate result.
type hit struct {
	slot uint32
	dist float32
}

// better reports whether a ranks ahead of b: nearer, then lower slot.
func better(a, b hit) bool {
	return a.dist < b.dist || (a.dist == b.dist && a.slot < b.slot)
}

// topK keeps the k best hits seen, as a heap with the worst on top.
type topK struct {
	k int
	h []hit
}

// add offers a hit to the heap.
func (t *topK) add(x hit) {
	if len(t.h) < t.k {
		t.h = append(t.h, x)
		for i := len(t.h) - 1; i > 0; {
			p := (i - 1) / 2
			if !better(t.h[p], t.h[i]) {
				break
			}
			t.h[p], t.h[i] = t.h[i], t.h[p]
			i = p
		}
		return
	}
	if !better(x, t.h[0]) {
		return
	}
	t.h[0] = x
	for i := 0; ; {
		l, r, w := 2*i+1, 2*i+2, i
		if l < len(t.h) && better(t.h[w], t.h[l]) {
			w = l
		}
		if r < len(t.h) && better(t.h[w], t.h[r]) {
			w = r
		}
		if w == i {
			return
		}
		t.h[i], t.h[w] = t.h[w], t.h[i]
		i = w
	}
}

// Search implements Mirror.
func (m *cpuMirror) Search(queries [][]byte, qranges []float32, k int) ([][]uint32, [][]float32, error) {
	nq := len(queries)
	if m.quant == gpuproto.QuantQ8 && len(qranges) != nq {
		return nil, nil, fmt.Errorf("backend: %d query ranges for %d queries", len(qranges), nq)
	}
	vb := VecBytes(m.quant, m.dim)
	q8 := make([][]int8, nq)
	f32 := make([][]float32, nq)
	for i, q := range queries {
		if len(q) != vb {
			return nil, nil, fmt.Errorf("backend: query %d has %d bytes, want %d", i, len(q), vb)
		}
		if m.quant == gpuproto.QuantQ8 {
			q8[i] = make([]int8, m.dim)
			for j, b := range q {
				q8[i][j] = int8(b)
			}
		} else {
			f32[i] = make([]float32, m.dim)
			for j := range f32[i] {
				f32[i][j] = math.Float32frombits(binary.LittleEndian.Uint32(q[4*j:]))
			}
		}
	}
	slots := make([][]uint32, nq)
	dists := make([][]float32, nq)
	for i := range slots {
		slots[i], dists[i] = []uint32{}, []float32{}
	}
	if k <= 0 || nq == 0 {
		return slots, dists, nil
	}

	m.mu.RLock()
	defer m.mu.RUnlock()
	total := len(m.live)
	parts := min(m.threads, max(total, 1))
	heaps := make([][]topK, parts)
	var wg sync.WaitGroup
	for p := 0; p < parts; p++ {
		lo, hi := total*p/parts, total*(p+1)/parts
		heaps[p] = make([]topK, nq)
		for i := range heaps[p] {
			heaps[p][i].k = k
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			m.scan(lo, hi, q8, f32, qranges, heaps[p])
		}()
	}
	wg.Wait()

	for i := 0; i < nq; i++ {
		var all []hit
		for p := 0; p < parts; p++ {
			all = append(all, heaps[p][i].h...)
		}
		slices.SortFunc(all, func(a, b hit) int {
			switch {
			case better(a, b):
				return -1
			case better(b, a):
				return 1
			}
			return 0
		})
		if len(all) > k {
			all = all[:k]
		}
		for _, h := range all {
			slots[i] = append(slots[i], h.slot)
			dists[i] = append(dists[i], h.dist)
		}
	}
	return slots, dists, nil
}

// scan feeds the live slots in [lo, hi) to the per-query heaps.
func (m *cpuMirror) scan(lo, hi int, q8 [][]int8, f32 [][]float32, qranges []float32, heaps []topK) {
	d := m.dim
	for s := lo; s < hi; s++ {
		if !m.live[s] {
			continue
		}
		if m.quant == gpuproto.QuantQ8 {
			v := m.q8[s*d : (s+1)*d]
			for i := range heaps {
				heaps[i].add(hit{uint32(s), gpuproto.DistQ8(q8[i], v, qranges[i], m.ranges[s])})
			}
		} else {
			v := m.f32[s*d : (s+1)*d]
			for i := range heaps {
				heaps[i].add(hit{uint32(s), gpuproto.DistF32(f32[i], v)})
			}
		}
	}
}
