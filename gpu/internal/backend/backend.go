// Package backend defines how the helper stores vector mirrors and answers
// exact top-k searches, and holds the pure-Go CPU implementation. A CUDA
// implementation lives behind a build tag elsewhere in this module.
package backend

import "github.com/rabbicse/distcache/src/gpuproto"

// Backend allocates mirrors on one device.
type Backend interface {
	// Name is the backend's short name, such as "cpu" or "cuda".
	Name() string
	// Device describes the device: its name, compute capability and memory.
	Device() (name string, cc uint16, memTotal, memFree uint64)
	// Alloc creates an empty mirror with room for capacity slots.
	Alloc(quant gpuproto.Quant, dim, capacity int) (Mirror, error)
}

// Mirror is the copy of one vector set on the device. Slots are explicit
// numbers chosen by the server. A slot that was never written, was written
// with Live false, or was freed is not live and never appears in results.
type Mirror interface {
	// Put writes vectors into the slots of m, growing the mirror (by
	// doubling) when a slot is past the capacity. It validates the message
	// against the mirror's dimension and quantization and returns an error
	// rather than panicking.
	Put(m *gpuproto.MirrorPut) error
	// Free marks slots not live. A slot past the capacity is already not live.
	Free(slots []uint32) error
	// Search answers one batch: for each query the k nearest live slots,
	// nearest first, ties by ascending slot, with distances as DistQ8 or
	// DistF32 compute them. A k above the live count returns every live slot.
	// qranges holds one range per query for Q8 and is ignored for F32.
	Search(queries [][]byte, qranges []float32, k int) ([][]uint32, [][]float32, error)
	// Bytes is the device memory the mirror holds at its current capacity.
	Bytes() uint64
	// Release frees the mirror's memory; it must not be used afterwards.
	Release()
}

// VecBytes is the stored size of one vector of the given quantization.
func VecBytes(q gpuproto.Quant, dim int) int {
	if q == gpuproto.QuantQ8 {
		return dim
	}
	return 4 * dim
}

// BytesFor is the memory a mirror of the given shape occupies: the vectors,
// plus a float32 range for Q8, plus one live flag per slot.
func BytesFor(q gpuproto.Quant, dim, capacity int) uint64 {
	per := VecBytes(q, dim) + 1
	if q == gpuproto.QuantQ8 {
		per += 4
	}
	return uint64(per) * uint64(capacity)
}

// GrownCapacity is the capacity a mirror of capacity cap has after a write to
// slot: cap doubled until slot fits, and cap itself when it already does.
func GrownCapacity(cap int, slot uint32) int {
	for uint64(slot) >= uint64(cap) {
		if cap == 0 {
			cap = 1
		} else {
			cap *= 2
		}
	}
	return cap
}
