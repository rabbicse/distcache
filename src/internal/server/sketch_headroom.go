// The maxmemory limit on creating a sketch.

package server

// fitsMaxmemory reports whether a new value of size bytes fits in what is
// left under maxmemory. The denyoom check that runs before a command only
// asks whether memory is already over the limit, while one CMS.INITBYDIM or
// TOPK.RESERVE can ask for gigabytes.
//
// It is always true without maxmemory, and for commands replayed from the
// master or the AOF: the value exists at the source, and refusing it would
// leave this server's data different.
func (c *Ctx) fitsMaxmemory(size uint64) bool {
	limit := c.server.cfg.MaxMemory.Load()
	if limit <= 0 || c.isMaster || c.server.loading.Load() {
		return true
	}
	free := limit - c.server.evictionMemory()
	return free > 0 && size <= uint64(free)
}
