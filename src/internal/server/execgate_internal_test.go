// Tests of the execution gate (execgate.go).

package server

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"
)

// TestExecGate_CloseWaitsForCommands checks that close returns only once
// every admitted command has left, and that a command arriving while the
// gate is closed waits for open instead of being admitted.
func TestExecGate_CloseWaitsForCommands(t *testing.T) {
	var g execGate
	g.enter(1)
	g.enter(66) // another client on the same slot
	closed := make(chan struct{})
	go func() {
		g.close()
		close(closed)
	}()
	select {
	case <-closed:
		t.Fatal("close returned with two commands in flight")
	case <-time.After(20 * time.Millisecond):
	}
	g.leave(1)
	select {
	case <-closed:
		t.Fatal("close returned with one command in flight")
	case <-time.After(20 * time.Millisecond):
	}
	g.leave(66)
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("close did not return once the commands left")
	}

	admitted := make(chan struct{})
	go func() {
		g.enter(7)
		close(admitted)
	}()
	select {
	case <-admitted:
		t.Fatal("a command was admitted while the gate was closed")
	case <-time.After(20 * time.Millisecond):
	}
	g.open()
	select {
	case <-admitted:
	case <-time.After(5 * time.Second):
		t.Fatal("a waiting command was not admitted after open")
	}
	g.leave(7)
	if g.inFlight() {
		t.Fatal("commands still counted after all left")
	}
}

// TestExecGate_NoCommandWhileClosed runs many clients through the gate while
// it is closed and opened again and again, and checks that no command is
// ever inside while it is closed.
func TestExecGate_NoCommandWhileClosed(t *testing.T) {
	var g execGate
	var inside atomic.Int64
	var isClosed atomic.Bool
	var bad atomic.Int64
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for id := range int64(16) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				g.enter(id)
				inside.Add(1)
				if isClosed.Load() {
					bad.Add(1)
				}
				inside.Add(-1)
				g.leave(id)
			}
		}()
	}
	for range 200 {
		g.close()
		isClosed.Store(true)
		if n := inside.Load(); n != 0 {
			t.Errorf("%d commands inside a closed gate", n)
		}
		time.Sleep(50 * time.Microsecond)
		isClosed.Store(false)
		g.open()
	}
	close(stop)
	wg.Wait()
	if n := bad.Load(); n != 0 {
		t.Fatalf("%d commands ran while the gate was closed", n)
	}
}

// TestExecGate_SlotsApart checks the layout the gate relies on: counters
// 128 bytes apart, and closed that far from the last one.
func TestExecGate_SlotsApart(t *testing.T) {
	var g execGate
	if n := unsafe.Sizeof(g.slots[0]); n != execGatePad {
		t.Fatalf("slot size %d, want %d", n, execGatePad)
	}
	if unsafe.Offsetof(g.slots) < execGatePad {
		t.Fatalf("first counter at offset %d, want at least %d", unsafe.Offsetof(g.slots), execGatePad)
	}
	last := unsafe.Offsetof(g.slots) + (execGateSlots-1)*execGatePad
	if unsafe.Offsetof(g.closed)-last < execGatePad {
		t.Fatalf("closed %d bytes after the last counter, want at least %d", unsafe.Offsetof(g.closed)-last, execGatePad)
	}
}
