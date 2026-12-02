// Sorted set value type: an order-statistic B+tree plus a member->score dict.

package ds

import (
	"hash/maphash"
	"maps"
	"math"
	"slices"
)

// A sorted set keeps its members ordered by (score, member) in a B+tree.
// Inner nodes count the members under each child, so rank queries stay
// O(log n) like the span counters of Redis's skiplist.
//
// The tree replaces a skiplist because of where a skiplist spends its time
// on a large set: a search hops through about thirty nodes scattered over
// the heap, nearly one cache miss each. A tree node keeps up to 64 scores
// in one array, so a search reads a few neighbouring cache lines per level
// and a million members are four levels deep. It also holds a few pointers
// per 64 members instead of several per member, which the garbage collector
// has to scan.
//
// Up to zSmallMax members a set is one leaf without a dict: members are
// found by scanning an array of their hashes, the way Redis scans a small
// sorted set's listpack. The dict is built once the set grows past that.

const (
	// zLeafMax and zInnerMax are the most entries a leaf and children an
	// inner node hold; a node past that splits in two.
	zLeafMax  = 64
	zInnerMax = 64
	// zLeafMin and zInnerMin are the fewest a node other than the root
	// keeps; below that it borrows from or merges with a sibling.
	zLeafMin  = zLeafMax / 4
	zInnerMin = zInnerMax / 4
	// zMergeMax is the largest pair of siblings that merges into one node;
	// a larger pair shares its entries out evenly instead, so a merged node
	// has room to grow before it splits again.
	zMergeMax = zLeafMax * 3 / 4
	// zSmallMax is the largest set kept as one leaf without a dict.
	zSmallMax = zLeafMax
	// zMaxDepth bounds the tree height: every inner node below the root has
	// at least zInnerMin children, so 2^63 members need fewer levels.
	zMaxDepth = 16
	// ZSetMemberOverhead is the estimated per-member overhead.
	ZSetMemberOverhead = 80
)

// memberSeed seeds the hashes small sorted sets and hashes keep of their
// members and fields.
var memberSeed = maphash.MakeSeed()

// memberHash returns the hash a small sorted set or hash stores for a
// member or field: comparing it first spares most string comparisons.
func memberHash(member string) uint32 { return uint32(maphash.String(memberSeed, member)) }

// znode is a tree node. A leaf holds members and scores in order and is
// linked to its neighbours. An inner node holds its children, the number of
// members under each, and in scores/members a lower bound for each child:
// for i >= 1, every entry under kids[i-1] is below (scores[i], members[i])
// and every entry under kids[i] is at or above it. The bound of kids[0] is
// never consulted and may be stale.
type znode struct {
	scores  []float64
	members []string
	kids    []*znode // inner nodes only
	counts  []int    // inner nodes only
	hashes  []uint32 // the leaf of a small set only: memberHash of each member

	prev, next *znode // leaves only
}

// isLeaf reports whether n is a leaf.
func (n *znode) isLeaf() bool { return n.kids == nil }

// size returns the number of members under n.
func (n *znode) size() int {
	if n.isLeaf() {
		return len(n.scores)
	}
	t := 0
	for _, c := range n.counts {
		t += c
	}
	return t
}

// width returns the number of entries in a leaf or children of an inner node.
func (n *znode) width() int { return len(n.scores) }

// underfull reports whether a non-root node has fallen below its minimum.
func (n *znode) underfull() bool {
	if n.isLeaf() {
		return len(n.scores) < zLeafMin
	}
	return len(n.kids) < zInnerMin
}

// newLeaf returns an empty leaf with room for a full node and the entry that
// makes it split.
func newLeaf() *znode {
	return &znode{scores: make([]float64, 0, zLeafMax+1), members: make([]string, 0, zLeafMax+1)}
}

// newInner returns an empty inner node with room for a split.
func newInner() *znode {
	return &znode{
		scores:  make([]float64, 0, zInnerMax+1),
		members: make([]string, 0, zInnerMax+1),
		kids:    make([]*znode, 0, zInnerMax+1),
		counts:  make([]int, 0, zInnerMax+1),
	}
}

// zless orders entries by score, then member.
func zless(s1 float64, m1 string, s2 float64, m2 string) bool {
	return s1 < s2 || (s1 == s2 && m1 < m2)
}

