// Microbenchmarks of pipelined requests through the whole request path (read,
// parse, dispatch, reply) without the network: the connection is in memory.
package server_test

import (
	"io"
	"net"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/resp"
)

// pipeDepth is how many requests one read of a pipeConn returns.
const pipeDepth = 16

// pipeConn is a net.Conn whose reads each return one whole pipeline, cycling
// through batches until left runs out, and whose writes are discarded.
type pipeConn struct {
	batches [][]byte
	next    int
	left    int
}

func (c *pipeConn) Read(p []byte) (int, error) {
	if c.left <= 0 {
		return 0, io.EOF
	}
	c.left--
	b := c.batches[c.next]
	c.next = (c.next + 1) % len(c.batches)
	return copy(p, b), nil
}

func (c *pipeConn) Write(p []byte) (int, error) { return len(p), nil }
func (c *pipeConn) Close() error                { return nil }
func (c *pipeConn) LocalAddr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 6379}
}
func (c *pipeConn) RemoteAddr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 50000}
}
func (c *pipeConn) SetDeadline(time.Time) error      { return nil }
func (c *pipeConn) SetReadDeadline(time.Time) error  { return nil }
func (c *pipeConn) SetWriteDeadline(time.Time) error { return nil }

// benchPipeline serves b.N requests built by req, pipeDepth per read; one op
// is one request. req gets keys scattered over benchKeyCount, as the load
// tool's random keys are.
func benchPipeline(b *testing.B, req func(dst []byte, key string) []byte) {
	s, _, keys := startBenchServer(b)
	batches := make([][]byte, 512)
	n := uint32(0)
	for i := range batches {
		for range pipeDepth {
			batches[i] = req(batches[i], keys[(n*2654435761)>>8%uint32(len(keys))])
			n++
		}
	}
	conn := &pipeConn{batches: batches, left: (b.N + pipeDepth - 1) / pipeDepth}
	b.ReportAllocs()
	b.ResetTimer()
	s.ServeConn(conn)
}

func BenchmarkPipelinePathGet(b *testing.B) {
	benchPipeline(b, func(dst []byte, key string) []byte {
		return resp.AppendCommandStrings(dst, "GET", key)
	})
}

// BenchmarkPipelinePathIncr increments counters at scattered keys, so
// consecutive requests do not batch.
func BenchmarkPipelinePathIncr(b *testing.B) {
	benchPipeline(b, func(dst []byte, key string) []byte {
		return resp.AppendCommandStrings(dst, "INCR", "counter:"+key)
	})
}

// BenchmarkPipelinePathIncrOneKey increments one counter, which runs as
// pipeline batches (batch.go).
func BenchmarkPipelinePathIncrOneKey(b *testing.B) {
	benchPipeline(b, func(dst []byte, _ string) []byte {
		return resp.AppendCommandStrings(dst, "INCR", "counter")
	})
}

// BenchmarkPipelinePathXAddOneStream appends to one stream with generated
// IDs, which runs as pipeline batches (batch.go); allocs/op shows what one
// XADD costs the collector.
func BenchmarkPipelinePathXAddOneStream(b *testing.B) {
	benchPipeline(b, func(dst []byte, _ string) []byte {
		return resp.AppendCommandStrings(dst, "XADD", "stream", "*", "f", "v")
	})
}
