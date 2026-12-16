//go:build cuda

// This file is the CUDA backend: mirrors live in device memory and searches
// run as the kernels in kernels.cu, reached through the plain C interface in
// kernels.h. It needs libdckernels.a, built by `make lib` in gpu/, and the
// CUDA runtime; it is only compiled with the cuda build tag.

package backend

/*
#cgo LDFLAGS: -L${SRCDIR} -ldckernels -L/usr/local/cuda/lib64 -lcudart_static -lstdc++ -lm -ldl -lpthread -lrt
#include <stdlib.h>
#include "kernels.h"
*/
import "C"

import (
	"errors"
	"fmt"
	"slices"
	"sync"
	"unsafe"

	"github.com/rabbicse/distcache/src/gpuproto"
)

// minCC is the lowest compute capability the kernels are built for (sm_52).
const minCC = 52

// maxK is the largest k the device search answers (DC_KMAX).
const maxK = int(C.DC_KMAX)

// cudaError turns a kernels.h return code into an error, or nil for 0.
func cudaError(rc C.int) error {
	if rc == 0 {
		return nil
	}
	return fmt.Errorf("cuda: %s (%d)", C.GoString(C.dc_error_string(rc)), int(rc))
}

// cudaBackend is the Backend on one CUDA device.
type cudaBackend struct {
	dev  int
	name string
	cc   uint16

	// smu serializes every use of scratch: Put, Free and Search. The GPU
	// runs one search's kernels across the whole device anyway.
	smu     sync.Mutex
	scratch *C.dc_scratch
}

// NewCUDA returns the CUDA backend on the given device. It returns an error,
// never panics, when there is no driver, no such device, or the device is
// older than compute capability 5.2.
func NewCUDA(device int) (Backend, error) {
	var n C.int
	if err := cudaError(C.dc_device_count(&n)); err != nil {
		return nil, fmt.Errorf("no CUDA device: %w", err)
	}
	if device < 0 || device >= int(n) {
		return nil, fmt.Errorf("cuda: device %d not present (%d devices)", device, int(n))
	}
	name, cc, _, _, err := deviceInfo(device)
	if err != nil {
		return nil, err
	}
	if cc < minCC {
		return nil, fmt.Errorf("cuda: device %d (%s) has compute capability %d.%d, need %d.%d or newer",
			device, name, cc/10, cc%10, minCC/10, minCC%10)
	}
	var scratch *C.dc_scratch
	if err := cudaError(C.dc_scratch_new(C.int(device), &scratch)); err != nil {
		return nil, err
	}
	return &cudaBackend{dev: device, name: name, cc: cc, scratch: scratch}, nil
}

// deviceInfo asks the runtime for device dev's name, compute capability
// (major*10 + minor) and memory.
func deviceInfo(dev int) (name string, cc uint16, total, free uint64, err error) {
	var buf [256]C.char
	var major, minor C.int
	var t, f C.uint64_t
	if err := cudaError(C.dc_device_info(C.int(dev), &buf[0], C.int(len(buf)), &major, &minor, &t, &f)); err != nil {
		return "", 0, 0, 0, err
	}
	return C.GoString(&buf[0]), uint16(major*10 + minor), uint64(t), uint64(f), nil
}

// Name implements Backend.
func (b *cudaBackend) Name() string { return "cuda" }

// Device implements Backend, with the memory figures from cudaMemGetInfo.
func (b *cudaBackend) Device() (string, uint16, uint64, uint64) {
	_, _, total, free, err := deviceInfo(b.dev)
	if err != nil {
		return b.name, b.cc, 0, 0
	}
	return b.name, b.cc, total, free
}

