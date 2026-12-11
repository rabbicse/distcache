// HNSW proximity graph of a vector set, written from the behaviour of Redis
// 8.4's modules/vector-sets/hnsw.c: vectors are L2-normalised on insert so
// cosine similarity is a dot product, optionally quantized per vector to
// int8 (Q8) or to one bit per component (BIN); links are always
// bidirectional; deletion removes a node for real and relinks the nodes that
// lost a neighbour.
//
// Nodes live in slots: per-slot metadata in nodes, vectors in one flat array
// of the quantization's element type, and links as slot numbers. A deleted
// node's slot is reused by the next insert. Floating point arithmetic follows
// the scalar C code operation by operation, with explicit float32
// conversions so the Go compiler cannot fuse a multiply and an add, so
// quantized vectors and the vectors VEMB returns match Redis's.

package vectorset

import (
	"encoding/binary"
	"math"
	"math/rand/v2"
	"slices"
)

// Limits and defaults of the graph (hnsw.h, hnsw.c, vset.c).
const (
	// DefaultM is the M a set gets without the M option.
	DefaultM = 16
	// MinM and MaxM bound the M option.
	MinM = 4
	MaxM = 4096
	// MaxDim is the largest vector dimension (VSET_MAX_VECTOR_DIM).
	MaxDim = 1 << 16
	// maxLevel is HNSW_MAX_LEVEL: node levels are 0 to maxLevel-1.
	maxLevel = 16
	// levelP is the probability of a node reaching the next level.
	levelP = 0.25
	// defaultEFC is the exploration factor of the searches that relink
	// nodes after a deletion.
	defaultEFC = 200
)

var inf32 = float32(math.Inf(1))

// Quant is a vector quantization.
type Quant uint8

// The quantizations, numbered as Redis stores them.
const (
	QuantNone Quant = 0 // full float32 vectors (NOQUANT)
	QuantQ8   Quant = 1 // int8 per component with a per-vector range (Q8)
	QuantBin  Quant = 2 // one sign bit per component (BIN)
)

// String returns the quantization's name as VINFO and VEMB RAW report it.
func (q Quant) String() string {
	switch q {
	case QuantNone:
		return "f32"
	case QuantQ8:
		return "int8"
	case QuantBin:
		return "bin"
	}
	return "unknown"
}

// layer is a node's neighbours at one level. len(links) is the number of
// links and max the most it may hold; cap(links) is at least max.
type layer struct {
	links     []uint32
	max       uint32
	worstIdx  uint32
	worstDist float32
}

// node is one element of the graph.
type node struct {
	id      uint64
	name    string
	attr    string
	hasAttr bool
	live    bool
	level   uint8
	l2      float32 // norm of the vector before normalisation
	qrange  float32 // Q8: largest absolute component
	layers  []layer
}

// graph is the HNSW index of a vector set.
type graph struct {
	dim, m int
	quant  Quant
	// stride is the number of elements of a vector in f32, q8 or bin.
	stride int
	f32    []float32
	q8     []int8
	bin    []uint64

	nodes    []node
	free     []uint32
	count    int
	entry    int32 // entry point slot, -1 when empty
	maxLevel int
	lastID   uint64

	// Counters kept for O(1) MemUsage and EncodedSize.
	totalLayers int64 // layers of live nodes
	totalLinks  int64 // links of live nodes
	linkCap     int64 // allocated link slots of live nodes
}

// newGraph returns an empty graph.
func newGraph(dim int, q Quant, m int) graph {
	g := graph{dim: dim, m: m, quant: q, entry: -1}
	switch q {
	case QuantNone, QuantQ8:
		g.stride = dim
	case QuantBin:
		g.stride = (dim + 63) / 64
	}
	return g
}

// vecBytes is the size of a stored vector (hnsw_quants_bytes).
func (g *graph) vecBytes() int {
	switch g.quant {
	case QuantNone:
		return g.dim * 4
	case QuantQ8:
		return g.dim
	}
	return g.stride * 8
}

// view is a vector as the distance functions take it: the slice of the
// set's quantization, and the Q8 range.
type view struct {
	f []float32
	q []int8
	b []uint64
	r float32
}

