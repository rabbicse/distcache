// Tests for shard combining (Keyspace.Combine).

package storage

import (
	"sync"
	"testing"
	"time"
)

// countOp increments a counter that only the shard lock guards, and records
// which goroutine slot ran last so the test sees ordering per submitter.
type countOp struct {
	n   *int
	ran *bool
}

// RunLocked implements Op.
func (o *countOp) RunLocked() int {
	*o.n++
	*o.ran = true
	return 1
}

// TestCombine_ManyGoroutinesOneShard hammers one shard from many goroutines,
// so requests queue, combiners run batches and hand their role on. Every
// increment must land exactly once (the race detector checks the counter is
// only touched under the lock), and each Combine returns after its op ran.
func TestCombine_ManyGoroutinesOneShard(t *testing.T) {
	ks := New(4, 1)
	const workers, each = 32, 2000
	var n int
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := NewRequest()
			for range each {
				ran := false
				ks.Combine(0, r, &countOp{n: &n, ran: &ran})
				if !ran {
					t.Error("Combine returned before its op ran")
					return
				}
			}
		}()
	}
	wg.Wait()
	ks.LockShard(0, true)
	got := n
	ks.Unlock([]int{0}, true)
	if got != workers*each {
		t.Fatalf("counter = %d, want %d", got, workers*each)
	}
	if p := ks.shards[0].combining.Load(); p != nil {
		t.Fatalf("combining stack not empty after all requests: %p", p)
	}
}

// TestCombine_MixedWithPlainLocks checks that combined writes and ordinary
// Lock/Unlock users of the same shard exclude each other.
func TestCombine_MixedWithPlainLocks(t *testing.T) {
	ks := New(4, 1)
	var n int
	var wg sync.WaitGroup
	for g := range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := NewRequest()
			for range 1000 {
				if g%2 == 0 {
					ran := false
					ks.Combine(1, r, &countOp{n: &n, ran: &ran})
				} else {
					ks.Lock([]int{1}, true)
					n++
					ks.Unlock([]int{1}, true)
				}
			}
		}()
	}
	wg.Wait()
	if n != 16*1000 {
		t.Fatalf("counter = %d, want %d", n, 16*1000)
	}
}

// panicOp panics while the shard lock is held.
type panicOp struct{}

// RunLocked implements Op.
func (panicOp) RunLocked() int { panic("boom") }

// waitQueued waits until n requests sit on shard sh's combining stack.
func waitQueued(t *testing.T, sh *Shard, n int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		queued := 0
		for r := sh.combining.Load(); r != nil && r != &busy; r = r.next {
			queued++
		}
		if queued >= n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d of %d requests queued", queued, n)
		}
		time.Sleep(time.Millisecond)
	}
}

// TestCombine_PanicReachesSubmitter checks that an op panicking on another
// goroutine's combiner is re-raised in the goroutine that submitted it, that
// the combiner goes on with the rest, and that the shard stays usable.
func TestCombine_PanicReachesSubmitter(t *testing.T) {
	ks := New(4, 1)
	sh := ks.shards[2]
	// Hold the lock so both requests queue. The first becomes the combiner,
	// so the panicking op, queued second, runs on its goroutine.
	ks.LockShard(2, true)
	var n int
	ran := false
	first := make(chan struct{})
	go func() {
		ks.Combine(2, NewRequest(), &countOp{n: &n, ran: &ran})
		close(first)
	}()
	waitQueued(t, sh, 1)
	done := make(chan any)
	go func() {
		defer func() { done <- recover() }()
		ks.Combine(2, NewRequest(), panicOp{})
	}()
	waitQueued(t, sh, 2)
	ks.Unlock([]int{2}, true)
	if p := <-done; p != "boom" {
		t.Fatalf("recovered %v, want boom", p)
	}
	<-first
	if !ran {
		t.Fatal("the combiner's own op did not run")
	}
	ks.LockShard(2, true)
	ks.Unlock([]int{2}, true)
}

// TestCombine_HandOverReleasesLock queues more requests than three combining
// turns run and checks, at each hand-over, that the shard's lock is free:
// were it passed along with the combiner role, a plain locker could wait for
// the whole stream.
func TestCombine_HandOverReleasesLock(t *testing.T) {
	ks := New(4, 1)
	sh := ks.shards[3]
	const total = 3*combineMax + 1
	handOvers, held := 0, 0
	handOverHook = func(h *Shard) {
		handOvers++
		if !h.mu.TryLock() {
			held++
			return
		}
		h.mu.Unlock()
	}
	t.Cleanup(func() { handOverHook = nil })
	var n int
	ks.LockShard(3, true)
	var wg sync.WaitGroup
	for range total {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ran := false
			ks.Combine(3, NewRequest(), &countOp{n: &n, ran: &ran})
		}()
	}
	waitQueued(t, sh, total)
	ks.Unlock([]int{3}, true)
	wg.Wait()
	if n != total {
		t.Fatalf("counter = %d, want %d", n, total)
	}
	if handOvers != 3 || held != 0 {
		t.Fatalf("%d hand-overs, lock held at %d; want 3, 0", handOvers, held)
	}
}

// TestCombine_PlainLockerGetsInUnderStream keeps a shard's combiners busy
// with a steady stream and checks that a plain locker still gets the shard.
func TestCombine_PlainLockerGetsInUnderStream(t *testing.T) {
	ks := New(4, 1)
	var n int
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := NewRequest()
			for {
				select {
				case <-stop:
					return
				default:
				}
				ran := false
				ks.Combine(0, r, &countOp{n: &n, ran: &ran})
			}
		}()
	}
	got := make(chan struct{})
	go func() {
		for range 100 {
			ks.LockShard(0, true)
			n++
			ks.Unlock([]int{0}, true)
		}
		close(got)
	}()
	select {
	case <-got:
	case <-time.After(10 * time.Second):
		t.Fatal("plain locker did not get the shard 100 times in 10s")
	}
	close(stop)
	wg.Wait()
}
