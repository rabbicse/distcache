// Tests for the keyspace clock helpers used on the command path.
package storage

import (
	"testing"
	"time"
)

func TestKeyspace_NowAtPrefersInjectedClock(t *testing.T) {
	ks := New(4, 1)
	real := time.Unix(1_800_000_000, 0)
	if got := ks.NowAt(real); !got.Equal(real) {
		t.Errorf("NowAt with the system clock = %v, want the reading passed in (%v)", got, real)
	}
	fake := time.Unix(1_700_000_000, 0)
	ks.SetClock(func() time.Time { return fake })
	if got := ks.NowAt(real); !got.Equal(fake) {
		t.Errorf("NowAt with an injected clock = %v, want %v", got, fake)
	}
}

// TestKeyspace_SetTimeDrivesTheLFUClock: with the system clock the LFU
// minutes come from the value cached by SetTime, not from a clock read.
func TestKeyspace_SetTimeDrivesTheLFUClock(t *testing.T) {
	ks := New(4, 1)
	base := time.Unix(1_700_000_000, 0)
	ks.SetTime(base)
	e := ks.NewEntry([]byte("v"))
	if got := ks.LFUCounter(e); got != lfuInitVal {
		t.Fatalf("fresh entry counter = %d, want %d", got, lfuInitVal)
	}
	// Three minutes later, with lfu-decay-time 1, the counter has lost 3.
	ks.SetTime(base.Add(3 * time.Minute))
	if got := ks.LFUCounter(e); got != lfuInitVal-3 {
		t.Errorf("counter after 3 minutes = %d, want %d", got, lfuInitVal-3)
	}
}
