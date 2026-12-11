// Serialized form of a vector set: the whole HNSW graph, so a load does not
// rebuild it. The layout, all integers little-endian:
//
//	header := ver:u8 dim:u32 count:u32 quant:u8 m:u32 flags:u8 entry:u32 projIn:u32 lastID:u64
//	node   := nameLen:u32 name [attr] vector id:u64 l2:f32 qrange:f32 level:u8 layer{level+1}
//	attr   := attrLen+1:u32 bytes   (0 = no attribute; present only with flagAttrs)
//	layer  := num:u32 max:u32 worstIdx:u32 worstDist:f32 link:u32{num}
//
// Nodes are written in slot order and links refer to nodes by their position
// in that order (ordinal), so the form is canonical: a clone or a decoded
// copy encodes to the same bytes. A replica builds its own graph from the
// replicated VADDs with its own random levels, so DEBUG DIGEST hashes a
// graph-free form instead (WriteDigest).

package vectorset

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/maphash"
	"io"
	"math"
	"slices"

	"github.com/rabbicse/distcache/src/internal/ds"
)

const (
	encVersion = 1
	headerSize = 1 + 4 + 4 + 1 + 4 + 1 + 4 + 4 + 8
	// nodeFixed is a node's size without name, attribute, vector and layers.
	nodeFixed = 4 + 8 + 4 + 4 + 1
	// layerFixed is a layer's size without its links.
	layerFixed = 16
	flagAttrs  = 1
	noEntry    = math.MaxUint32
)

// ErrCorrupt is returned for an encoded vector set that does not decode to
// a valid set.
var ErrCorrupt = errors.New("vectorset: corrupt encoding")

// corrupt wraps ErrCorrupt with a reason.
func corrupt(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrCorrupt, fmt.Sprintf(format, args...))
}

// EncodedSize returns the exact length of WriteEncoded's output.
func (s *Set) EncodedSize() int64 {
	g := &s.g
	n := int64(g.count)
	size := int64(headerSize) + n*int64(nodeFixed+g.vecBytes()) + s.nameBytes +
		g.totalLayers*layerFixed + g.totalLinks*4
	if s.numAttrs > 0 {
		size += n*4 + s.attrBytes
	}
	return size
}

// ordinals returns the slot to ordinal map, or nil when there is no free
// slot and ordinals equal slots.
func (g *graph) ordinals() []uint32 {
	if len(g.free) == 0 {
		return nil
	}
	ord := make([]uint32, len(g.nodes))
	next := uint32(0)
	for i := range g.nodes {
		if g.nodes[i].live {
			ord[i] = next
			next++
		}
	}
	return ord
}