// view returns the stored vector of slot.
func (g *graph) view(s uint32) view {
	lo, hi := int(s)*g.stride, int(s+1)*g.stride
	switch g.quant {
	case QuantNone:
		return view{f: g.f32[lo:hi]}
	case QuantQ8:
		return view{q: g.q8[lo:hi], r: g.nodes[s].qrange}
	}
	return view{b: g.bin[lo:hi]}
}

// distance returns the cosine distance (0 identical to 2 opposite) of two
// vectors of the graph's quantization (hnsw_distance).
func (g *graph) distance(a, b view) float32 {
	switch g.quant {
	case QuantNone:
		return distF32(a.f, b.f)
	case QuantQ8:
		return distQ8(a.q, b.q, a.r, b.r)
	}
	return distBin(a.b, b.b, g.dim)
}

// distNodes is the distance between two nodes.
func (g *graph) distNodes(a, b uint32) float32 { return g.distance(g.view(a), g.view(b)) }

// distF32 is 1 minus the dot product, summed in two accumulators of four
// products like vectors_distance_float's scalar path.
func distF32(x, y []float32) float32 {
	var d0, d1 float32
	n := len(x)
	y = y[:n]
	i := 0
	for ; i+7 < n; i += 8 {
		d0 += float32(float32(float32(x[i]*y[i])+float32(x[i+1]*y[i+1]))+float32(x[i+2]*y[i+2])) + float32(x[i+3]*y[i+3])
		d1 += float32(float32(float32(x[i+4]*y[i+4])+float32(x[i+5]*y[i+5]))+float32(x[i+6]*y[i+6])) + float32(x[i+7]*y[i+7])
	}
	for ; i < n; i++ {
		d0 += float32(x[i] * y[i])
	}
	return 1 - (d0 + d1)
}

// distQ8 is the distance of two Q8 vectors, clamped to [0, 2]; a zero
// vector is at distance 1 from anything.
func distQ8(x, y []int8, ra, rb float32) float32 {
	if ra == 0 || rb == 0 {
		return 1
	}
	scale := float32(ra/127) * float32(rb/127)
	d := 1 - float32(float32(dotQ8(x, y))*scale)
	if d < 0 {
		return 0
	}
	if d > 2 {
		return 2
	}
	return d
}

// distBin is twice the fraction of differing sign bits.
func distBin(x, y []uint64, dim int) float32 {
	var opposite uint32
	for j := range x {
		opposite += uint32(popcount(x[j] ^ y[j]))
	}
	return float32(float32(opposite)*2) / float32(uint32(dim))
}

// popcount counts set bits.
func popcount(x uint64) int {
	x = x - ((x >> 1) & 0x5555555555555555)
	x = (x & 0x3333333333333333) + ((x >> 2) & 0x3333333333333333)
	x = (x + (x >> 4)) & 0x0F0F0F0F0F0F0F0F
	return int((x * 0x0101010101010101) >> 56)
}

// normalize divides x by its L2 norm in place and returns the norm, or 0
// for a zero vector, which is left as it is (hnsw_normalize_vector).
func normalize(x []float32) float32 {
	var l2 float32
	n := len(x)
	i := 0
	for ; i+3 < n; i += 4 {
		l2 += float32(float32(float32(x[i]*x[i])+float32(x[i+1]*x[i+1]))+float32(x[i+2]*x[i+2])) + float32(x[i+3]*x[i+3])
	}
	for ; i < n; i++ {
		l2 += float32(x[i] * x[i])
	}
	if l2 == 0 {
		return 0
	}
	l2 = float32(math.Sqrt(float64(l2)))
	for i := range x {
		x[i] /= l2
	}
	return l2
}

// quantizeQ8 maps src to [-127, 127] by its largest absolute component and
// returns that component (quantize_to_q8).
func quantizeQ8(src []float32, dst []int8) float32 {
	var maxAbs float32
	for _, v := range src {
		if v > maxAbs {
			maxAbs = v
		}
		if -v > maxAbs {
			maxAbs = -v
		}
	}
	if maxAbs == 0 {
		clear(dst)
		return 0
	}
	scale := 127 / maxAbs
	for j, v := range src {
		dst[j] = int8(int32(math.Round(float64(float32(v * scale)))))
	}
	return maxAbs
}