// Alloc implements Backend. A mirror that does not fit in device memory is
// an error.
func (b *cudaBackend) Alloc(q gpuproto.Quant, dim, capacity int) (Mirror, error) {
	if q != gpuproto.QuantQ8 && q != gpuproto.QuantF32 {
		return nil, fmt.Errorf("backend: unknown quantization %d", q)
	}
	if dim <= 0 || capacity < 0 {
		return nil, errors.New("backend: bad dimension or capacity")
	}
	var h *C.dc_mirror
	if err := cudaError(C.dc_mirror_new(C.int(b.dev), C.int(q), C.int(dim), C.uint64_t(capacity), &h)); err != nil {
		return nil, fmt.Errorf("backend: allocating %d bytes for %d slots: %w", BytesFor(q, dim, capacity), capacity, err)
	}
	return &cudaMirror{b: b, quant: q, dim: dim, h: h, live: make([]bool, capacity)}, nil
}

// cudaMirror is a Mirror in device memory. It keeps a host copy of the live
// flags, for the live count (which bounds k) and for frees.
type cudaMirror struct {
	b     *cudaBackend
	quant gpuproto.Quant
	dim   int

	// mu is held for reading by Search and for writing by everything that
	// changes the mirror, so Release waits for running searches.
	mu    sync.RWMutex
	h     *C.dc_mirror // nil after Release
	live  []bool       // one flag per slot; len is the capacity
	nlive int
}

// errReleased is returned by a mirror used after Release.
var errReleased = errors.New("backend: mirror released")

// Put implements Mirror.
func (m *cudaMirror) Put(p *gpuproto.MirrorPut) error {
	n := len(p.Slots)
	vb := VecBytes(m.quant, m.dim)
	if len(p.Live) != n {
		return fmt.Errorf("backend: %d live flags for %d slots", len(p.Live), n)
	}
	if len(p.Vecs) != n*vb {
		return fmt.Errorf("backend: %d vector bytes for %d slots of dim %d", len(p.Vecs), n, m.dim)
	}
	if m.quant == gpuproto.QuantQ8 && len(p.Ranges) != n {
		return fmt.Errorf("backend: %d ranges for %d slots", len(p.Ranges), n)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.h == nil {
		return errReleased
	}
	if n == 0 {
		return nil
	}
	if c := GrownCapacity(len(m.live), slices.Max(p.Slots)); c != len(m.live) {
		if err := cudaError(C.dc_mirror_grow(m.h, C.uint64_t(c))); err != nil {
			return fmt.Errorf("backend: growing to %d slots (%d bytes): %w", c, BytesFor(m.quant, m.dim, c), err)
		}
		m.live = slices.Grow(m.live, c-len(m.live))[:c]
	}

	// The device writes all slots at once, so a slot given twice keeps only
	// its last write, as a sequential Put would.
	slots, live, vecs, ranges := p.Slots, make([]uint8, n), p.Vecs, p.Ranges
	if last := lastWrites(p.Slots); last != nil {
		slots = make([]uint32, 0, len(last))
		live = make([]uint8, 0, len(last))
		vecs = make([]byte, 0, len(last)*vb)
		ranges = nil
		for _, i := range last {
			slots = append(slots, p.Slots[i])
			live = append(live, 0)
			vecs = append(vecs, p.Vecs[i*vb:(i+1)*vb]...)
			if m.quant == gpuproto.QuantQ8 {
				ranges = append(ranges, p.Ranges[i])
			}
		}
		for j, i := range last {
			if p.Live[i] {
				live[j] = 1
			}
		}
	} else {
		for i, l := range p.Live {
			if l {
				live[i] = 1
			}
		}
	}
	var rp *C.float
	if m.quant == gpuproto.QuantQ8 {
		rp = (*C.float)(unsafe.Pointer(&ranges[0]))
	}
	m.b.smu.Lock()
	rc := C.dc_mirror_put(m.h, m.b.scratch, (*C.uint32_t)(unsafe.Pointer(&slots[0])),
		(*C.uint8_t)(unsafe.Pointer(&live[0])), unsafe.Pointer(&vecs[0]), rp, C.int(len(slots)))
	m.b.smu.Unlock()
	if err := cudaError(rc); err != nil {
		return fmt.Errorf("backend: writing %d slots: %w", len(slots), err)
	}
	for i, s := range slots {
		now := live[i] == 1
		if m.live[s] != now {
			if now {
				m.nlive++
			} else {
				m.nlive--
			}
			m.live[s] = now
		}
	}
	return nil
}

// lastWrites returns, in order, the indexes of slots that are the last
// occurrence of their slot, or nil when no slot repeats.
func lastWrites(slots []uint32) []int {
	seen := make(map[uint32]int, len(slots))
	dup := false
	for i, s := range slots {
		if _, ok := seen[s]; ok {
			dup = true
		}
		seen[s] = i
	}
	if !dup {
		return nil
	}
	var last []int
	for i, s := range slots {
		if seen[s] == i {
			last = append(last, i)
		}
	}
	return last
}

// Free implements Mirror. Slots past the capacity are already not live.
func (m *cudaMirror) Free(slots []uint32) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.h == nil {
		return errReleased
	}
	var gone []uint32
	for _, s := range slots {
		if int64(s) < int64(len(m.live)) && m.live[s] {
			m.live[s] = false
			m.nlive--
			gone = append(gone, s)
		}
	}
	if len(gone) == 0 {
		return nil
	}
	m.b.smu.Lock()
	rc := C.dc_mirror_free_slots(m.h, m.b.scratch, (*C.uint32_t)(unsafe.Pointer(&gone[0])), C.int(len(gone)))
	m.b.smu.Unlock()
	if err := cudaError(rc); err != nil {
		// The device flags are unknown now; put the host copy back so the
		// live count never undercounts what the device may still hold.
		for _, s := range gone {
			m.live[s] = true
			m.nlive++
		}
		return fmt.Errorf("backend: freeing %d slots: %w", len(gone), err)
	}
	return nil
}

