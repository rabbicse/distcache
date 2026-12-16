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
	// cmds holds INFO commandstats' calls and time per stripe: cmds[i] is
	// stripe i's row, indexed by Command.statIdx-1. Each row is its own
	// allocation, so the counters of different stripes never share a line.
	// Set once by initCommands before the server runs.
	cmds [execGateSlots][]cmdCounter
}

// cmdCounter is one stripe's count of a command's calls and run time.
type cmdCounter struct {
	calls atomic.Int64
	nanos atomic.Int64
}

// initCommands numbers the commands of the table (Command.statIdx) and
// allocates their striped counters. A command left unnumbered, such as one
// built outside the table, counts in its own Calls and Nanos.
func (st *stripedStats) initCommands(table map[string]*Command) {
	n := int32(0)
	for _, cmd := range table {
		if cmd.statIdx == 0 { // a command under two names is numbered once
			n++
			cmd.statIdx = n
		}
	}
	for i := range st.cmds {
		st.cmds[i] = make([]cmdCounter, n)
	}
}

// countCall records one call of cmd by client c that ran for nanos.
func (st *stripedStats) countCall(c *Client, cmd *Command, nanos int64) {
	if row := st.cmds[stripeIndex(c)]; cmd.statIdx > 0 && int(cmd.statIdx) <= len(row) {
		ctr := &row[cmd.statIdx-1]
		ctr.calls.Add(1)
		ctr.nanos.Add(nanos)
		return
	}
	cmd.Calls.Add(1)
	cmd.Nanos.Add(nanos)
}

// callsOf returns cmd's calls and their total run time in nanoseconds,
// summed over the stripes.
func (st *stripedStats) callsOf(cmd *Command) (calls, nanos int64) {
	calls, nanos = cmd.Calls.Load(), cmd.Nanos.Load()
	if i := int(cmd.statIdx); i > 0 {
		for _, row := range st.cmds {
			if i <= len(row) {
				calls += row[i-1].calls.Load()
				nanos += row[i-1].nanos.Load()
			}
		}
	}
	return calls, nanos
}

// resetCommands zeroes every command's striped calls and time.
func (st *stripedStats) resetCommands() {
	for _, row := range st.cmds {
		for i := range row {
			row[i].calls.Store(0)
			row[i].nanos.Store(0)
		}
	}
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