// quantizeBin keeps the sign of each component (quantize_to_bin).
func quantizeBin(src []float32, dst []uint64) {
	clear(dst)
	for j, v := range src {
		if v > 0 {
			dst[j/64] |= 1 << (j & 63)
		}
	}
}

// query is a vector prepared for searching: normalised and quantized like
// the stored ones (hnsw_init_tmp_node).
func (g *graph) query(vec []float32) view {
	x := slices.Clone(vec)
	normalize(x)
	switch g.quant {
	case QuantQ8:
		q := make([]int8, g.dim)
		r := quantizeQ8(x, q)
		return view{q: q, r: r}
	case QuantBin:
		b := make([]uint64, g.stride)
		quantizeBin(x, b)
		return view{b: b}
	}
	return view{f: x}
}

// vector returns the approximate original vector of slot: dequantized and
// multiplied back by its norm (hnsw_get_node_vector).
func (g *graph) vector(s uint32) []float32 {
	out := make([]float32, g.dim)
	v, n := g.view(s), &g.nodes[s]
	switch g.quant {
	case QuantNone:
		copy(out, v.f)
	case QuantQ8:
		for j, q := range v.q {
			out[j] = float32(float32(q)*n.qrange) / 127
		}
	case QuantBin:
		for j := range out {
			if v.b[j/64]&(1<<(j&63)) != 0 {
				out[j] = 1
			} else {
				out[j] = -1
			}
		}
		return out
	}
	for j := range out {
		out[j] *= n.l2
	}
	return out
}

// randomLevel draws a node level: each level up with probability levelP.
func randomLevel() int {
	level := 0
	for rand.Float64() < levelP && level < maxLevel-1 {
		level++
	}
	return level
}

// baseLinks is the number of links a fresh node may hold at a level: 2M at
// level 0, M above.
func (g *graph) baseLinks(level int) uint32 {
	if level == 0 {
		return uint32(2 * g.m)
	}
	return uint32(g.m)
}

// linkLimit is how far select's last resort may grow a node's links at a
// level: 3M at level 0, 2M above.
func (g *graph) linkLimit(level int) uint32 {
	if level == 0 {
		return uint32(3 * g.m)
	}
	return uint32(2 * g.m)
}

// allocSlot returns a free slot, growing the arrays when there is none.
func (g *graph) allocSlot() uint32 {
	if n := len(g.free); n > 0 {
		s := g.free[n-1]
		g.free = g.free[:n-1]
		return s
	}
	s := uint32(len(g.nodes))
	g.nodes = append(g.nodes, node{})
	switch g.quant {
	case QuantNone:
		g.f32 = slices.Grow(g.f32, g.stride)[:len(g.f32)+g.stride]
	case QuantQ8:
		g.q8 = slices.Grow(g.q8, g.stride)[:len(g.q8)+g.stride]
	case QuantBin:
		g.bin = slices.Grow(g.bin, g.stride)[:len(g.bin)+g.stride]
	}
	return s
}

// initLayers gives the node at s level+1 empty layers of the base size,
// carved from one allocation.
func (g *graph) initLayers(s uint32, level int) {
	total := 0
	for l := 0; l <= level; l++ {
		total += int(g.baseLinks(l))
	}
	buf := make([]uint32, total)
	ls := make([]layer, level+1)
	off := 0
	for l := range ls {
		m := int(g.baseLinks(l))
		ls[l] = layer{links: buf[off : off : off+m], max: uint32(m)}
		off += m
	}
	g.nodes[s].layers = ls
	g.totalLayers += int64(level + 1)
	g.linkCap += int64(total)
}

// newNode stores vec (len dim, not yet normalised) in a fresh slot with a
// new id and returns the slot. The node is not linked yet.
func (g *graph) newNode(vec []float32, level int) uint32 {
	s := g.allocSlot()
	g.lastID++
	g.nodes[s] = node{id: g.lastID, level: uint8(level), l2: 1, live: true}
	x := slices.Clone(vec)
	if l2 := normalize(x); l2 != 0 {
		g.nodes[s].l2 = l2
	}
	lo, hi := int(s)*g.stride, int(s+1)*g.stride
	switch g.quant {
	case QuantNone:
		copy(g.f32[lo:hi], x)
	case QuantQ8:
		g.nodes[s].qrange = quantizeQ8(x, g.q8[lo:hi])
	case QuantBin:
		quantizeBin(x, g.bin[lo:hi])
	}
	g.initLayers(s, level)
	return s
}

