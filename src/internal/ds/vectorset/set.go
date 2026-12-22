// Package vectorset implements the vector set, the data type of Redis 8's
// V* commands: named float vectors in an HNSW graph for approximate nearest
// neighbour search by cosine similarity, with optional per-element JSON
// attributes that VSIM ... FILTER expressions test.
//
// This file holds the Set type and its operations; hnsw.go is the graph,
// expr.go and json.go the FILTER language, codec.go the serialized form and
// module.go the registration as a storage module type.

package vectorset

import (
	"math"
	"math/bits"
	"sync/atomic"

	"github.com/rabbicse/distcache/src/internal/ds"
)

// Default search parameters of VSIM and VADD (vset.c).
const (
	// DefaultCount is the number of VSIM results without COUNT.
	DefaultCount = 10
	// DefaultSearchEF is VSIM's exploration factor without EF.
	DefaultSearchEF = 100
	// DefaultBuildEF is VADD's exploration factor without EF.
	DefaultBuildEF = 200
	// MaxEF bounds the EF options.
	MaxEF = 1000000
)

// nextUID numbers sets as Redis's VectorSetTypeNextId does; VINFO reports
// the number as vset-uid.
var nextUID atomic.Uint64

// Set is a vector set. Methods must be called with the key's shard lock:
// read methods may run concurrently with each other, never with a write.
type Set struct {
	g      graph
	names  map[string]uint32 // element name to slot
	lex    *ds.ZSet          // names in byte order, all scores 0 (VRANGE)
	projIn int               // input dimension of the REDUCE projection, 0 without
	uid    uint64

	// version is raised by every change of a stored vector or slot (under
	// the write lock); log, when set, records those changes for the GPU
	// mirror. log is atomic because the server installs it under the read
	// lock.
	version uint64
	log     atomic.Pointer[ChangeLog]

	numAttrs  int   // elements with an attribute
	nameBytes int64 // sum of name lengths
	attrBytes int64 // sum of attribute lengths
}

// New returns an empty set of dim-dimensional vectors (after projection)
// with quantization q and M links per node. projIn, when not 0, is the
// dimension of the vectors VADD and VSIM take, which a fixed random
// projection reduces to dim.
func New(dim int, q Quant, m int, projIn int) *Set {
	return &Set{
		g:      newGraph(dim, q, m),
		names:  make(map[string]uint32),
		lex:    ds.NewZSet(),
		projIn: projIn,
		uid:    nextUID.Add(1) - 1,
	}
}

// Dim returns the dimension of the stored vectors.
func (s *Set) Dim() int { return s.g.dim }

// ProjInput returns the input dimension of the projection, 0 without one.
func (s *Set) ProjInput() int { return s.projIn }

// Quant returns the set's quantization.
func (s *Set) Quant() Quant { return s.g.quant }

// M returns the set's M.
func (s *Set) M() int { return s.g.m }

// Len returns the number of elements.
func (s *Set) Len() int { return s.g.count }

// Has reports whether name is an element.
func (s *Set) Has(name string) bool {
	_, ok := s.names[name]
	return ok
}

// Project reduces an input vector to the set's dimension with the
// projection created by REDUCE: row i of the matrix is a Hadamard sign
// pattern scaled by 1/sqrt(input dimension) (createProjectionMatrix). The
// matrix is a function of the two dimensions only, so it is computed on the
// fly instead of stored. vec must have ProjInput components.
func (s *Set) Project(vec []float32) []float32 {
	return project(vec, s.projIn, s.g.dim)
}

// MaxProjection bounds the size of a REDUCE projection, input dimension
// times output dimension: every VADD and VSIM on the set pays that many
// multiply-adds. Redis has no bound (it allocates the matrix); 1<<26 keeps
// one projection to tens of milliseconds and allows 65536 -> 1024.
const MaxProjection = 1 << 26

// ProjectionAllowed reports whether a projection from in to out dimensions
// is within MaxProjection.
func ProjectionAllowed(in, out int) bool { return int64(in)*int64(out) <= MaxProjection }

// project applies the in x out Hadamard projection to vec.
func project(vec []float32, in, out int) []float32 {
	scale := float32(1.0 / math.Sqrt(float64(in)))
	res := make([]float32, out)
	for i := range out {
		var sum float32
		for j, v := range vec[:in] {
			w := scale
			if bits.OnesCount32(uint32(i)&uint32(j))&1 != 0 {
				w = -scale
			}
			sum += float32(w * v)
		}
		res[i] = sum
	}
	return res
}

