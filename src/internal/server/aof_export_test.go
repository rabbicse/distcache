package server

// BreakAOF closes the AOF's file descriptor behind the propagator's back, so
// every later AOF write fails as it would on a dead disk.
func (s *Server) BreakAOF() error {
	p := s.propagator
	p.ioMu.Lock()
	defer p.ioMu.Unlock()
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.aofFile.Close()
}

// PauseAOFWriter stops (on) or resumes the background AOF writer goroutine,
// so a test can see whether the reply path itself hands buffered AOF bytes to
// the kernel before it acknowledges a write.
func (s *Server) PauseAOFWriter(on bool) { s.propagator.writerPaused.Store(on) }

// HoldAOFRewrite marks an AOF rewrite as running until the returned function
// is called, as if BGREWRITEAOF were in progress.
func (s *Server) HoldAOFRewrite() (release func()) {
	if !s.aofRewriting.CompareAndSwap(false, true) {
		panic("HoldAOFRewrite: a rewrite is already running")
	}
	return func() { s.aofRewriting.Store(false) }
}
