// Internal tests of the access data (LRU clock, LFU counter) that SET and the
// other commands that replace a string leave on a key they overwrite. Redis
// touches the key in each lookup the command makes and its dbSetValue carries
// old->lru over to the new value, so OBJECT FREQ is the old counter plus one
// increment per lookup and OBJECT IDLETIME is 0. A plain SET under a policy
// other than LFU skips the full touch of its lookup and stores only the LRU
// clock; these tests check that nothing observable differs from Redis.

package server

import (
	"strconv"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/storage"
)

// peekEntry returns the entry of key in database 0 of s, without expiry
// handling or touching it.
func peekEntry(s *Server, key string) *storage.Entry {
	db := s.newDB(nil, false, time.Now().UnixMilli())
	return db.Peek(key)
}

// overwriteForm is one command that replaces the value of key "k" (or, for
// SET NX, leaves it), with the number of lookups Redis makes of the key,
// each of which touches it.
type overwriteForm struct {
	name    string
	args    []string
	touches uint32
}

// overwriteForms lists the forms of SET, GETSET, SETEX, PSETEX, MSET and
// MSETEX checked against Redis's lookups (t_string.c, db.c setKeyByLink).
func overwriteForms() []overwriteForm {
	pxat := strconv.FormatInt(time.Now().Add(time.Hour).UnixMilli(), 10)
	return []overwriteForm{
		{"set", []string{"SET", "k", "v2"}, 1},
		{"set keepttl", []string{"SET", "k", "v2", "KEEPTTL"}, 1},
		{"set pxat", []string{"SET", "k", "v2", "PXAT", pxat}, 1},
		{"set xx", []string{"SET", "k", "v2", "XX"}, 1},
		{"set nx", []string{"SET", "k", "v2", "NX"}, 1},
		{"set get", []string{"SET", "k", "v2", "GET"}, 2},
		{"set ifeq", []string{"SET", "k", "v2", "IFEQ", "v1"}, 2},
		{"set ifne", []string{"SET", "k", "v2", "IFNE", "x"}, 2},
		{"getset", []string{"GETSET", "k", "v2"}, 2},
		{"setex", []string{"SETEX", "k", "100", "v2"}, 1},
		{"psetex", []string{"PSETEX", "k", "100000", "v2"}, 1},
		{"mset", []string{"MSET", "k", "v2"}, 1},
		{"msetex", []string{"MSETEX", "1", "k", "v2", "EX", "100"}, 1},
		{"msetex xx", []string{"MSETEX", "1", "k", "v2", "XX", "KEEPTTL"}, 2},
	}
}

// TestSetOverwrite_AccessDataEveryPolicy overwrites a key whose access time
// is stale and whose LFU counter is 100 with each form, under each of the
// eight policies, and checks that the LRU clock is the current one (OBJECT
// IDLETIME 0) and, under an LFU policy, that OBJECT FREQ is 100 plus one per
// lookup Redis makes (lfu-log-factor 0 makes each touch an increment).
func TestSetOverwrite_AccessDataEveryPolicy(t *testing.T) {
	for p := int32(config.PolicyNoEviction); p <= config.PolicyVolatileTTL; p++ {
		t.Run(config.PolicyName(p), func(t *testing.T) {
			s := New(config.Default(), nil)
			s.cfg.MaxMemoryPolicy.Store(p)
			s.keyspace.LFULogFactor.Store(0)
			s.keyspace.LFUDecayTime.Store(0)
			clock := s.keyspace.Clock.Load()
			for _, f := range overwriteForms() {
				if v, err := s.Exec("SET", "k", "v1"); err != nil || v.Type == '-' {
					t.Fatalf("SET: %v %q", err, v.Str)
				}
				e := peekEntry(s, "k")
				e.SetLRU(clock - 1000)
				e.SetLFU(e.LFUValue()&^0xff | 100)
				if v, err := s.Exec(f.args...); err != nil || v.Type == '-' {
					t.Fatalf("%v: %v %q", f.args, err, v.Str)
				}
				if got := peekEntry(s, "k"); got != e {
					t.Fatalf("%s: the entry was replaced, not overwritten in place", f.name)
				}
				if e.LRU() != clock {
					t.Errorf("%s: lru %d, want the clock %d", f.name, e.LRU(), clock)
				}
				if !s.lfuPolicy() {
					if v, _ := s.Exec("OBJECT", "IDLETIME", "k"); v.Int != 0 {
						t.Errorf("%s: OBJECT IDLETIME %d, want 0", f.name, v.Int)
					}
					continue
				}
				want := int64(100 + f.touches)
				if v, _ := s.Exec("OBJECT", "FREQ", "k"); v.Int != want {
					t.Errorf("%s: OBJECT FREQ %d, want %d", f.name, v.Int, want)
				}
			}
		})
	}
}

