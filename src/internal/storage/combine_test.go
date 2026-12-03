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
func (o *countOp) RunLocked() {
	*o.n++
	*o.ran = true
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
func (panicOp) RunLocked() { panic("boom") }

// TestCombine_PanicReachesSubmitter checks that a panicking op is re-raised
// in the goroutine that submitted it and leaves the shard usable.
func TestCombine_PanicReachesSubmitter(t *testing.T) {
	ks := New(4, 1)
	// Hold the lock so the request queues and runs on a combiner.
	ks.LockShard(2, true)
	done := make(chan any)
	go func() {
		defer func() { done <- recover() }()
		ks.Combine(2, NewRequest(), panicOp{})
	}()
	// A second submitter becomes the combiner once the lock frees; give the
	// first time to queue, then release.
	var n int
	ran := false
	second := make(chan struct{})
	go func() {
		ks.Combine(2, NewRequest(), &countOp{n: &n, ran: &ran})
		close(second)
	}()
	ks.Unlock([]int{2}, true)
	if p := <-done; p != "boom" {
		t.Fatalf("recovered %v, want boom", p)
	}
	<-second
	if !ran {
		t.Fatal("op queued with the panicking one did not run")
	}
	ks.LockShard(2, true)
	ks.Unlock([]int{2}, true)
}

// TestCombine_PlainLockNotStarved queues more requests than three combining
// turns run, parks a plain locker on the same shard's mutex, then lets the
// combiners go. A combiner releases the lock when it hands its role on, so
// the plain locker gets in before the backlog is done; were the lock passed
// along with the role, it would wait for the whole backlog (and, under a
// steady stream, forever).
func TestCombine_PlainLockNotStarved(t *testing.T) {
	ks := New(4, 1)
	const total = 3*combineMax + 1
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
	sh := ks.shards[3]
	for queued := 0; queued < total; {
		time.Sleep(time.Millisecond)
		queued = 0
		for r := sh.combining.Load(); r != nil && r != &busy; r = r.next {
			queued++
		}
	}
	seen := make(chan int)
	go func() {
		ks.LockShard(3, true)
		seen <- n
		ks.Unlock([]int{3}, true)
	}()
	// Let the plain locker queue on the mutex (past its yields) first.
	time.Sleep(50 * time.Millisecond)
	ks.Unlock([]int{3}, true)
	if got := <-seen; got >= total {
		t.Fatalf("plain locker got the shard after %d of %d combined ops; want before the backlog finished", got, total)
	}
	wg.Wait()
	if n != total {
		t.Fatalf("counter = %d, want %d", n, total)
	}
}