// searchLayer collects the ef nodes nearest to q at one layer starting from
// ep (search_layer_with_filter). With a filter, only accepted nodes become
// results, every node still guides the walk, and at most maxCand candidates
// are expanded when maxCand is not 0. The results are nearest first.
func (g *graph) searchLayer(st *searchState, q view, ep uint32, ef int, lc int, filter func(uint32) bool, maxCand uint32) []cand {
	st.begin()
	st.cands.reset(maxCandidates)
	st.res.reset(ef)
	evaluated := uint32(1)
	d := g.distance(q, g.view(ep))
	st.cands.push(ep, d)
	if filter == nil || filter(ep) {
		st.res.push(ep, d)
	}
	st.visit(ep)
	for len(st.cands.items) > 0 {
		if filter != nil && maxCand != 0 && evaluated >= maxCand {
			break
		}
		cur := st.cands.pop()
		evaluated++
		if st.res.len() >= ef && cur.dist > st.res.max() {
			break
		}
		for _, nb := range g.nodes[cur.slot].layers[lc].links {
			if st.visit(nb) {
				continue
			}
			nd := g.distance(q, g.view(nb))
			furthest := st.res.max()
			if filter == nil {
				if nd < furthest || st.res.len() < ef {
					st.cands.push(nb, nd)
					st.res.push(nb, nd)
				}
				continue
			}
			if nd < furthest || len(st.cands.items) < ef {
				st.cands.push(nb, nd)
			}
			if filter(nb) && (nd < furthest || st.res.len() < ef) {
				st.res.push(nb, nd)
			}
		}
	}
	return st.res.sorted()
}

// descend walks from the entry point down to the layer above stop, taking
// the nearest node at each layer, and returns where it ended.
func (g *graph) descend(st *searchState, q view, stop int) uint32 {
	cur := uint32(g.entry)
	for lc := g.maxLevel; lc > stop; lc-- {
		if r := g.searchLayer(st, q, cur, 1, lc, nil, 0); len(r) > 0 {
			cur = r[0].slot
		}
	}
	return cur
}

// search returns up to k nodes nearest to vec (not normalised), nearest
// first (hnsw_search_with_filter).
func (g *graph) search(vec []float32, k int, filter func(uint32) bool, maxCand uint32) []cand {
	if g.entry < 0 || k <= 0 {
		return nil
	}
	q := g.query(vec)
	st := getSearch(len(g.nodes))
	defer putSearch(st)
	ep := g.descend(st, q, 0)
	r := g.searchLayer(st, q, ep, k, 0, filter, maxCand)
	return r[:min(k, len(r))]
}

// groundTruth returns the k nearest accepted nodes by a linear scan
// (hnsw_ground_truth_with_filter).
func (g *graph) groundTruth(vec []float32, k int, filter func(uint32) bool) []cand {
	if g.count == 0 || k <= 0 {
		return nil
	}
	q := g.query(vec)
	var h resultHeap
	h.reset(k)
	for s := range g.nodes {
		if !g.nodes[s].live || (filter != nil && !filter(uint32(s))) {
			continue
		}
		h.push(uint32(s), g.distance(q, g.view(uint32(s))))
	}
	return h.sorted()
}

// insert adds vec as a new node and returns its slot (hnsw_insert): it
// searches each layer for ef candidates, then links the node to them.
func (g *graph) insert(vec []float32, ef int) uint32 {
	level := randomLevel()
	s := g.newNode(vec, level)
	g.count++
	if g.entry < 0 {
		g.entry, g.maxLevel = int32(s), level
		return s
	}
	g.link(s, level, g.neighbours(g.view(s), level, ef))
	return s
}