// lowerBound returns the index of the first entry of n at or above
// (score, member).
func (n *znode) lowerBound(score float64, member string) int {
	lo, hi := 0, len(n.scores)
	for lo < hi {
		h := int(uint(lo+hi) >> 1)
		if zless(n.scores[h], n.members[h], score, member) {
			lo = h + 1
		} else {
			hi = h
		}
	}
	return lo
}

// route returns the child of inner node n whose range holds
// (score, member): the last child whose lower bound is at or below it.
func (n *znode) route(score float64, member string) int {
	lo, hi := 1, len(n.scores)
	for lo < hi {
		h := int(uint(lo+hi) >> 1)
		if zless(score, member, n.scores[h], n.members[h]) {
			hi = h
		} else {
			lo = h + 1
		}
	}
	return lo - 1
}

// zstep is one inner node on the path from the root and the child taken.
type zstep struct {
	n *znode
	i int
}

// ZSet is a Redis sorted set.
type ZSet struct {
	root  *znode
	dict  map[string]float64 // nil while the set is small
	n     int
	bytes int64
}

// NewZSet returns an empty sorted set.
func NewZSet() *ZSet { return &ZSet{root: &znode{}} }

// Len returns the cardinality.
func (z *ZSet) Len() int { return z.n }

// Bytes returns estimated memory usage.
func (z *ZSet) Bytes() int64 { return z.bytes + int64(z.n)*ZSetMemberOverhead }

// smallIndex returns the position of member in a small set's leaf, or -1.
func (z *ZSet) smallIndex(member string) int {
	h := memberHash(member)
	r := z.root
	for i, x := range r.hashes {
		if x == h && r.members[i] == member {
			return i
		}
	}
	return -1
}

// Score returns the score of member.
func (z *ZSet) Score(member string) (float64, bool) {
	if z.dict != nil {
		s, ok := z.dict[member]
		return s, ok
	}
	if i := z.smallIndex(member); i >= 0 {
		return z.root.scores[i], true
	}
	return 0, false
}

// Add sets member's score. Returns added (new member) and changed (score
// differs). NaN must be rejected by the caller.
func (z *ZSet) Add(member string, score float64) (added, changed bool) {
	if z.dict == nil {
		if i := z.smallIndex(member); i >= 0 {
			return false, z.rescoreSmall(i, score)
		}
		if z.n < zSmallMax {
			r := z.root
			j := r.lowerBound(score, member)
			r.scores = slices.Insert(r.scores, j, score)
			r.members = slices.Insert(r.members, j, member)
			r.hashes = slices.Insert(r.hashes, j, memberHash(member))
			z.n++
			z.bytes += int64(len(member)) + 8
			return true, true
		}
		z.buildDict()
	}
	if cur, ok := z.dict[member]; ok {
		if cur == score {
			return false, false
		}
		z.rescoreLarge(member, cur, score)
		return false, true
	}
	z.insert(score, member)
	z.dict[member] = score
	z.n++
	z.bytes += int64(len(member)) + 8
	return true, true
}

// Rescore changes the score of a member the set already has and reports
// whether the score differs. It keeps the stored member string rather than
// member, so a caller can pass a temporary string. It returns false when the
// member is missing.
func (z *ZSet) Rescore(member string, score float64) bool {
	if z.dict == nil {
		if i := z.smallIndex(member); i >= 0 {
			return z.rescoreSmall(i, score)
		}
		return false
	}
	cur, ok := z.dict[member]
	if !ok || cur == score {
		return false
	}
	z.rescoreLarge(member, cur, score)
	return true
}

// rescoreSmall moves entry i of a small set's leaf to its place for score.
func (z *ZSet) rescoreSmall(i int, score float64) bool {
	r := z.root
	if r.scores[i] == score {
		return false
	}
	member, h := r.members[i], r.hashes[i]
	r.scores = slices.Delete(r.scores, i, i+1)
	r.members = slices.Delete(r.members, i, i+1)
	r.hashes = slices.Delete(r.hashes, i, i+1)
	j := r.lowerBound(score, member)
	r.scores = slices.Insert(r.scores, j, score)
	r.members = slices.Insert(r.members, j, member)
	r.hashes = slices.Insert(r.hashes, j, h)
	return true
}

// rescoreLarge moves member from cur to score in a set with a dict.
func (z *ZSet) rescoreLarge(member string, cur, score float64) {
	stored := z.remove(cur, member)
	z.insert(score, stored)
	z.dict[stored] = score
}