// WriteEncoded implements storage.ModuleValue.
func (s *Set) WriteEncoded(w io.Writer) error {
	g := &s.g
	bw := bufio.NewWriterSize(w, 64<<10)
	ord := g.ordinals()
	ordOf := func(slot uint32) uint32 {
		if ord == nil {
			return slot
		}
		return ord[slot]
	}
	le := binary.LittleEndian
	var flags byte
	if s.numAttrs > 0 {
		flags |= flagAttrs
	}
	entry := uint32(noEntry)
	if g.entry >= 0 {
		entry = ordOf(uint32(g.entry))
	}
	b := make([]byte, 0, 64<<10)
	b = append(b, encVersion)
	b = le.AppendUint32(b, uint32(g.dim))
	b = le.AppendUint32(b, uint32(g.count))
	b = append(b, byte(g.quant))
	b = le.AppendUint32(b, uint32(g.m))
	b = append(b, flags)
	b = le.AppendUint32(b, entry)
	b = le.AppendUint32(b, uint32(s.projIn))
	b = le.AppendUint64(b, g.lastID)
	for slot := range g.nodes {
		n := &g.nodes[slot]
		if !n.live {
			continue
		}
		b = le.AppendUint32(b, uint32(len(n.name)))
		if len(n.name) > 32<<10 {
			if _, err := bw.Write(b); err != nil {
				return err
			}
			if _, err := bw.WriteString(n.name); err != nil {
				return err
			}
			b = b[:0]
		} else {
			b = append(b, n.name...)
		}
		if flags&flagAttrs != 0 {
			if n.hasAttr {
				b = le.AppendUint32(b, uint32(len(n.attr))+1)
				if _, err := bw.Write(b); err != nil {
					return err
				}
				if _, err := bw.WriteString(n.attr); err != nil {
					return err
				}
				b = b[:0]
			} else {
				b = le.AppendUint32(b, 0)
			}
		}
		b = g.appendVector(b, uint32(slot))
		b = le.AppendUint64(b, n.id)
		b = le.AppendUint32(b, math.Float32bits(n.l2))
		b = le.AppendUint32(b, math.Float32bits(n.qrange))
		b = append(b, n.level)
		for lc := range n.layers {
			ly := &n.layers[lc]
			b = le.AppendUint32(b, uint32(len(ly.links)))
			b = le.AppendUint32(b, ly.max)
			b = le.AppendUint32(b, ly.worstIdx)
			b = le.AppendUint32(b, math.Float32bits(ly.worstDist))
			for _, t := range ly.links {
				b = le.AppendUint32(b, ordOf(t))
			}
		}
		if len(b) >= 32<<10 {
			if _, err := bw.Write(b); err != nil {
				return err
			}
			b = b[:0]
		}
	}
	if _, err := bw.Write(b); err != nil {
		return err
	}
	return bw.Flush()
}

// reader reads the encoded form, tracking the bytes left so no length read
// from the input is trusted beyond what the input still holds.
type reader struct {
	r    io.Reader
	left int64
	buf  [8]byte
	err  error
}

// need fails unless k more bytes remain.
func (r *reader) need(k int64) bool {
	if r.err != nil {
		return false
	}
	if k < 0 || k > r.left {
		r.err = corrupt("truncated")
		return false
	}
	return true
}

// read fills p.
func (r *reader) read(p []byte) {
	if !r.need(int64(len(p))) {
		clear(p)
		return
	}
	if _, err := io.ReadFull(r.r, p); err != nil {
		r.err = corrupt("short read: %v", err)
		clear(p)
		return
	}
	r.left -= int64(len(p))
}

func (r *reader) u8() byte {
	r.read(r.buf[:1])
	return r.buf[0]
}

func (r *reader) u32() uint32 {
	r.read(r.buf[:4])
	return binary.LittleEndian.Uint32(r.buf[:4])
}

func (r *reader) u64() uint64 {
	r.read(r.buf[:8])
	return binary.LittleEndian.Uint64(r.buf[:8])
}

func (r *reader) f32() float32 { return math.Float32frombits(r.u32()) }

// str reads k bytes as a string.
func (r *reader) str(k uint32) string {
	if !r.need(int64(k)) {
		return ""
	}
	// Read in chunks, so a length the stream does not back (a snapshot
	// declares its own n) costs no more than the bytes that arrive.
	const chunk = 1 << 20
	p := make([]byte, 0, min(int(k), chunk))
	for len(p) < int(k) && r.err == nil {
		m := min(int(k)-len(p), chunk)
		p = slices.Grow(p, m)
		r.read(p[len(p) : len(p)+m])
		p = p[:len(p)+m]
	}
	return string(p)
}

