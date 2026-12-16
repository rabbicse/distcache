// Registration of the vector set as a storage module type, and the
// ModuleValue methods that are not about the encoding (codec.go).

package vectorset

import (
	"io"
	"unsafe"

	"github.com/rabbicse/distcache/src/internal/storage"
)

// Type is the vector set's module data type: TYPE reports "vectorset", the
// name Redis registers.
var Type = &storage.ModuleType{
	Tag:          storage.TagVectorSet,
	Name:         "vectorset",
	Display:      "Vector set",
	InfoCommand:  "VINFO",
	CountCommand: "VCARD",
	Decode:       decodeValue,
	// Redis registers no copy callback, so COPY refuses vector sets.
}

// decodeValue adapts Decode to storage.ModuleType.Decode without turning a
// nil *Set into a non-nil interface.
func decodeValue(r io.Reader, n int64) (storage.ModuleValue, error) {
	s, err := Decode(r, n)
	if err != nil {
		return nil, err
	}
	return s, nil
}

func init() { storage.RegisterModuleType(Type) }

// ModuleType implements storage.ModuleValue.
func (s *Set) ModuleType() *storage.ModuleType { return Type }

// Per-item overheads of MemUsage, in bytes.
const (
	setOverhead   = int64(unsafe.Sizeof(Set{})) + 128
	nodeSize      = int64(unsafe.Sizeof(node{}))
	layerSize     = int64(unsafe.Sizeof(layer{}))
	mapEntrySize  = 48 // map slot: string header, uint32, control byte, load factor
	sliceOverhead = 24
)

// MemUsage implements storage.ModuleValue in O(1) from counters kept up to
// date by every write.
func (s *Set) MemUsage() int64 {
	g := &s.g
	vec := int64(cap(g.f32))*4 + int64(cap(g.q8)) + int64(cap(g.bin))*8
	return setOverhead + int64(cap(g.nodes))*nodeSize + vec + int64(cap(g.free))*4 +
		g.totalLayers*layerSize + g.linkCap*4 + int64(g.count)*sliceOverhead +
		s.nameBytes + s.attrBytes + int64(g.count)*mapEntrySize + s.lex.Bytes()
}

// CloneModule implements storage.ModuleValue.
func (s *Set) CloneModule() storage.ModuleValue { return s.Clone() }

// Clone returns a deep copy sharing no mutable memory with s. Strings are
// immutable and shared; the layers and links of all nodes are copied into
// two arenas, so the copy costs a handful of allocations however large the
// set is. The copy keeps the uid and version but has no change log.
func (s *Set) Clone() *Set {
	c := Set{
		g: s.g, projIn: s.projIn, uid: s.uid, version: s.version,
		numAttrs: s.numAttrs, nameBytes: s.nameBytes, attrBytes: s.attrBytes,
	}
	g := &c.g
	g.f32 = cloneSlice(s.g.f32)
	g.q8 = cloneSlice(s.g.q8)
	g.bin = cloneSlice(s.g.bin)
	g.free = cloneSlice(s.g.free)
	g.nodes = cloneSlice(s.g.nodes)
	layers := make([]layer, 0, s.g.totalLayers)
	links := make([]uint32, 0, s.g.linkCap)
	for i := range g.nodes {
		n := &g.nodes[i]
		if !n.live {
			continue
		}
		start := len(layers)
		for _, ly := range n.layers {
			lo := len(links)
			links = append(links, ly.links...)
			links = links[:lo+int(ly.max)]
			ly.links = links[lo : lo+len(ly.links) : lo+int(ly.max)]
			layers = append(layers, ly)
		}
		n.layers = layers[start:len(layers):len(layers)]
	}
	c.names = make(map[string]uint32, len(s.names))
	for k, v := range s.names {
		c.names[k] = v
	}
	c.lex = s.lex.Clone()
	return &c
}

// cloneSlice copies a slice keeping nil as nil.
func cloneSlice[T any](p []T) []T {
	if p == nil {
		return nil
	}
	return append(make([]T, 0, len(p)), p...)
}