// neighbours searches the candidates for a new node of the given level with
// vector q: ef of them at each layer the node and the graph share, indexed by
// layer. It only reads the graph, which must not be empty.
func (g *graph) neighbours(q view, level, ef int) [][]cand {
	st := getSearch(len(g.nodes))
	defer putSearch(st)
	cur := g.descend(st, q, level)
	top := min(level, g.maxLevel)
	found := make([][]cand, top+1)
	for lc := top; lc >= 0; lc-- {
		c := g.searchLayer(st, q, cur, ef, lc, nil, 0)
		if len(c) > 0 {
			cur = c[0].slot
		}
		found[lc] = c
	}
	return found
}

// link connects the new node s to the candidates found for it and makes it
// the entry point if it is the highest.
func (g *graph) link(s uint32, level int, found [][]cand) {
	for lc := len(found) - 1; lc >= 0; lc-- {
		g.selectNeighbors(found[lc], s, lc, g.m, 0)
		if lc == 0 && len(g.nodes[s].layers[0].links) < g.m/2 {
			g.selectNeighbors(found[lc], s, lc, g.m, 1)
			if len(g.nodes[s].layers[0].links) < g.m/4 {
				g.selectNeighbors(found[lc], s, lc, g.m/4, 2)
			}
		}
	}
	if level > g.maxLevel {
		g.entry, g.maxLevel = int32(s), level
	}
}

// addLink appends t to s's links at layer lc, updating the worst link
// (hnsw_update_worst_neighbor_on_add). The caller checks there is room.
func (g *graph) addLink(s uint32, lc int, t uint32, d float32) {
	ly := &g.nodes[s].layers[lc]
	ly.links = append(ly.links, t)
	g.totalLinks++
	if len(ly.links) == 1 || d > ly.worstDist {
		ly.worstDist, ly.worstIdx = d, uint32(len(ly.links)-1)
	}
}

// removeLink removes t from s's links at layer lc, if there, updating the
// worst link (hnsw_update_worst_neighbor_on_remove).
func (g *graph) removeLink(s uint32, lc int, t uint32) {
	ly := &g.nodes[s].layers[lc]
	j := slices.Index(ly.links, t)
	if j < 0 {
		return
	}
	ly.links = slices.Delete(ly.links, j, j+1)
	g.totalLinks--
	switch {
	case len(ly.links) == 0:
		ly.worstDist, ly.worstIdx = 0, 0
	case uint32(j) == ly.worstIdx:
		g.updateWorst(s, lc)
	case uint32(j) < ly.worstIdx:
		ly.worstIdx--
	}
}

// updateWorst rescans s's links at layer lc for the farthest one.
func (g *graph) updateWorst(s uint32, lc int) {
	ly := &g.nodes[s].layers[lc]
	var worst float32
	idx := 0
	for i, t := range ly.links {
		if d := g.distNodes(s, t); d > worst {
			worst, idx = d, i
		}
	}
	ly.worstDist, ly.worstIdx = worst, uint32(idx)
}

// growLinks raises s's link limit at layer lc by one.
func (g *graph) growLinks(s uint32, lc int) {
	ly := &g.nodes[s].layers[lc]
	links := make([]uint32, len(ly.links), ly.max+1)
	copy(links, ly.links)
	ly.links, ly.max = links, ly.max+1
	g.linkCap++
}

