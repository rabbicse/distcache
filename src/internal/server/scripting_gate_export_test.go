// Test access to the script gate.
package server

// HoldScripts keeps scripts that may write from starting until release is
// called, so that a test can queue them in a known order.
func (s *Server) HoldScripts() (release func()) {
	s.keyspace.HoldSnapshots()
	return s.keyspace.ReleaseSnapshots
}

// ScriptsAtGate returns how many scripts are at the script gate: the queued
// ones, plus one for the script ahead of them while the gate is busy. It is
// exact until the first script has run.
func (s *Server) ScriptsAtGate() int {
	g := &s.scripts.gate
	g.mu.Lock()
	defer g.mu.Unlock()
	n := len(g.waiting)
	if g.busy {
		n++
	}
	return n
}
