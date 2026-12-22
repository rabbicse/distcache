// Adding an element in two steps, for VADD ... CAS: most of an insertion is
// the search for the new element's neighbours, which only reads the set, so
// it can run under a shared lock next to other searches. Linking the element
// to them is the short part that needs the set to itself.

package vectorset

// minPrepared is the smallest set PrepareAdd searches. Elements added by
// others between the two steps are not considered as neighbours, which does
// not matter among many but could leave a nearly empty graph badly linked.
const minPrepared = 1000

// Insertion is the result of PrepareAdd: the neighbours found for a new
// element, to be linked by AddPrepared.
type Insertion struct {
	set   *Set
	level int
	found [][]cand // candidates of each layer from 0 up
	ids   []uint64 // node ids of all candidates, in the order of found
}

// PrepareAdd searches the neighbours of a new element without changing the
// set, so it may run concurrently with other read methods. It returns nil
// when there is nothing worth preparing: a small set, or an element that
// exists already.
func (s *Set) PrepareAdd(name string, vec []float32, ef int) *Insertion {
	if s.g.count < minPrepared || s.Has(name) {
		return nil
	}
	p := &Insertion{set: s, level: randomLevel()}
	p.found = s.g.neighbours(s.g.query(vec), p.level, ef)
	for _, layer := range p.found {
		for _, c := range layer {
			p.ids = append(p.ids, s.g.nodes[c.slot].id)
		}
	}
	return p
}

// AddPrepared is Add using the search p already made. The set may have
// changed since: if it is another set, the element now exists, a candidate
// was removed or relinked under a new vector, or the graph gained or lost
// top layers the new element belongs to, p is ignored and the search is made
// again. A nil p is the same as Add.
func (s *Set) AddPrepared(p *Insertion, name string, vec []float32, ef int, attr *string) bool {
	if p == nil || p.set != s || s.Has(name) || !s.g.stillThere(p) {
		return s.Add(name, vec, ef, attr)
	}
	slot := s.g.newNode(vec, p.level)
	s.g.count++
	s.g.link(slot, p.level, p.found)
	s.changed(0, false, slot, true)
	s.register(slot, name, attr)
	return true
}

// stillThere reports whether every candidate of p is still the node it was
// and p searched the layers an insertion would search now.
func (g *graph) stillThere(p *Insertion) bool {
	if g.entry < 0 || len(p.found) != min(p.level, g.maxLevel)+1 {
		return false
	}
	i := 0
	for _, layer := range p.found {
		for _, c := range layer {
			if n := &g.nodes[c.slot]; !n.live || n.id != p.ids[i] {
				return false
			}
			i++
		}
	}
	return true
}
