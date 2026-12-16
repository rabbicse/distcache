// Test access to scripts that run on their declared keys' shards
// (scripting_keys.go).
package server

// HoldShardOf write-locks the shard of key, as a command on that key would,
// until release is called.
func (s *Server) HoldShardOf(key string) (release func()) {
	idx := []int{s.keyspace.ShardOf(key)}
	s.keyspace.Lock(idx, true)
	return func() { s.keyspace.Unlock(idx, true) }
}

// SameShard reports whether keys a and b are in one shard.
func (s *Server) SameShard(a, b string) bool {
	return s.keyspace.ShardOf(a) == s.keyspace.ShardOf(b)
}

// ScriptKeysOnly reports whether the cached script sha may run on its
// declared keys' shards, and whether it is cached at all.
func (s *Server) ScriptKeysOnly(sha string) (keysOnly, cached bool) {
	sc := s.scripts.cached([]byte(sha), true)
	if sc == nil {
		return false, false
	}
	return sc.keysOnly, true
}

// ForceKeysOnly marks the cached script sha as one that runs on its declared
// keys' shards whatever the analysis said, so a test can reach the check
// redisCall makes of every command such a script runs. It reports whether
// the script is cached.
func (s *Server) ForceKeysOnly(sha string) bool {
	e := s.scripts
	e.mu.Lock()
	defer e.mu.Unlock()
	sc := e.scripts[sha]
	if sc == nil {
		return false
	}
	// Entries are not changed once cached: replace it with a copy.
	cp := *sc
	cp.keysOnly = true
	e.scripts[sha] = &cp
	if e.bodies[cp.body] == sc {
		e.bodies[cp.body] = &cp
	}
	return true
}
