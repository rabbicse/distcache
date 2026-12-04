// Benchmark and allocation guard for propagate with attached replica
// readers: the cost of one propagate must not grow with the replica count and
// must not allocate.

package server

import (
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/rabbicse/distcache/src/internal/config"
)

// attachNullReader starts a reader on p's replication stream that follows the
// end with no I/O, like a replica writer without a socket. The returned stop
// ends it and waits for its goroutine to exit.
func attachNullReader(p *propagator) (stop func()) {
	var dead atomic.Bool
	done := make(chan struct{})
	p.mu.Lock()
	cur, ok := p.stream.cursorAt(p.stream.end.Load())
	p.mu.Unlock()
	if !ok {
		panic("attachNullReader: no cursor at end")
	}
	go func() {
		defer close(done)
		for !dead.Load() {
			e := p.stream.end.Load()
			if e == cur.pos {
				p.stream.wait(cur.pos, &dead)
				continue
			}
			cur.advance(e - cur.pos)
		}
		cur = replCursor{}
	}()
	return func() {
		dead.Store(true)
		p.stream.wakeAll()
		<-done
	}
}

// newBenchPropagator returns a propagator whose stream is on with n null
// readers attached, and a cleanup that stops them.
func newBenchPropagator(tb testing.TB, n int) *propagator {
	s := New(config.Default(), nil)
	p := s.propagator
	p.mu.Lock()
	p.everActive.Store(true)
	p.stream.reset(p.offset)
	p.mu.Unlock()
	for range n {
		tb.Cleanup(attachNullReader(p))
	}
	return p
}

// setCmds returns one SET command for key.
func setCmds(key string) []propagatedCommand {
	return []propagatedCommand{{db: 0, args: [][]byte{[]byte("SET"), []byte(key), []byte("xxx")}}}
}

// BenchmarkPropagateReplicas measures propagate under parallel writers with
// 0 to 8 replica readers; ns/op should stay flat as readers are added.
func BenchmarkPropagateReplicas(b *testing.B) {
	for _, n := range []int{0, 1, 2, 4, 8} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			p := newBenchPropagator(b, n)
			var gid atomic.Int64
			b.ReportAllocs()
			b.ResetTimer()
			b.RunParallel(func(pb *testing.PB) {
				cmds := setCmds("key:" + strconv.FormatInt(gid.Add(1), 10))
				for pb.Next() {
					p.propagate(cmds, false)
				}
			})
		})
	}
}

// TestPropagate_ZeroAllocsWithReaders checks that propagate allocates nothing
// with and without replica readers attached.
func TestPropagate_ZeroAllocsWithReaders(t *testing.T) {
	for _, n := range []int{0, 4} {
		t.Run(strconv.Itoa(n), func(t *testing.T) {
			p := newBenchPropagator(t, n)
			cmds := setCmds("key:0")
			got := testing.AllocsPerRun(2000, func() { p.propagate(cmds, false) })
			if got != 0 {
				t.Fatalf("propagate with %d readers: %v allocs/op, want 0", n, got)
			}
		})
	}
}
