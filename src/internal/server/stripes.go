// Striped counters: the statistics every command updates, spread over cache
// lines by client so that commands on different cores do not keep taking
// one line from each other. INFO sums the stripes.

package server

import "sync/atomic"

// statStripe is one stripe of the server-wide counters that every command
// or every socket read and write updates, alone on its cache lines.
type statStripe struct {
	commands atomic.Int64 // total_commands_processed
	hits     atomic.Int64 // keyspace_hits
	misses   atomic.Int64 // keyspace_misses
	netIn    atomic.Int64 // total_net_input_bytes
	netOut   atomic.Int64 // total_net_output_bytes
	_        [execGatePad - 5*8]byte
}

// stripedStats holds the server's striped counters. A client always uses
// the stripe its ID picks (stripeOf), one of execGateSlots; clients without
// an ID, and work without a client, use stripe 0. A total is the sum of the
// stripes, exact once the updates it should include have returned, as with a
// single counter.
type stripedStats struct {
	// The padding keeps stripe 0 off the cache line of the field before.
	_ [execGatePad]byte
	s [execGateSlots]statStripe
}

// stripeIndex returns the stripe of client c; 0 for nil.
func stripeIndex(c *Client) int {
	if c == nil {
		return 0
	}
	return int(c.id & (execGateSlots - 1))
}

// of returns the stripe client c updates.
func (st *stripedStats) of(c *Client) *statStripe { return &st.s[stripeIndex(c)] }

// sum adds up the counter field picks from every stripe.
func (st *stripedStats) sum(field func(*statStripe) *atomic.Int64) int64 {
	var n int64
	for i := range st.s {
		n += field(&st.s[i]).Load()
	}
	return n
}

// commands is total_commands_processed.
func (st *stripedStats) commands() int64 {
	return st.sum(func(s *statStripe) *atomic.Int64 { return &s.commands })
}

// hits is keyspace_hits.
func (st *stripedStats) hits() int64 {
	return st.sum(func(s *statStripe) *atomic.Int64 { return &s.hits })
}

// misses is keyspace_misses.
func (st *stripedStats) misses() int64 {
	return st.sum(func(s *statStripe) *atomic.Int64 { return &s.misses })
}

// netIn is total_net_input_bytes.
func (st *stripedStats) netIn() int64 {
	return st.sum(func(s *statStripe) *atomic.Int64 { return &s.netIn })
}

// netOut is total_net_output_bytes.
func (st *stripedStats) netOut() int64 {
	return st.sum(func(s *statStripe) *atomic.Int64 { return &s.netOut })
}

// reset zeroes every stripe (CONFIG RESETSTAT).
func (st *stripedStats) reset() {
	for i := range st.s {
		s := &st.s[i]
		s.commands.Store(0)
		s.hits.Store(0)
		s.misses.Store(0)
		s.netIn.Store(0)
		s.netOut.Store(0)
	}
}
