// Reply coalescing (reply-coalesce): before a pipelining client's replies
// are written, look once more for input that arrived meanwhile, so a
// pipeline split across TCP segments is answered with one write.

package server

import (
	"runtime"
	"time"
)

// coalesceMaxReply is the reply size past which replies are written without
// looking for more input; flushBatch's own bound.
const coalesceMaxReply = 64 * 1024

// coalesceReadSize is the most one look for more input reads.
const coalesceReadSize = 16 << 10

// coalesceReplies is called by flushBatch when the client's input is used up
// and its replies are about to be written. With reply-coalesce yes, when the
// client sent more than one command since its last write (it pipelines), it
// yields the processor once and then reads, without waiting, whatever input
// has arrived. It reports true when it read some: flushBatch then keeps the
// replies buffered and the loop runs the new commands first. It looks once
// per write, and never for a reply in progress or over coalesceMaxReply, so
// a client that does not pipeline costs one counter and one compare.
func (s *Server) coalesceReplies(c *Client) bool {
	if c.batchCmds < 2 || c.coalesced || c.in == nil || c.writer.Len() == 0 ||
		c.writer.Len() > coalesceMaxReply || c.writer.MidReply() || !s.cfg.ReplyCoalesce.Load() {
		return false
	}
	c.coalesced = true
	c.clockEnd = time.Time{} // the yield below can take a while: read the clock again
	runtime.Gosched()
	n := c.in.readNow(c.conn)
	if n > 0 {
		s.stats.replyCoalesced.Add(1)
	}
	return n > 0
}