// Add inserts name with vector vec (of the set's dimension, already
// projected) and reports whether it is new. An existing element gets the new
// vector and is relinked; its attribute stays unless attr is not nil, when an
// empty *attr removes it. A new element takes *attr as its attribute when
// attr is not nil, even an empty one, as Redis does.
func (s *Set) Add(name string, vec []float32, ef int, attr *string) bool {
	if slot, ok := s.names[name]; ok {
		old := s.g.nodes[slot]
		s.g.remove(slot)
		ns := s.g.insert(vec, ef)
		s.changed(slot, true, ns, true)
		n := &s.g.nodes[ns]
		n.name, n.attr, n.hasAttr = old.name, old.attr, old.hasAttr
		s.names[name] = ns
		if attr != nil {
			s.clearAttr(n)
			if *attr != "" {
				s.storeAttr(n, *attr)
			}
		}
		return false
	}
	slot := s.g.insert(vec, ef)
	s.changed(0, false, slot, true)
	s.register(slot, name, attr)
	return true
}

// register names the new node at slot.
func (s *Set) register(slot uint32, name string, attr *string) {
	n := &s.g.nodes[slot]
	n.name = name
	s.names[name] = slot
	s.lex.Add(name, 0)
	s.nameBytes += int64(len(name))
	if attr != nil {
		s.storeAttr(n, *attr)
	}
}

// storeAttr gives n the attribute a.
func (s *Set) storeAttr(n *node, a string) {
	n.attr, n.hasAttr = a, true
	s.numAttrs++
	s.attrBytes += int64(len(a))
}

// clearAttr removes n's attribute, if any.
func (s *Set) clearAttr(n *node) {
	if n.hasAttr {
		s.numAttrs--
		s.attrBytes -= int64(len(n.attr))
	}
	n.attr, n.hasAttr = "", false
}

// Remove deletes name and reports whether it was there.
func (s *Set) Remove(name string) bool {
	slot, ok := s.names[name]
	if !ok {
		return false
	}
	s.clearAttr(&s.g.nodes[slot])
	s.g.remove(slot)
	s.changed(slot, true, 0, false)
	delete(s.names, name)
	s.lex.Rem(name)
	s.nameBytes -= int64(len(name))
	return true
}

// SetAttr sets name's attribute, or removes it when a is empty, and reports
// whether name exists.
func (s *Set) SetAttr(name, a string) bool {
	slot, ok := s.names[name]
	if !ok {
		return false
	}
	n := &s.g.nodes[slot]
	s.clearAttr(n)
	if a != "" {
		s.storeAttr(n, a)
	}
	return true
}

// Attr returns name's attribute and whether it has one.
func (s *Set) Attr(name string) (string, bool) {
	slot, ok := s.names[name]
	if !ok || !s.g.nodes[slot].hasAttr {
		return "", false
	}
	return s.g.nodes[slot].attr, true
}

// Vector returns the approximate vector of name as VEMB shows it:
// dequantized and scaled back by the norm it had before normalisation.
func (s *Set) Vector(name string) ([]float32, bool) {
	slot, ok := s.names[name]
	if !ok {
		return nil, false
	}
	return s.g.vector(slot), true
}

// RawVector is the stored form of an element for VEMB RAW.
type RawVector struct {
	Quant  Quant
	Data   []byte  // the quantized vector, little-endian for f32
	L2     float32 // norm before normalisation
	QRange float32 // Q8 range; reported only for Q8
}

// Raw returns name's stored vector.
func (s *Set) Raw(name string) (RawVector, bool) {
	slot, ok := s.names[name]
	if !ok {
		return RawVector{}, false
	}
	n := &s.g.nodes[slot]
	r := RawVector{Quant: s.g.quant, L2: n.l2, QRange: n.qrange}
	r.Data = make([]byte, 0, s.g.vecBytes())
	r.Data = s.g.appendVector(r.Data, slot)
	return r, true
}

// Result is a VSIM match.
type Result struct {
	Name    string
	Dist    float32 // cosine distance, 0 to 2
	Attr    string
	HasAttr bool
}

// SearchOptions are VSIM's search parameters.
type SearchOptions struct {
	Count    int      // results wanted (>0)
	EF       int      // exploration factor, 0 for the default
	Filter   *Filter  // only elements whose attribute matches
	FilterEF int      // candidates expanded with a filter, 0 = unbounded
	Truth    bool     // linear scan instead of the graph
	Epsilon  *float32 // stop once distance/2 exceeds it
}

