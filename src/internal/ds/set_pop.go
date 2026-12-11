// Taking random members out of a set.

package ds

import "math/rand/v2"

const (
	// setScanMax is the largest set Pop picks from by walking the map. A
	// larger one gets a popPool. It is small because the walk is only cheap
	// while the map is dense, and a map that once held many members keeps
	// all their slots.
	setScanMax = 8
	// popPoolSlackMin is the capacity up to which a popPool's slice is not
	// worth shrinking.
	popPoolSlackMin = 16
	// popPoolSlot is the memory a popPool's slice takes per unit of
	// capacity: a string header.
	popPoolSlot = 16
)

// popPool lets Pop choose a member of a large set at random in constant time.
//
// A Go map cannot do that. The one way to a random member is to iterate from
// a random position, which walks every empty slot on the way, and a map never
// shrinks: the further a set is drained, the longer each pop takes. It also
// favours the members that follow a run of empty slots.
//
// The pool is a slice of exactly the set's members, in no particular order,
// and the set's map gives each member's position in it, so that any member can
// be taken out by moving the last one into its place. The first Pop makes the
// pool; a set that is never popped from does not have one, and the positions
// in its map mean nothing. (The map costs no more for holding them: a Go map
// of empty values pads each slot to the same size.)
type popPool struct {
	members []string
}

// Pop removes a member chosen uniformly at random and returns it. ok is false
// when the set is empty.
func (s *Set) Pop() (m string, ok bool) {
	if len(s.m) == 0 {
		return "", false
	}
	if s.pool == nil && len(s.m) > setScanMax {
		s.makePool()
	}
	if s.pool != nil {
		i := rand.IntN(len(s.pool.members))
		m = s.pool.members[i]
		s.remove(m, i)
		return m, true
	}
	skip := rand.IntN(len(s.m))
	for m = range s.m {
		if skip == 0 {
			break
		}
		skip--
	}
	s.remove(m, 0)
	return m, true
}

// makePool builds the pool and records in the map where each member is.
func (s *Set) makePool() {
	members := make([]string, 0, len(s.m))
	for m := range s.m {
		s.m[m] = len(members)
		members = append(members, m)
	}
	s.pool = &popPool{members: members}
}

// remove deletes m, a member of the set, which is at position i of the pool
// if there is one.
func (s *Set) remove(m string, i int) {
	delete(s.m, m)
	s.bytes -= int64(len(m))
	if s.pool == nil {
		return
	}
	if len(s.m) == 0 {
		s.pool = nil
		return
	}
	p := s.pool.members
	last := len(p) - 1
	if i != last {
		p[i] = p[last]
		s.m[p[i]] = i
	}
	p[last] = "" // let go of the string
	p = p[:last]
	// Give back a slice that is more than half unused, keeping a quarter
	// spare so that the next few changes do not copy it again.
	if cap(p) > popPoolSlackMin && len(p) < cap(p)/2 {
		p = append(make([]string, 0, len(p)+len(p)/4), p...)
	}
	s.pool.members = p
}

// bytes returns the memory the pool takes beyond the members themselves,
// which it shares with the map.
func (p *popPool) bytes() int64 {
	if p == nil {
		return 0
	}
	return int64(cap(p.members)) * popPoolSlot
}
