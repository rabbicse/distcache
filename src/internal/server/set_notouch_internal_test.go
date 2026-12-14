// Internal tests of SET's lookup without a touch: a plain SET skips the
// access-time and LFU update of its lookup (except under an LFU policy), and
// the entry it leaves must be exactly the one a touching lookup leaves, under
// every maxmemory-policy, also when the old value had expired.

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

// TestSetNoTouch_SameAccessDataEveryPolicy overwrites keys whose access time
// and LFU data are stale, once with a plain SET (no touch unless the policy
// is LFU) and once with SET ... XX and SET ... GET (which always touch), and
// checks that every key ends with the same raw LRU and LFU fields, and the
// same OBJECT IDLETIME or FREQ, under each of the eight policies.
func TestSetNoTouch_SameAccessDataEveryPolicy(t *testing.T) {
	for p := int32(config.PolicyNoEviction); p <= config.PolicyVolatileTTL; p++ {
		t.Run(config.PolicyName(p), func(t *testing.T) {
			s := New(config.Default(), nil)
			s.cfg.MaxMemoryPolicy.Store(p)
			forms := map[string][]string{
				"plain":   {"SET", "plain", "v2"},
				"keepttl": {"SET", "keepttl", "v2", "KEEPTTL"},
				"pxat":    {"SET", "pxat", "v2", "PXAT", strconv.FormatInt(time.Now().Add(time.Hour).UnixMilli(), 10)},
				"xx":      {"SET", "xx", "v2", "XX"},
				"get":     {"SET", "get", "v2", "GET"},
			}
			clock := s.keyspace.Clock.Load()
			for key := range forms {
				if v, err := s.Exec("SET", key, "v1"); err != nil || v.Type == '-' {
					t.Fatalf("SET %s: %v %q", key, err, v.Str)
				}
				e := peekEntry(s, key)
				e.SetLRU(clock - 1000)
				e.SetLFU(0xABCD<<8 | 200)
			}
			for key, args := range forms {
				if v, err := s.Exec(args...); err != nil || v.Type == '-' {
					t.Fatalf("%v: %v %q", args, err, v.Str)
				}
				if got := string(peekEntry(s, key).Value.([]byte)); got != "v2" {
					t.Fatalf("%v left %q", args, got)
				}
			}
			ref := peekEntry(s, "xx")
			sub := "IDLETIME"
			if s.lfuPolicy() {
				sub = "FREQ"
			}
			want, err := s.Exec("OBJECT", sub, "xx")
			if err != nil || want.Type == '-' {
				t.Fatalf("OBJECT %s xx: %v %q", sub, err, want.Str)
			}
			for key := range forms {
				e := peekEntry(s, key)
				if e.LRU() != ref.LRU() || e.LFUValue() != ref.LFUValue() {
					t.Errorf("%s: lru %d lfu %#x, SET XX left lru %d lfu %#x", key, e.LRU(), e.LFUValue(), ref.LRU(), ref.LFUValue())
				}
				got, err := s.Exec("OBJECT", sub, key)
				if err != nil || got.Int != want.Int || got.Type != want.Type {
					t.Errorf("OBJECT %s %s = %v %+v, SET XX key %+v", sub, key, err, got, want)
				}
			}
		})
	}
}

// TestSetNoTouch_ExpiredOldValue checks that a plain SET over an expired key
// expires it exactly as before: the key counts as expired once and holds the
// new value without the old TTL.
func TestSetNoTouch_ExpiredOldValue(t *testing.T) {
	s := New(config.Default(), nil)
	at := strconv.FormatInt(time.Now().Add(30*time.Millisecond).UnixMilli(), 10)
	if v, err := s.Exec("SET", "k", "old", "PXAT", at); err != nil || v.Type == '-' {
		t.Fatalf("SET PXAT: %v %q", err, v.Str)
	}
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
}
