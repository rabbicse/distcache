// Pending edit plans: a Saved plan waits here, bound to the browser session,
// until the user presses Confirm.

package web

import (
	"time"

	"github.com/rabbicse/distcache/src/internal/web/edit"
)

const (
	// pendingTTL is how long a Saved plan may wait for Confirm.
	pendingTTL = 5 * time.Minute
	// maxPending is how many plans one session keeps; the oldest is evicted.
	maxPending = 32
)

// pendingPlan is a Saved plan waiting for Confirm.
type pendingPlan struct {
	plan edit.Plan
	db   int
	made time.Time
	// card is the Settings card a server action came from; "" otherwise.
	card string
}

// putPending stores p for database db and returns the single-use id that
// confirms it. When the session already holds maxPending plans the oldest is
// dropped.
func (s *session) putPending(p edit.Plan, db int, now time.Time) string {
	return s.putPendingFor(p, db, now, "")
}

// putPendingFor is putPending for a plan made on the Settings card card,
// which the confirm step refreshes after the plan ran.
func (s *session) putPendingFor(p edit.Plan, db int, now time.Time, card string) string {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	if s.pending == nil {
		s.pending = make(map[string]pendingPlan)
	}
	for len(s.pendingOrder) >= maxPending {
		delete(s.pending, s.pendingOrder[0])
		s.pendingOrder = s.pendingOrder[1:]
	}
	id := randomToken()
	s.pending[id] = pendingPlan{plan: p, db: db, made: now, card: card}
	s.pendingOrder = append(s.pendingOrder, id)
	return id
}

// takePending removes and returns the plan stored under id. It reports false
// when the id is unknown, already taken, or older than pendingTTL at now.
func (s *session) takePending(id string, now time.Time) (pendingPlan, bool) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	pp, ok := s.pending[id]
	if !ok {
		return pendingPlan{}, false
	}
	delete(s.pending, id)
	for i, o := range s.pendingOrder {
		if o == id {
			s.pendingOrder = append(s.pendingOrder[:i], s.pendingOrder[i+1:]...)
			break
		}
	}
	if now.Sub(pp.made) > pendingTTL {
		return pendingPlan{}, false
	}
	return pp, true
}

// clearPending drops every pending plan, as when the session closes.
func (s *session) clearPending() {
	s.pendingMu.Lock()
	s.pending, s.pendingOrder = nil, nil
	s.pendingMu.Unlock()
}