// TestSetOverwrite_NoTouchKeepsAccessData checks that a CLIENT NO-TOUCH
// session overwrites without changing the access data, under an LRU and an
// LFU policy.
func TestSetOverwrite_NoTouchKeepsAccessData(t *testing.T) {
	for _, p := range []int32{config.PolicyAllKeysLRU, config.PolicyAllKeysLFU} {
		t.Run(config.PolicyName(p), func(t *testing.T) {
			s := New(config.Default(), nil)
			s.cfg.MaxMemoryPolicy.Store(p)
			ss := s.NewSession()
			defer ss.Close()
			if v, err := ss.Exec("CLIENT", "NO-TOUCH", "ON"); err != nil || v.Type == '-' {
				t.Fatalf("CLIENT NO-TOUCH: %v %q", err, v.Str)
			}
			stale := s.keyspace.Clock.Load() - 1000
			for _, f := range overwriteForms() {
				if v, err := ss.Exec("SET", "k", "v1"); err != nil || v.Type == '-' {
					t.Fatalf("SET: %v %q", err, v.Str)
				}
				e := peekEntry(s, "k")
				e.SetLRU(stale)
				lfu := e.LFUValue()&^0xff | 100
				e.SetLFU(lfu)
				if v, err := ss.Exec(f.args...); err != nil || v.Type == '-' {
					t.Fatalf("%v: %v %q", f.args, err, v.Str)
				}
				if e.LRU() != stale || e.LFUValue() != lfu {
					t.Errorf("%s: lru %d lfu %#x, want %d %#x", f.name, e.LRU(), e.LFUValue(), stale, lfu)
				}
			}
		})
	}
}

// TestSetNoTouch_ExpiredOldValue checks that a plain SET over an expired key
// expires it exactly as before: the key counts as expired once and holds the
// new value without the old TTL, with fresh access data.
func TestSetNoTouch_ExpiredOldValue(t *testing.T) {
	s := New(config.Default(), nil)
	at := strconv.FormatInt(time.Now().Add(30*time.Millisecond).UnixMilli(), 10)
	if v, err := s.Exec("SET", "k", "old", "PXAT", at); err != nil || v.Type == '-' {
		t.Fatalf("SET PXAT: %v %q", err, v.Str)
	}
	peekEntry(s, "k").SetLFU(200)
	time.Sleep(80 * time.Millisecond)
	expired := s.stats.expiredKeys.Load()
	if v, err := s.Exec("SET", "k", "new"); err != nil || v.Type == '-' {
		t.Fatalf("SET: %v %q", err, v.Str)
	}
	if d := s.stats.expiredKeys.Load() - expired; d != 1 {
		t.Errorf("expired_keys grew by %d, want 1", d)
	}
	e := peekEntry(s, "k")
	if e == nil || string(e.Value.([]byte)) != "new" || e.ExpireAt != 0 {
		t.Fatalf("entry after SET: %+v", e)
	}
	if c := s.keyspace.LFUCounter(e); c != 5 {
		t.Errorf("LFU counter of the new key %d, want 5 (LFU_INIT_VAL)", c)
	}
}