// Decode parses the output of WriteEncoded, n bytes from r, validating every
// field and the graph's invariants (links in range, reciprocal, no
// duplicates), since the input may be an untrusted RESTORE payload.
func Decode(rd io.Reader, n int64) (*Set, error) {
	r := &reader{r: bufio.NewReaderSize(rd, 64<<10), left: n}
	if v := r.u8(); r.err == nil && v != encVersion {
		return nil, corrupt("unknown version %d", v)
	}
	dim := r.u32()
	count := r.u32()
	quant := Quant(r.u8())
	m := r.u32()
	flags := r.u8()
	entry := r.u32()
	projIn := r.u32()
	lastID := r.u64()
	if r.err != nil {
		return nil, r.err
	}
	switch {
	case dim < 1 || dim > MaxDim:
		return nil, corrupt("dimension %d", dim)
	case quant > QuantBin:
		return nil, corrupt("quantization %d", quant)
	case m < MinM || m > MaxM:
		return nil, corrupt("M %d", m)
	case flags&^flagAttrs != 0:
		return nil, corrupt("flags %#x", flags)
	case projIn != 0 && (projIn < dim || projIn > MaxDim || !ProjectionAllowed(int(projIn), int(dim))):
		return nil, corrupt("projection input %d", projIn)
	case (count == 0) != (entry == noEntry):
		return nil, corrupt("entry point")
	}
	s := New(int(dim), quant, int(m), int(projIn))
	g := &s.g
	vb := g.vecBytes()
	perNode := int64(nodeFixed + vb + layerFixed)
	if int64(count) > (n-headerSize)/perNode {
		return nil, corrupt("count %d too large for %d bytes", count, n)
	}
	// count is checked against n, but n itself is only what a snapshot
	// declares: grow the arrays as nodes arrive instead of sizing them
	// from count.
	s.names = make(map[string]uint32, min(count, 1024))
	vec := make([]byte, vb)
	maxLvl := -1
	var maxID uint64
	for slot := range int(count) {
		g.allocSlot()
		nd := &g.nodes[slot]
		nd.name = r.str(r.u32())
		if flags&flagAttrs != 0 {
			if a := r.u32(); a != 0 {
				nd.attr, nd.hasAttr = r.str(a-1), true
				s.numAttrs++
				s.attrBytes += int64(len(nd.attr))
			}
		}
		r.read(vec)
		if err := g.loadVector(uint32(slot), vec); err != nil {
			return nil, err
		}
		nd.id = r.u64()
		nd.l2 = r.f32()
		nd.qrange = r.f32()
		nd.level = r.u8()
		if r.err != nil {
			return nil, r.err
		}
		if quant != QuantQ8 && nd.qrange != 0 {
			return nil, corrupt("node %d range", slot)
		}
		if nd.level >= maxLevel {
			return nil, corrupt("node %d level %d", slot, nd.level)
		}
		if _, dup := s.names[nd.name]; dup {
			return nil, corrupt("duplicate element")
		}
		s.names[nd.name] = uint32(slot)
		s.nameBytes += int64(len(nd.name))
		nd.live = true
		maxLvl = max(maxLvl, int(nd.level))
		maxID = max(maxID, nd.id)
		nd.layers = make([]layer, int(nd.level)+1)
		for lc := range nd.layers {
			ly := &nd.layers[lc]
			num, mx, worst := r.u32(), r.u32(), r.u32()
			ly.max, ly.worstIdx, ly.worstDist = mx, worst, r.f32()
			if r.err != nil {
				return nil, r.err
			}
			if mx < g.baseLinks(lc) || mx > g.linkLimit(lc) || num > mx ||
				(num == 0 && worst != 0) || (num > 0 && worst >= num) {
				return nil, corrupt("node %d layer %d header", slot, lc)
			}
			if !r.need(int64(num) * 4) {
				return nil, r.err
			}
			ly.links = make([]uint32, num)
			for i := range ly.links {
				ly.links[i] = r.u32()
			}
			g.totalLinks += int64(num)
			g.linkCap += int64(mx)
		}
		g.totalLayers += int64(len(nd.layers))
	}
	if r.err != nil {
		return nil, r.err
	}
	if r.left != 0 {
		return nil, corrupt("%d trailing bytes", r.left)
	}
	if count > 0 {
		if entry >= count || int(g.nodes[entry].level) != maxLvl {
			return nil, corrupt("entry point")
		}
		g.entry, g.maxLevel = int32(entry), maxLvl
	}
	if (s.numAttrs > 0) != (flags&flagAttrs != 0) {
		return nil, corrupt("attribute flag")
	}
	if lastID < maxID {
		return nil, corrupt("last id")
	}
	g.lastID = lastID
	g.count = int(count)
	if err := g.checkLinks(); err != nil {
		return nil, err
	}
	s.lex = ds.NewZSet()
	for i := range g.nodes {
		s.lex.Add(g.nodes[i].name, 0)
	}
	return s, nil
}