// Search returns the elements most similar to vec (of the set's dimension,
// already projected), nearest first, as VSIM_execute does.
func (s *Set) Search(vec []float32, o SearchOptions) []Result {
	ef := o.EF
	if ef == 0 {
		ef = DefaultSearchEF
	}
	ef = max(ef, o.Count)
	ef = min(ef, s.g.count)
	var filter func(uint32) bool
	if o.Filter != nil {
		filter = func(slot uint32) bool {
			n := &s.g.nodes[slot]
			return n.hasAttr && o.Filter.Match(n.attr)
		}
	}
	var found []cand
	if o.Truth {
		found = s.g.groundTruth(vec, ef, filter)
	} else {
		found = s.g.search(vec, ef, filter, uint32(o.FilterEF))
	}
	out := make([]Result, 0, min(len(found), o.Count))
	for _, c := range found {
		if len(out) >= o.Count {
			break
		}
		if o.Epsilon != nil && c.dist/2 > *o.Epsilon {
			break
		}
		n := &s.g.nodes[c.slot]
		out = append(out, Result{Name: n.name, Dist: c.dist, Attr: n.attr, HasAttr: n.hasAttr})
	}
	return out
}

// Link is a neighbour of an element with its similarity score.
type Link struct {
	Name  string
	Score float32 // 1 - distance/2
}

// Links returns name's neighbours per layer, highest layer first, as VLINKS
// shows them.
func (s *Set) Links(name string) ([][]Link, bool) {
	slot, ok := s.names[name]
	if !ok {
		return nil, false
	}
	n := &s.g.nodes[slot]
	out := make([][]Link, 0, len(n.layers))
	for lc := len(n.layers) - 1; lc >= 0; lc-- {
		ls := make([]Link, len(n.layers[lc].links))
		for i, t := range n.layers[lc].links {
			ls[i] = Link{Name: s.g.nodes[t].name, Score: 1 - s.g.distNodes(slot, t)/2}
		}
		out = append(out, ls)
	}
	return out, true
}

// RandomMember returns one element picked by a random walk of the graph;
// the set must not be empty.
func (s *Set) RandomMember() string { return s.g.nodes[s.g.randomNode()].name }

// RandomMembers returns count distinct elements (count at most Len): by
// repeated random walks when count is at most a fifth of the set, otherwise
// as a run of consecutive slots from a random one, like VRANDMEMBER.
func (s *Set) RandomMembers(count int) []string {
	out := make([]string, 0, count)
	if float64(count) <= float64(s.g.count)*0.2 {
		// The walk may reach fewer than count nodes (a graph of
		// duplicate vectors falls apart), so the attempts are bounded and
		// a slot scan from a random node fills what they miss. Redis
		// loops until it has count names, which can be forever.
		seen := make(map[uint32]struct{}, count)
		for tries := 10*count + 100; len(out) < count && tries > 0; tries-- {
			slot := s.g.randomNode()
			if _, dup := seen[slot]; dup {
				continue
			}
			seen[slot] = struct{}{}
			out = append(out, s.g.nodes[slot].name)
		}
		for slot := s.g.randomNode(); len(out) < count; {
			if _, dup := seen[slot]; !dup && s.g.nodes[slot].live {
				seen[slot] = struct{}{}
				out = append(out, s.g.nodes[slot].name)
			}
			if slot++; int(slot) == len(s.g.nodes) {
				slot = 0
			}
		}
		return out
	}
	slot := int(s.g.randomNode())
	for len(out) < count {
		if s.g.nodes[slot].live {
			out = append(out, s.g.nodes[slot].name)
		}
		slot++
		if slot == len(s.g.nodes) {
			slot = 0
		}
	}
	return out
}

// Range calls fn for the elements in the lex range r, in byte order, until
// fn returns false.
func (s *Set) Range(r *ds.LexRange, fn func(name string) bool) {
	for z := s.lex.FirstInLex(r); z != nil; z = z.Next() {
		if !r.Contains(z.Member) || !fn(z.Member) {
			return
		}
	}
}

// Info is what VINFO reports.
type Info struct {
	Quant      Quant
	M          int
	Dim        int
	ProjInput  int
	Size       int
	MaxLevel   int
	Attributes int
	UID        uint64
	MaxNodeUID uint64
}

// Info returns the set's VINFO fields.
func (s *Set) Info() Info {
	return Info{
		Quant: s.g.quant, M: s.g.m, Dim: s.g.dim, ProjInput: s.projIn,
		Size: s.g.count, MaxLevel: s.g.maxLevel, Attributes: s.numAttrs,
		UID: s.uid, MaxNodeUID: s.g.lastID,
	}
}