// buildDict turns a small set into a large one.
func (z *ZSet) buildDict() {
	r := z.root
	z.dict = make(map[string]float64, 2*len(r.members))
	for i, m := range r.members {
		z.dict[m] = r.scores[i]
	}
	r.hashes = nil
}

// insert adds an entry the tree does not hold.
func (z *ZSet) insert(score float64, member string) {
	var path [zMaxDepth]zstep
	d := 0
	n := z.root
	for !n.isLeaf() {
		i := n.route(score, member)
		n.counts[i]++
		path[d] = zstep{n, i}
		d++
		n = n.kids[i]
	}
	j := n.lowerBound(score, member)
	n.scores = slices.Insert(n.scores, j, score)
	n.members = slices.Insert(n.members, j, member)
	if n.width() <= zLeafMax {
		return
	}
	right := splitLeaf(n)
	for d > 0 {
		d--
		p, i := path[d].n, path[d].i
		p.scores = slices.Insert(p.scores, i+1, right.scores[0])
		p.members = slices.Insert(p.members, i+1, right.members[0])
		p.kids = slices.Insert(p.kids, i+1, right)
		p.counts = slices.Insert(p.counts, i+1, right.size())
		p.counts[i] = n.size()
		if len(p.kids) <= zInnerMax {
			return
		}
		n, right = p, splitInner(p)
	}
	root := newInner()
	root.scores = append(root.scores, n.scores[0], right.scores[0])
	root.members = append(root.members, n.members[0], right.members[0])
	root.kids = append(root.kids, n, right)
	root.counts = append(root.counts, n.size(), right.size())
	z.root = root
}

// splitLeaf moves the upper half of leaf n to a new right neighbour.
func splitLeaf(n *znode) *znode {
	mid := n.width() / 2
	r := newLeaf()
	r.scores = append(r.scores, n.scores[mid:]...)
	r.members = append(r.members, n.members[mid:]...)
	clear(n.members[mid:])
	n.scores, n.members = n.scores[:mid], n.members[:mid]
	r.next, r.prev = n.next, n
	if n.next != nil {
		n.next.prev = r
	}
	n.next = r
	return r
}

// splitInner moves the upper half of inner node n to a new node.
func splitInner(n *znode) *znode {
	mid := n.width() / 2
	r := newInner()
	r.scores = append(r.scores, n.scores[mid:]...)
	r.members = append(r.members, n.members[mid:]...)
	r.kids = append(r.kids, n.kids[mid:]...)
	r.counts = append(r.counts, n.counts[mid:]...)
	clear(n.members[mid:])
	clear(n.kids[mid:])
	n.scores, n.members = n.scores[:mid], n.members[:mid]
	n.kids, n.counts = n.kids[:mid], n.counts[:mid]
	return r
}

// remove deletes an entry the tree holds and returns its stored member.
func (z *ZSet) remove(score float64, member string) string {
	var path [zMaxDepth]zstep
	d := 0
	n := z.root
	for !n.isLeaf() {
		i := n.route(score, member)
		n.counts[i]--
		path[d] = zstep{n, i}
		d++
		n = n.kids[i]
	}
	j := n.lowerBound(score, member)
	if j >= n.width() || n.scores[j] != score || n.members[j] != member {
		panic("ds: sorted set dict and tree disagree")
	}
	stored := n.members[j]
	n.scores = slices.Delete(n.scores, j, j+1)
	n.members = slices.Delete(n.members, j, j+1)
	for d > 0 && n.underfull() {
		d--
		p := path[d].n
		rebalance(p, path[d].i)
		n = p
	}
	if r := z.root; !r.isLeaf() && len(r.kids) == 1 {
		z.root = r.kids[0]
	}
	return stored
}