// Search implements Mirror.
func (m *cudaMirror) Search(queries [][]byte, qranges []float32, k int) ([][]uint32, [][]float32, error) {
	nq := len(queries)
	if m.quant == gpuproto.QuantQ8 && len(qranges) != nq {
		return nil, nil, fmt.Errorf("backend: %d query ranges for %d queries", len(qranges), nq)
	}
	vb := VecBytes(m.quant, m.dim)
	for i, q := range queries {
		if len(q) != vb {
			return nil, nil, fmt.Errorf("backend: query %d has %d bytes, want %d", i, len(q), vb)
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
	if m.h == nil {
		return nil, nil, errReleased
	}
	k = min(k, m.nlive)
	if k == 0 {
		return slots, dists, nil
	}
	if k > maxK {
		return nil, nil, fmt.Errorf("backend: k %d is above the CUDA limit %d", k, maxK)
	}
	flat := make([]byte, 0, nq*vb)
	for _, q := range queries {
		flat = append(flat, q...)
	}
	var qp *C.float
	if m.quant == gpuproto.QuantQ8 {
		qp = (*C.float)(unsafe.Pointer(&qranges[0]))
	}
	outSlots := make([]uint32, nq*k)
	outDists := make([]float32, nq*k)
	m.b.smu.Lock()
	rc := C.dc_search(m.h, m.b.scratch, unsafe.Pointer(&flat[0]), qp, C.int(nq), C.int(k),
		(*C.uint32_t)(unsafe.Pointer(&outSlots[0])), (*C.float)(unsafe.Pointer(&outDists[0])))
	m.b.smu.Unlock()
	if err := cudaError(rc); err != nil {
		return nil, nil, fmt.Errorf("backend: searching %d queries: %w", nq, err)
	}
	for i := range slots {
		slots[i] = outSlots[i*k : (i+1)*k : (i+1)*k]
		dists[i] = outDists[i*k : (i+1)*k : (i+1)*k]
	}
	return slots, dists, nil
}

// Bytes implements Mirror: the vectors, the Q8 ranges and the live flags at
// the current capacity, as BytesFor counts them.
func (m *cudaMirror) Bytes() uint64 {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return BytesFor(m.quant, m.dim, len(m.live))
}

// Release implements Mirror. It waits for searches in progress.
func (m *cudaMirror) Release() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.h != nil {
		C.dc_mirror_release(m.h)
		m.h = nil
	}
	m.live, m.nlive = nil, 0
}