// loadVector stores an encoded vector into slot. Any float is accepted:
// VADD ... VALUES takes "inf", and a NaN distance only misorders a search.
func (g *graph) loadVector(slot uint32, p []byte) error {
	lo := int(slot) * g.stride
	le := binary.LittleEndian
	switch g.quant {
	case QuantNone:
		for j := range g.dim {
			g.f32[lo+j] = math.Float32frombits(le.Uint32(p[4*j:]))
		}
	case QuantQ8:
		for j := range g.dim {
			g.q8[lo+j] = int8(p[j])
		}
	case QuantBin:
		for j := range g.stride {
			g.bin[lo+j] = le.Uint64(p[8*j:])
		}
		if rem := g.dim % 64; rem != 0 && g.bin[lo+g.stride-1]>>rem != 0 {
			return corrupt("vector padding")
		}
	}
	return nil
}

// checkLinks validates the decoded links: each in range, not to itself, to
// a node that has the layer, not repeated within a layer, and matched by a
// link back. Reciprocity is checked with a salted hash of every directed
// link XORed together: the links of a reciprocal graph cancel out.
func (g *graph) checkLinks() error {
	seed := maphash.MakeSeed()
	var acc uint64
	var key [12]byte
	stamp := make([]uint32, len(g.nodes))
	for s := range g.nodes {
		for lc := range g.nodes[s].layers {
			tag := uint32(s*maxLevel+lc) + 1
			for _, t := range g.nodes[s].layers[lc].links {
				if int(t) >= len(g.nodes) || int(t) == s || int(g.nodes[t].level) < lc {
					return corrupt("link %d -> %d at layer %d", s, t, lc)
				}
				if stamp[t] == tag {
					return corrupt("repeated link %d -> %d", s, t)
				}
				stamp[t] = tag
				a, b := uint32(s), t
				if a > b {
					a, b = b, a
				}
				binary.LittleEndian.PutUint32(key[0:], a)
				binary.LittleEndian.PutUint32(key[4:], b)
				binary.LittleEndian.PutUint32(key[8:], uint32(lc))
				acc ^= maphash.Bytes(seed, key[:])
			}
		}
	}
	if acc != 0 {
		return corrupt("links not reciprocal")
	}
	return nil
}

// WriteDigest writes the set's content for DEBUG DIGEST: the parameters,
// then every element in name order with its stored vector, norm, Q8 range
// and attribute.
// The graph is left out because a replica builds a different one.
func (s *Set) WriteDigest(w io.Writer) error {
	bw := bufio.NewWriter(w)
	le := binary.LittleEndian
	b := make([]byte, 0, 256)
	b = le.AppendUint32(b, uint32(s.g.dim))
	b = le.AppendUint32(b, uint32(s.g.count))
	b = append(b, byte(s.g.quant))
	b = le.AppendUint32(b, uint32(s.g.m))
	b = le.AppendUint32(b, uint32(s.projIn))
	if _, err := bw.Write(b); err != nil {
		return err
	}
	var err error
	s.Range(&ds.LexRange{Min: ds.LexBound{Inf: -1}, Max: ds.LexBound{Inf: 1}}, func(name string) bool {
		slot := s.names[name]
		n := &s.g.nodes[slot]
		b = le.AppendUint32(b[:0], uint32(len(name)))
		b = append(b, name...)
		b = s.g.appendVector(b, slot)
		// The norm and Q8 range are part of what VEMB returns.
		b = le.AppendUint32(b, math.Float32bits(n.l2))
		b = le.AppendUint32(b, math.Float32bits(n.qrange))
		if n.hasAttr {
			b = le.AppendUint32(b, uint32(len(n.attr))+1)
			b = append(b, n.attr...)
		} else {
			b = le.AppendUint32(b, 0)
		}
		_, err = bw.Write(b)
		return err == nil
	})
	if err != nil {
		return err
	}
	return bw.Flush()
}