// rebalance fixes the underfull child i of p by merging it with a neighbour
// or by sharing the pair's entries evenly.
func rebalance(p *znode, i int) {
	li := i
	if i+1 >= len(p.kids) {
		li = i - 1
	}
	l, r := p.kids[li], p.kids[li+1]
	if l.isLeaf() {
		if l.width()+r.width() <= zMergeMax {
			l.scores = append(l.scores, r.scores...)
			l.members = append(l.members, r.members...)
			l.next = r.next
			if r.next != nil {
				r.next.prev = l
			}
			removeChild(p, li+1)
			p.counts[li] = l.width()
			return
		}
		scores := slices.Concat(l.scores, r.scores)
		members := slices.Concat(l.members, r.members)
		h := len(scores) / 2
		l.scores = setFloats(l.scores, scores[:h])
		r.scores = setFloats(r.scores, scores[h:])
		l.members = setStrings(l.members, members[:h])
		r.members = setStrings(r.members, members[h:])
		p.scores[li+1], p.members[li+1] = r.scores[0], r.members[0]
		p.counts[li], p.counts[li+1] = l.width(), r.width()
		return
	}
	// The bound of r's first child is p's bound for r; it becomes a real
	// separator once r's children join l's.
	r.scores[0], r.members[0] = p.scores[li+1], p.members[li+1]
	if l.width()+r.width() <= zMergeMax {
		l.scores = append(l.scores, r.scores...)
		l.members = append(l.members, r.members...)
		l.kids = append(l.kids, r.kids...)
		l.counts = append(l.counts, r.counts...)
		p.counts[li] += p.counts[li+1]
		removeChild(p, li+1)
		return
	}
	scores := slices.Concat(l.scores, r.scores)
	members := slices.Concat(l.members, r.members)
	kids := slices.Concat(l.kids, r.kids)
	counts := slices.Concat(l.counts, r.counts)
	h := len(scores) / 2
	l.scores = setFloats(l.scores, scores[:h])
	r.scores = setFloats(r.scores, scores[h:])
	l.members = setStrings(l.members, members[:h])
	r.members = setStrings(r.members, members[h:])
	l.kids = setNodes(l.kids, kids[:h])
	r.kids = setNodes(r.kids, kids[h:])
	l.counts = append(l.counts[:0], counts[:h]...)
	r.counts = append(r.counts[:0], counts[h:]...)
	p.scores[li+1], p.members[li+1] = r.scores[0], r.members[0]
	p.counts[li], p.counts[li+1] = l.size(), r.size()
}

// removeChild drops child i and its bound from inner node p.
func removeChild(p *znode, i int) {
	p.scores = slices.Delete(p.scores, i, i+1)
	p.members = slices.Delete(p.members, i, i+1)
	p.kids = slices.Delete(p.kids, i, i+1)
	p.counts = slices.Delete(p.counts, i, i+1)
}

// setFloats, setStrings and setNodes overwrite dst with src in place,
// clearing what is left of dst's old contents so it holds no stale pointers.
func setFloats(dst, src []float64) []float64 { return append(dst[:0], src...) }

func setStrings(dst, src []string) []string {
	old := len(dst)
	dst = append(dst[:0], src...)
	if old > len(dst) {
		clear(dst[len(dst):old])
	}
	return dst
}

func setNodes(dst, src []*znode) []*znode {
	old := len(dst)
	dst = append(dst[:0], src...)
	if old > len(dst) {
		clear(dst[len(dst):old])
	}
	return dst
}

// Rem removes member; returns true if it existed.
func (z *ZSet) Rem(member string) bool {
	if z.dict == nil {
		i := z.smallIndex(member)
		if i < 0 {
			return false
		}
		r := z.root
		z.bytes -= int64(len(r.members[i])) + 8
		r.scores = slices.Delete(r.scores, i, i+1)
		r.members = slices.Delete(r.members, i, i+1)
		r.hashes = slices.Delete(r.hashes, i, i+1)
		z.n--
		return true
	}
	s, ok := z.dict[member]
	if !ok {
		return false
	}
	z.remove(s, member)
	delete(z.dict, member)
	z.n--
	z.bytes -= int64(len(member)) + 8
	return true
}

// rankOf returns the 0-based rank of an entry the set holds.
func (z *ZSet) rankOf(score float64, member string) int {
	r := 0
	n := z.root
	for !n.isLeaf() {
		i := n.route(score, member)
		for _, c := range n.counts[:i] {
			r += c
		}
		n = n.kids[i]
	}
	return r + n.lowerBound(score, member)
}

// Rank returns the 0-based rank of member.
func (z *ZSet) Rank(member string, reverse bool) (int, bool) {
	s, ok := z.Score(member)
	if !ok {
		return 0, false
	}
	r := z.rankOf(s, member)
	if reverse {
		return z.n - 1 - r, true
	}
	return r, true
}