// selectNeighbors links node s at layer lc to candidates, nearest first,
// until it has required links (select_neighbors). At aggressiveness 0 a
// candidate must be nearer to s than to every neighbour s already took, and
// a full candidate drops its worst link for s only if s is nearer and the
// dropped node keeps more than M/2 links. Level 1 drops the diversity and
// distance checks and accepts down to M/4 links; level 2 may drop another
// well-connected link instead, or grow the candidate's limit.
func (g *graph) selectNeighbors(cands []cand, s uint32, lc int, required int, aggressive int) {
	m := uint32(g.m)
	for _, c := range cands {
		nb, d := c.slot, c.dist
		if nb == s {
			continue
		}
		sl := &g.nodes[s].layers[lc]
		if uint32(len(sl.links)) >= sl.max || len(sl.links) >= required {
			return
		}
		if aggressive != 0 && slices.Contains(sl.links, nb) {
			continue
		}
		if aggressive == 0 {
			diverse := true
			for _, t := range sl.links {
				if g.distNodes(nb, t) < d {
					diverse = false
					break
				}
			}
			if !diverse {
				continue
			}
		}
		nl := &g.nodes[nb].layers[lc]
		if uint32(len(nl.links)) < nl.max {
			g.addLink(nb, lc, s, d)
			g.addLink(s, lc, nb, d)
			continue
		}
		if aggressive == 0 && d >= nl.worstDist {
			continue
		}
		worst := nl.links[nl.worstIdx]
		worstLinks := uint32(len(g.nodes[worst].layers[lc].links))
		if aggressive == 0 && worstLinks <= m/2 {
			continue
		} else if aggressive == 1 && worstLinks <= m/4 {
			continue
		}
		if aggressive == 2 && worstLinks <= m/4 {
			found := false
			var maxDist float32
			idx := 0
			for j, t := range nl.links {
				if uint32(len(g.nodes[t].layers[lc].links)) <= m/4 {
					continue
				}
				if ld := g.distNodes(nb, t); !found || ld > maxDist {
					found, worst, maxDist, idx = true, t, ld, j
				}
			}
			if found {
				nl.worstDist, nl.worstIdx = maxDist, uint32(idx)
			} else {
				if nl.max >= g.linkLimit(lc) {
					continue
				}
				g.growLinks(nb, lc)
				g.addLink(nb, lc, s, d)
				g.addLink(s, lc, nb, d)
				continue
			}
		}
		g.removeLink(worst, lc, nb)
		nl = &g.nodes[nb].layers[lc]
		nl.links[nl.worstIdx] = s
		g.updateWorst(nb, lc)
		g.addLink(s, lc, nb, d)
	}
}

// unlink removes every link to s, takes it out of the count, and picks a
// new entry point if s was it (hnsw_unlink_node). s keeps its own links.
func (g *graph) unlink(s uint32) {
	n := &g.nodes[s]
	for lc := range n.layers {
		for _, t := range n.layers[lc].links {
			g.removeLink(t, lc, s)
		}
	}
	g.count--
	if g.entry != int32(s) {
		return
	}
	// A neighbour at s's top layer has that level, the highest there is.
	// A neighbour from a lower layer might not (Redis takes one, but its
	// loader recomputes the entry point), so otherwise scan for the
	// highest level: the entry point must always be at the top level.
	g.entry, g.maxLevel = -1, 0
	if l := n.layers[n.level].links; len(l) > 0 {
		g.entry = int32(l[0])
	}
	if g.entry < 0 {
		best := 0
		for i := range g.nodes {
			if c := &g.nodes[i]; c.live && uint32(i) != s && int(c.level) >= best {
				best, g.entry = int(c.level), int32(i)
			}
		}
	}
	if g.entry >= 0 {
		g.maxLevel = int(g.nodes[g.entry].level)
	}
}

// remove deletes the node at s and relinks its former neighbours among
// themselves at every layer (hnsw_delete_node). The slot becomes free.
func (g *graph) remove(s uint32) {
	g.unlink(s)
	n := &g.nodes[s]
	for lc := range n.layers {
		g.reconnect(slices.Clone(n.layers[lc].links), lc)
	}
	for lc := range n.layers {
		g.totalLinks -= int64(len(n.layers[lc].links))
		g.linkCap -= int64(n.layers[lc].max)
	}
	g.totalLayers -= int64(len(n.layers))
	*n = node{}
	g.free = append(g.free, s)
}

