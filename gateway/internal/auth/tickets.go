// Subscription tickets: a browser's EventSource cannot send an
// Authorization header, so the page first trades its token for a ticket
// (POST /v1/tickets) and opens the stream with ?ticket=. A ticket is random,
// single-use, valid for one channel and expires in seconds, so one that
// lands in a log or browser history is worthless.

package auth

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"sync"
	"time"
)

// ErrTooManyTickets is returned when the outstanding ticket cap is reached.
var ErrTooManyTickets = errors.New("too many outstanding tickets")

type ticket struct {
	grant   string
	channel string
	expires time.Time
}

// Tickets issues and redeems subscription tickets.
type Tickets struct {
	ttl time.Duration
	max int

	mu sync.Mutex
	m  map[string]ticket
}

// NewTickets returns a ticket book whose tickets live for ttl, with at most
// max outstanding.
func NewTickets(ttl time.Duration, max int) *Tickets {
	return &Tickets{ttl: ttl, max: max, m: map[string]ticket{}}
}

// TTL returns how long a ticket is valid.
func (t *Tickets) TTL() time.Duration { return t.ttl }

// Issue returns a new ticket for grant name and channel (the client's
// channel name, before the prefix).
func (t *Tickets) Issue(grant, channel string, now time.Time) (string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.m) >= t.max {
		for k, v := range t.m {
			if now.After(v.expires) {
				delete(t.m, k)
			}
		}
		if len(t.m) >= t.max {
			return "", ErrTooManyTickets
		}
	}
	var raw [24]byte
	_, _ = rand.Read(raw[:]) // crypto/rand.Read never fails
	id := base64.RawURLEncoding.EncodeToString(raw[:])
	t.m[id] = ticket{grant: grant, channel: channel, expires: now.Add(t.ttl)}
	return id, nil
}

// Redeem consumes a ticket and returns the grant name it was issued to. It
// fails when the ticket is unknown, used, expired or for another channel.
func (t *Tickets) Redeem(id, channel string, now time.Time) (grant string, ok bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	tk, found := t.m[id]
	if !found {
		return "", false
	}
	delete(t.m, id)
	if now.After(tk.expires) || tk.channel != channel {
		return "", false
	}
	return tk.grant, true
}