// ZNode is a cursor on one member of a sorted set. Next and Prev move it in
// place and return it, or nil past either end. Any change to the set
// invalidates it.
type ZNode struct {
	Member string
	Score  float64
	leaf   *znode
	i      int
}

// load reads the entry under the cursor.
func (c *ZNode) load() *ZNode {
	c.Member, c.Score = c.leaf.members[c.i], c.leaf.scores[c.i]
	return c
}

// Next moves to the following member in score order.
func (c *ZNode) Next() *ZNode {
	c.i++
	if c.i >= c.leaf.width() {
		c.leaf, c.i = c.leaf.next, 0
		if c.leaf == nil {
			return nil
		}
	}
	return c.load()
}

// Prev moves to the previous member in score order.
func (c *ZNode) Prev() *ZNode {
	c.i--
	if c.i < 0 {
		c.leaf = c.leaf.prev
		if c.leaf == nil {
			return nil
		}
		c.i = c.leaf.width() - 1
	}
	return c.load()
}

// ByRank returns a cursor at 0-based rank r (ascending).
func (z *ZSet) ByRank(r int) *ZNode {
	if r < 0 || r >= z.n {
		return nil
	}
	n := z.root
	for !n.isLeaf() {
		i := 0
		for r >= n.counts[i] {
			r -= n.counts[i]
			i++
		}
		n = n.kids[i]
	}
	return (&ZNode{leaf: n, i: r}).load()
}

// First returns a cursor at the lowest member.
func (z *ZSet) First() *ZNode { return z.ByRank(0) }

// Last returns a cursor at the highest member.
func (z *ZSet) Last() *ZNode { return z.ByRank(z.n - 1) }

// countBefore returns how many entries satisfy before, which must hold for a
// prefix of the order and fail for the rest.
func (z *ZSet) countBefore(before func(score float64, member string) bool) int {
	r := 0
	n := z.root
	for !n.isLeaf() {
		lo, hi := 1, len(n.scores)
		for lo < hi {
			h := int(uint(lo+hi) >> 1)
			if before(n.scores[h], n.members[h]) {
				lo = h + 1
			} else {
				hi = h
			}
		}
		i := lo - 1
		for _, c := range n.counts[:i] {
			r += c
		}
		n = n.kids[i]
	}
	lo, hi := 0, len(n.scores)
	for lo < hi {
		h := int(uint(lo+hi) >> 1)
		if before(n.scores[h], n.members[h]) {
			lo = h + 1
		} else {
			hi = h
		}
	}
	return r + lo
}

// ScoreRange describes a score interval.
type ScoreRange struct {
	Min, Max     float64
	MinEx, MaxEx bool
}

func (r *ScoreRange) gteMin(v float64) bool {
	if r.MinEx {
		return v > r.Min
	}
	return v >= r.Min
}
func (r *ScoreRange) lteMax(v float64) bool {
	if r.MaxEx {
		return v < r.Max
	}
	return v <= r.Max
}

// Contains reports whether v is in range.
func (r *ScoreRange) Contains(v float64) bool { return r.gteMin(v) && r.lteMax(v) }

// Empty reports whether the range can never match.
func (r *ScoreRange) Empty() bool {
	return r.Min > r.Max || (r.Min == r.Max && (r.MinEx || r.MaxEx))
}

// LexBound is one end of a lexicographic range.
type LexBound struct {
	Inf int // -1 => '-', +1 => '+', 0 => value
	Val string
	Ex  bool
}

// LexRange describes a lex interval.
type LexRange struct{ Min, Max LexBound }

func lexGteMin(v string, b LexBound) bool {
	switch b.Inf {
	case -1:
		return true
	case 1:
		return false
	}
	if b.Ex {
		return v > b.Val
	}
	return v >= b.Val
}

func lexLteMax(v string, b LexBound) bool {
	switch b.Inf {
	case 1:
		return true
	case -1:
		return false
	}
	if b.Ex {
		return v < b.Val
	}
	return v <= b.Val
}

// Contains reports whether v is inside the lex range.
func (r *LexRange) Contains(v string) bool { return lexGteMin(v, r.Min) && lexLteMax(v, r.Max) }

