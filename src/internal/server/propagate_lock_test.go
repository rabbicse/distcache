// Tests for the propagator mutex discipline: every acquisition goes through
// lock, unlock or tryDrain, lock drains every pushed unit, and a capped
// tryDrain hands the rest to the drain goroutine, and writers wait for mu
// once maxPendingBytes are pending.

package server

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/resp"
)

// TestPropagatorLock_OnlyThroughHelpers fails when any non-test file in the
// package locks, unlocks or try-locks the propagator's mu directly instead
// of going through propagator.lock and propagator.unlock. Calls inside the
// helpers themselves (lock, unlock, tryDrain) are allowed. The check is
// textual on the AST: the receiver of mu must be p, or an expression ending
// in "propagator", so r.mu, sh.mu and ackMu are never flagged.
func TestPropagatorLock_OnlyThroughHelpers(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	allowed := map[string]bool{"lock": true, "unlock": true, "tryDrain": true}
	methods := map[string]bool{"Lock": true, "Unlock": true, "TryLock": true, "RLock": true, "RUnlock": true}
	fset := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			if fd.Recv != nil && allowed[fd.Name.Name] {
				continue
			}
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || !methods[sel.Sel.Name] {
					return true
				}
				mu, ok := sel.X.(*ast.SelectorExpr)
				if !ok || mu.Sel.Name != "mu" {
					return true
				}
				x := types.ExprString(mu.X)
				if x == "p" || strings.HasSuffix(x, "propagator") {
					t.Errorf("%s: %s.mu.%s called directly; use %s.lock/unlock",
						fset.Position(call.Pos()), x, sel.Sel.Name, x)
				}
				return true
			})
		}
	}
}

// pushWhileHeld returns a propagator whose stream is on, with n SET units
// pushed while its mu was held (so none was drained), and mu released
// without draining. It holds the units on its pending stack. n must keep the
// backlog under maxPendingBytes (about 40 bytes a unit), or the push blocks.
func pushWhileHeld(t *testing.T, n int) *propagator {
	t.Helper()
	s := New(config.Default(), nil)
	t.Cleanup(func() { _ = s.Shutdown(false) })
	p := s.propagator
	p.mu.Lock()
	p.everActive.Store(true)
	p.stream.reset(p.offset)
	for i := range n {
		p.propagate(setCmds("k"+strconv.Itoa(i)), false)
	}
	p.mu.Unlock()
	if p.pending.Load() == nil {
		t.Fatal("no unit pending after pushing under a held mu")
	}
	return p
}

// TestPropagatorLock_DrainsEveryPushedUnit checks that lock drains every
// unit pushed before it, beyond drainCap, so a snapshot cut or WAIT taken
// under lock sees them all, and that the stream holds them in push order.
func TestPropagatorLock_DrainsEveryPushedUnit(t *testing.T) {
	const n = 4 * drainCap
	p := pushWhileHeld(t, n)
	p.lock()
	pending, fed, pushed := p.pending.Load(), p.fedBytes.Load(), p.pushedBytes.Load()
	end := p.stream.end.Load()
	p.unlock()
	if pending != nil || fed != pushed {
		t.Fatalf("after lock: pending=%v fed=%d pushed=%d, want nothing pending and fed == pushed", pending != nil, fed, pushed)
	}
	var want []byte
	want = append(want, selectFrames[0]...)
	for i := range n {
		want = resp.AppendCommand(want, []byte("SET"), []byte("k"+strconv.Itoa(i)), []byte("xxx"))
	}
	if end != int64(len(want)) {
		t.Fatalf("stream end %d, want %d", end, len(want))
	}
	cur, _ := p.stream.cursorAt(0)
	got := make([]byte, 0, len(want))
	for _, b := range cur.appendBuffers(nil, end, len(want), 1<<20) {
		got = append(got, b...)
	}
	if !bytes.Equal(got, want) {
		t.Fatal("stream bytes differ from the pushed units in push order")
	}
}

// TestPropagator_TryDrainHandsOverAfterCap checks that a writer draining for
// others stops after drainCap units and the drain goroutine finishes the
// rest, so nothing stays pending.
func TestPropagator_TryDrainHandsOverAfterCap(t *testing.T) {
	p := pushWhileHeld(t, 5*drainCap)
	p.tryDrain()
	if p.pending.Load() == nil {
		t.Log("tryDrain emptied the stack itself (the drain goroutine raced it)")
	}
	deadline := time.Now().Add(2 * time.Second)
	for p.pending.Load() != nil || p.fedBytes.Load() != p.pushedBytes.Load() {
		if time.Now().After(deadline) {
			t.Fatalf("units still pending after 2s: fed=%d pushed=%d", p.fedBytes.Load(), p.pushedBytes.Load())
		}
		time.Sleep(time.Millisecond)
	}
}

// TestPropagate_BackpressureBoundsPending checks that while mu is held,
// writers stop pushing once maxPendingBytes are pending and wait for mu, so
// a slow drain cannot grow the stack without bound, and that they finish
// once mu is released.
func TestPropagate_BackpressureBoundsPending(t *testing.T) {
	s := New(config.Default(), nil)
	t.Cleanup(func() { _ = s.Shutdown(false) })
	p := s.propagator
	p.mu.Lock()
	p.everActive.Store(true)
	p.stream.reset(p.offset)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := range 4 * maxPendingBytes / 32 {
			p.propagate(setCmds("k"+strconv.Itoa(i)), false)
		}
	}()
	time.Sleep(200 * time.Millisecond)
	select {
	case <-done:
		p.mu.Unlock()
		t.Fatal("the writer pushed everything while mu was held: no backpressure")
	default:
	}
	backlog := p.pushedBytes.Load() - p.fedBytes.Load()
	p.unlock()
	<-done
	if backlog > maxPendingBytes+64 {
		t.Fatalf("backlog %d bytes while mu was held, want at most about %d", backlog, maxPendingBytes)
	}
	p.lock()
	pending := p.pending.Load()
	p.unlock()
	if pending != nil || p.fedBytes.Load() != p.pushedBytes.Load() {
		t.Fatalf("units left after the writer finished: fed=%d pushed=%d", p.fedBytes.Load(), p.pushedBytes.Load())
	}
}

// TestPropagator_AlwaysWithoutAOFPushes checks that appendfsync always with
// no AOF open (only a replication stream) does not take the inline path,
// which waits for ioMu and mu on every write: with mu held, a write must
// still return, its unit left pending, and the next lock drains it.
func TestPropagator_AlwaysWithoutAOFPushes(t *testing.T) {
	s := New(config.Default(), nil)
	t.Cleanup(func() { _ = s.Shutdown(false) })
	p := s.propagator
	p.setAppendFsync("always")
	p.mu.Lock()
	p.everActive.Store(true)
	p.stream.reset(p.offset)
	done := make(chan struct{})
	go func() {
		defer close(done)
		p.propagate(setCmds("k"), false)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		p.mu.Unlock()
		<-done
		t.Fatal("a write with appendfsync always and no AOF waited for the propagator mutex")
	}
	p.mu.Unlock()
	p.lock()
	fed, pushed := p.fedBytes.Load(), p.pushedBytes.Load()
	p.unlock()
	if pushed == 0 || fed != pushed {
		t.Fatalf("after lock: fed=%d pushed=%d, want the pushed unit drained", fed, pushed)
	}
}
