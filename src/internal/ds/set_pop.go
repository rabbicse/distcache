// Taking random members out of a set.

package ds

import (
	"math/rand/v2"
	"slices"
	"strings"
)

const (
	// setScanMax is the largest set Pop picks from by walking the map. A
	// larger one gets a popPool.
	setScanMax = 32
	// popPoolShrinkMin is the smallest slice capacity a popPool bothers to
	// give back.
	popPoolShrinkMin = 1024
)

// popPool lets Pop choose a member of a large set at random in constant time.
//
// A Go map cannot do that. The one way to a random member is to iterate from
// a random position, which walks every empty slot on the way, and a map never
// shrinks: the further a set is drained, the longer each pop takes. It also
// favours the members that follow a run of empty slots.
//
// The pool is a slice of the members, made by the first Pop, so sets that are
// never popped pay nothing for it. members holds each member of the set
// exactly once, and besides those only the ones in removed: members that
// left the set other than through Pop. Noting them there saves Rem from
// searching the slice. They never outnumber the set's members.
type popPool struct {
	members []string
	removed map[string]struct{}
}

// Pop removes a member chosen uniformly at random and returns it. ok is false
// when the set is empty.
func (s *Set) Pop() (m string, ok bool) {
	if len(s.m) == 0 {
		return "", false
	}
	if s.pool == nil && len(s.m) > setScanMax {
		s.pool = &popPool{members: s.Members()}
	}
	if s.pool != nil {
		m = s.pool.take()
	} else {
		skip := rand.IntN(len(s.m))
		for m = range s.m {
			if skip == 0 {
				break
			}
			skip--
		}
	}
	delete(s.m, m)
	s.bytes -= int64(len(m))
	if s.pool != nil {
		s.pool.trim(len(s.m))
	}
	return m, true
}

// take removes a random member of the set from the pool and returns it. The
// set must not be empty. At least half of the slice is in the set, so this
// takes two tries on average at the very worst.
func (p *popPool) take() string {
	for {
		i, last := rand.IntN(len(p.members)), len(p.members)-1
		m := p.members[i]
		p.members[i], p.members[last] = p.members[last], ""
		p.members = p.members[:last]
		if _, gone := p.removed[m]; !gone {
			return m
		}
		delete(p.removed, m)
	}
}

// add records that m, which was not in the set, joined it.
func (p *popPool) add(m string) {
	if _, ok := p.removed[m]; ok {
		delete(p.removed, m) // the slice still has it
		return
	}
	p.members = append(p.members, m)
}

// remove records that m left the set, which has live members now.
func (p *popPool) remove(m string, live int) {
	if p.removed == nil {
		p.removed = make(map[string]struct{})
	}
	// A clone, so that Rem's argument does not escape: the caller usually
	// converts it from the request's bytes without allocating.
	p.removed[strings.Clone(m)] = struct{}{}
	p.trim(live)
}

// trim drops the removed members once they outnumber the live ones, and gives
// back most of a slice that is mostly unused. Both cost no more than the
// removals that led to them.
func (p *popPool) trim(live int) {
	if len(p.removed) > live {
		p.members = slices.DeleteFunc(p.members, func(m string) bool {
			_, gone := p.removed[m]
			return gone
		})
		p.removed = nil
	}
	if cap(p.members) >= popPoolShrinkMin && len(p.members) < cap(p.members)/4 {
		p.members = append(make([]string, 0, 2*len(p.members)), p.members...)
	}
}