// Empty reports whether the lex range can never match.
func (r *LexRange) Empty() bool {
	a, b := r.Min, r.Max
	if a.Inf == 1 || b.Inf == -1 {
		return true
	}
	if a.Inf == -1 || b.Inf == 1 {
		return false
	}
	if a.Val > b.Val {
		return true
	}
	return a.Val == b.Val && (a.Ex || b.Ex)
}

// scoreBounds returns how many entries lie below r and how many lie at or
// below its top, so the entries inside r are ranks [lo, hi).
func (z *ZSet) scoreBounds(r *ScoreRange) (lo, hi int) {
	lo = z.countBefore(func(s float64, _ string) bool { return !r.gteMin(s) })
	hi = z.countBefore(func(s float64, _ string) bool { return r.lteMax(s) })
	return lo, hi
}

// lexBounds is scoreBounds for a lex range. Like in Redis, the result is
// only meaningful when every member has the same score.
func (z *ZSet) lexBounds(r *LexRange) (lo, hi int) {
	lo = z.countBefore(func(_ float64, m string) bool { return !lexGteMin(m, r.Min) })
	hi = z.countBefore(func(_ float64, m string) bool { return lexLteMax(m, r.Max) })
	return lo, hi
}

// FirstInScore returns the first node inside r.
func (z *ZSet) FirstInScore(r *ScoreRange) *ZNode {
	if r.Empty() || z.n == 0 {
		return nil
	}
	if lo, hi := z.scoreBounds(r); lo < hi {
		return z.ByRank(lo)
	}
	return nil
}

// LastInScore returns the last node inside r.
func (z *ZSet) LastInScore(r *ScoreRange) *ZNode {
	if r.Empty() || z.n == 0 {
		return nil
	}
	if lo, hi := z.scoreBounds(r); lo < hi {
		return z.ByRank(hi - 1)
	}
	return nil
}

// FirstInLex returns the first node inside r.
func (z *ZSet) FirstInLex(r *LexRange) *ZNode {
	if r.Empty() || z.n == 0 {
		return nil
	}
	if lo, hi := z.lexBounds(r); lo < hi {
		return z.ByRank(lo)
	}
	return nil
}

// LastInLex returns the last node inside r.
func (z *ZSet) LastInLex(r *LexRange) *ZNode {
	if r.Empty() || z.n == 0 {
		return nil
	}
	if lo, hi := z.lexBounds(r); lo < hi {
		return z.ByRank(hi - 1)
	}
	return nil
}

// CountInScore counts members in r (O(log n)).
func (z *ZSet) CountInScore(r *ScoreRange) int {
	if r.Empty() || z.n == 0 {
		return 0
	}
	lo, hi := z.scoreBounds(r)
	return max(hi-lo, 0)
}

// CountInLex counts members in r.
func (z *ZSet) CountInLex(r *LexRange) int {
	if r.Empty() || z.n == 0 {
		return 0
	}
	lo, hi := z.lexBounds(r)
	return max(hi-lo, 0)
}

// firstLeaf returns the leftmost leaf.
func (z *ZSet) firstLeaf() *znode {
	n := z.root
	for !n.isLeaf() {
		n = n.kids[0]
	}
	return n
}

// ForEach iterates in ascending order.
func (z *ZSet) ForEach(fn func(member string, score float64) bool) {
	for l := z.firstLeaf(); l != nil; l = l.next {
		for i, m := range l.members {
			if !fn(m, l.scores[i]) {
				return
			}
		}
	}
}

// Clone returns a deep copy.
func (z *ZSet) Clone() *ZSet {
	var prev *znode
	c := &ZSet{root: cloneNode(z.root, &prev), n: z.n, bytes: z.bytes}
	if z.dict != nil {
		c.dict = maps.Clone(z.dict)
	}
	return c
}

// cloneNode copies the subtree under n, linking its leaves after *prev.
func cloneNode(n *znode, prev **znode) *znode {
	c := &znode{scores: slices.Clone(n.scores), members: slices.Clone(n.members), hashes: slices.Clone(n.hashes)}
	if n.isLeaf() {
		c.prev = *prev
		if *prev != nil {
			(*prev).next = c
		}
		*prev = c
		return c
	}
	c.counts = slices.Clone(n.counts)
	c.kids = make([]*znode, len(n.kids), cap(n.kids))
	for i, k := range n.kids {
		c.kids[i] = cloneNode(k, prev)
	}
	return c
}

// IsNaN helper for callers.
func IsNaN(f float64) bool { return math.IsNaN(f) }