// reconnect pairs up nodes that each lost a link at layer lc
// (hnsw_reconnect_nodes): greedily by a score that rewards close pairs and
// pairs whose other options were poor, then any node left over through
// select with nearby nodes or a search of the graph.
func (g *graph) reconnect(nodes []uint32, lc int) {
	count := len(nodes)
	if count == 0 {
		return
	}
	dist := make([]float32, count*count)
	for i := range count {
		for j := i + 1; j < count; j++ {
			d := g.distNodes(nodes[i], nodes[j])
			dist[i*count+j], dist[j*count+i] = d, d
		}
	}
	avg := make([]float32, count)
	for i := range count {
		var sum float32
		n := 0
		for j := range count {
			if i != j {
				sum += dist[i*count+j]
				n++
			}
		}
		if n > 0 {
			avg[i] = sum / float32(n)
		}
	}
	const w1, w2 = float32(0.7), float32(0.3)
	score := make([]float32, count*count)
	for i := range count {
		for j := range count {
			if i == j || slices.Contains(g.nodes[nodes[i]].layers[lc].links, nodes[j]) {
				score[i*count+j] = -1
				continue
			}
			d := dist[i*count+j]
			var ai, aj float32
			if count > 2 {
				ai = float32(avg[i]*float32(count-1)-d) / float32(count-2)
				aj = float32(avg[j]*float32(count-1)-d) / float32(count-2)
			}
			score[i*count+j] = float32(w1*(2-d)) + float32(w2*((ai+aj)/2))
		}
	}
	hasRoom := func(s uint32) bool {
		ly := &g.nodes[s].layers[lc]
		return uint32(len(ly.links)) < ly.max
	}
	used := make([]bool, count)
	for {
		best := float32(-1)
		bi, bj := -1, -1
		for i := range count {
			if used[i] || !hasRoom(nodes[i]) {
				continue
			}
			for j := range count {
				if i == j || used[j] {
					continue
				}
				sc := score[i*count+j]
				if sc < 0 {
					continue
				}
				if sc > best && hasRoom(nodes[j]) {
					best, bi, bj = sc, i, j
				}
			}
		}
		if bj < 0 {
			break
		}
		d := dist[bi*count+bj]
		g.addLink(nodes[bi], lc, nodes[bj], d)
		g.addLink(nodes[bj], lc, nodes[bi], d)
		used[bi], used[bj] = true, true
	}
	for i := range count {
		s := nodes[i]
		if used[i] || !hasRoom(s) {
			continue
		}
		var local candQueue
		local.reset(count)
		for j := range count {
			if i != j && hasRoom(nodes[j]) {
				local.push(nodes[j], dist[i*count+j])
			}
		}
		wanted := len(g.nodes[s].layers[lc].links) + 1
		if len(local.items) > 0 {
			g.selectNeighbors(nearestFirst(local.items), s, lc, wanted, 1)
		}
		// The broad search needs an entry point that has layer lc.
		if len(g.nodes[s].layers[lc].links) == wanted || g.entry < 0 || lc > g.maxLevel {
			continue
		}
		st := getSearch(len(g.nodes))
		q := g.view(s)
		ep := g.descend(st, q, lc)
		c := g.searchLayer(st, q, ep, defaultEFC, lc, nil, 0)
		putSearch(st)
		aggr := 2
		if len(g.nodes[s].layers[lc].links) > g.m/2 {
			aggr = 1
		}
		g.selectNeighbors(c, s, lc, wanted, aggr)
	}
}

// nearestFirst returns a candQueue's items, which it keeps farthest first,
// in the opposite order.
func nearestFirst(items []cand) []cand {
	out := slices.Clone(items)
	slices.Reverse(out)
	return out
}

// randomNode returns a node reached by a random walk: random links from the
// entry point down to level 0, then about 3*log2(N) random steps there
// (hnsw_random_node).
func (g *graph) randomNode() uint32 {
	cur := uint32(g.entry)
	for lc := g.maxLevel; lc > 0; lc-- {
		n := &g.nodes[cur]
		if int(n.level) < lc || len(n.layers[lc].links) == 0 {
			continue
		}
		cur = n.layers[lc].links[rand.IntN(len(n.layers[lc].links))]
	}
	walks := int(math.Log2(float64(g.count+1))*3) + rand.IntN(2)
	for range walks {
		l := g.nodes[cur].layers[0].links
		if len(l) == 0 {
			break
		}
		cur = l[rand.IntN(len(l))]
	}
	return cur
}

// appendVector appends the stored vector of slot to b in its encoded form:
// little-endian float32s, int8s, or little-endian 64-bit words of sign bits.
func (g *graph) appendVector(b []byte, s uint32) []byte {
	v := g.view(s)
	switch g.quant {
	case QuantNone:
		for _, f := range v.f {
			b = binary.LittleEndian.AppendUint32(b, math.Float32bits(f))
		}
	case QuantQ8:
		for _, q := range v.q {
			b = append(b, byte(q))
		}
	case QuantBin:
		for _, w := range v.b {
			b = binary.LittleEndian.AppendUint64(b, w)
		}
	}
	return b
}
