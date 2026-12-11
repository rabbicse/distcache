// Test access to pipeline batching.
package server

import "time"

// SetBatchHook makes f see the size of every pipeline batch that runs. Call
// it with nil to remove it, and only while no client is connected.
func SetBatchHook(f func(n int)) { batchHook = f }

// BatchAdmitsDuringFailover reports whether a batched INCR would be admitted
// while FAILOVER is holding back writes.
func (s *Server) BatchAdmitsDuringFailover() (before, during bool) {
	cmd := s.lookupCommand([]byte("incr"))
	before = s.batchAdmits(&Client{}, cmd, time.Now())
	s.failoverPaused.Store(true)
	defer s.failoverPaused.Store(false)
	return before, s.batchAdmits(&Client{}, cmd, time.Now())
}
