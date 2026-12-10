// Combining: commands that need one shard's write lock while another
// goroutine holds it queue up and are run by that shard's current combiner.

package storage

import "time"

// A hot key makes every command on its shard wait for the same lock. With a
// plain mutex, each release has to wake the next owner and get it scheduled,
// and the lock stays idle for that whole wake-up: on one hot key the lock
// spent about two thirds of its time idle while its command work alone would
// have allowed three times the throughput.
//
// Combining takes the wake-ups off that path. A command that finds its shard
// busy pushes a Request onto the shard's stack instead of waiting for the
// lock. The goroutine that pushes onto an empty stack becomes the combiner:
// it takes the lock and runs the queued commands back to back in arrival
// order, waking each requester as its command finishes. Requesters wake in
// parallel with the combiner's next command instead of before it.
//
// A combiner hands its role to the oldest waiting request after combineMax
// commands, so its own client is not held up indefinitely under a steady
// stream from the others. It releases the lock when it does, and the new
// combiner takes it again, so the stream never holds the lock for good:
// anything waiting for the lock itself (a command over several shards, a
// reader, LockAll for a snapshot or FLUSHALL) gets a chance at it at each
// hand-over. The new combiner may still win that race, but a writer that
// keeps losing for a millisecond puts the mutex in starvation mode, which
// hands it the lock next; a waiting reader is let in at the next release.

// Op is a command, or a short run of them, that runs while its shard's write
// lock is held.
type Op interface {
	// RunLocked runs the commands and returns how many it ran. The shard's
	// write lock is held, possibly by another goroutine than the one that
	// submitted it.
	RunLocked() int
}

// combineMax is how many commands a combiner runs before it hands its role
// on; it bounds the delay combining adds to the combiner's own client.
const combineMax = 64

// handOverHook, set only by tests, runs at each hand-over between releasing
// the lock and waking the new combiner.
var handOverHook func(sh *Shard)

// Wake-up reasons sent on Request.wake.
const (
	wakeDone    = 1 // the request ran
	wakeCombine = 2 // the request is the new combiner; it must take the lock
)

// Request carries one Op through a shard's combining stack. A Request is
// reused for one submission at a time; its owner keeps it across commands.
type Request struct {
	op       Op
	next     *Request
	wake     chan int
	list     *Request // set with wakeCombine: the pending stack to run
	panicked any      // a panic from op, re-raised in the submitting goroutine
}

// NewRequest returns a reusable Request.
func NewRequest() *Request { return &Request{wake: make(chan int, 1)} }

// busy marks a shard's stack as owned by a combiner with nothing pending; a
// pushed request ends its chain with it instead of nil.
var busy Request

// Combine runs op on shard i under the shard's write lock, possibly on
// another goroutine, and returns once it has run. A panic in op is re-raised
// here after the lock is released or passed on. r must not be in use.
func (ks *Keyspace) Combine(i int, r *Request, op Op) {
	sh := ks.shards[i]
	r.op = op
	r.panicked = nil
	if sh.combining.Load() == nil && sh.mu.TryLock() {
		runOp(r)
		sh.mu.Unlock()
	} else {
		sh.submit(r)
	}
	r.op = nil
	if p := r.panicked; p != nil {
		r.panicked = nil
		panic(p)
	}
}

// submit pushes r onto the shard's combining stack and returns once r has
// run: on this goroutine if it finds the stack empty or is handed the
// combiner role, else on the combiner's.
func (sh *Shard) submit(r *Request) {
	for {
		old := sh.combining.Load()
		r.next = old
		if sh.combining.CompareAndSwap(old, r) {
			if old == nil {
				// The stack was empty: this goroutine combines.
				sh.lock(true)
				sh.combine(r, sh.combining.Swap(&busy))
				return
			}
			// Time spent queued counts as waiting for the lock, as it would
			// have been without combining.
			start := time.Now()
			why := <-r.wake
			sh.lockWait.Add(int64(time.Since(start)))
			if why == wakeCombine {
				list := r.list
				r.list = nil // not kept reachable from a reused Request
				sh.lock(true)
				sh.combine(r, list)
			}
			return
		}
	}
}

// combine runs the pending stack list and everything pushed meanwhile with
// the write lock held, then releases the lock, handing the combiner role to
// the oldest waiter if it stopped at combineMax. self is the combiner's own
// request, which is not woken.
func (sh *Shard) combine(self, list *Request) {
	ran := 0
	for {
		// The stack is newest first; run it oldest first.
		var fifo *Request
		for r := list; r != nil && r != &busy; {
			next := r.next
			r.next = fifo
			fifo = r
			r = next
		}
		for r := fifo; r != nil; {
			next := r.next
			if ran >= combineMax {
				// Hand over: r becomes the combiner for the rest of this batch.
				// The rest is rebuilt newest first, ending in busy, as a stack.
				rest := &busy
				for q := r; q != nil; {
					n := q.next
					q.next = rest
					rest = q
					q = n
				}
				r.list = rest
				sh.mu.Unlock()
				if handOverHook != nil {
					handOverHook(sh)
				}
				r.wake <- wakeCombine
				return
			}
			ran += runOp(r)
			if r != self {
				r.wake <- wakeDone
			}
			r = next
		}
		list = sh.combining.Swap(&busy)
		if list == &busy {
			if sh.combining.CompareAndSwap(&busy, nil) {
				sh.mu.Unlock()
				return
			}
			list = sh.combining.Swap(&busy)
		}
	}
}

// runOp runs r's op and returns the number of commands it ran, keeping a
// panic for the submitting goroutine so the combiner goes on and the lock is
// released.
func runOp(r *Request) (ran int) {
	defer func() {
		if p := recover(); p != nil {
			r.panicked = p
			ran = 1
		}
	}()
	return r.op.RunLocked()
}
