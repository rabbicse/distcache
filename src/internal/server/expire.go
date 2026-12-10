// Active expiry cycle and maxmemory eviction.

package server

import (
	"errors"
	"math/rand/v2"
	"net"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/storage"
)

func isTimeoutErr(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// activeExpireCycle samples volatile keys shard by shard, like Redis'
// activeExpireCycle, within a ~25% CPU time budget per cron tick. Because
// each shard is locked individually, clients keep running on other shards.
func (s *Server) activeExpireCycle(cursor int) int {
	hz := s.cfg.Hz.Load()
	budget := time.Second / time.Duration(hz) / 4
	start := time.Now()
	n := s.keyspace.NumShards()
	visited := 0
	hook := func(db int, key string) { s.onKeyExpired(db, key) }
	for visited < n && time.Since(start) < budget {
		i := cursor % n
		cursor++
		visited++
		for db := 0; db < s.keyspace.NumDB; db++ {
			if s.keyspace.ExpiresCount(db) == 0 {
				continue
			}
			for {
				s.keyspace.LockShard(i, true)
				if s.keyspace.VolatileLen(i, db) == 0 {
					s.keyspace.UnlockShard(i, true)
					break
				}
				sampled, expired := s.keyspace.ExpireShard(i, db, 20, s.Now().UnixMilli(), hook)
				s.keyspace.UnlockShard(i, true)
				if sampled == 0 || expired*4 <= sampled || time.Since(start) >= budget {
					break
				}
			}
		}
	}
	return cursor % n
}

// evictResult is the outcome of an eviction pass, as in Redis' evict.c.
type evictResult int

const (
	evictOK      evictResult = iota // memory is within maxmemory
	evictRunning                    // the pass ran out of time; background eviction continues
	evictFail                       // memory is over maxmemory and nothing can be evicted
)

// evictPassBudget bounds how long one eviction pass, and so the command
// waiting on it, keeps evicting.
const evictPassBudget = 50 * time.Millisecond

// performEvictions frees memory according to maxmemory-policy for at most
// evictPassBudget. Like Redis, only evictFail means the command must be
// refused: when time runs out first, the command goes ahead and the rest is
// evicted in the background.
func (s *Server) performEvictions() evictResult {
	max := s.cfg.MaxMemory.Load()
	if max <= 0 || s.failoverPaused.Load() || s.evictionMemory() <= max {
		// A FAILOVER pause holds eviction too, as in Redis: its DELs would
		// move the offset the target has to reach.
		return evictOK
	}
	policy := s.cfg.MaxMemoryPolicy.Load()
	if policy == config.PolicyNoEviction {
		return evictFail
	}
	volatile := policy >= config.PolicyVolatileLRU
	samples := int(s.cfg.MaxMemorySamples.Load())
	n := s.keyspace.NumShards()
	deadline := time.Now().Add(evictPassBudget)
	for s.evictionMemory() > max {
		if time.Now().After(deadline) {
			s.startBackgroundEviction()
			return evictRunning
		}
		type cand struct {
			db    int
			key   string
			score float64
		}
		var best *cand
		// Sample a few random shards for good approximation.
		for attempt := 0; attempt < 4; attempt++ {
			i := rand.IntN(n)
			s.keyspace.LockShard(i, false)
			for db := 0; db < s.keyspace.NumDB; db++ {
				if s.keyspace.DBSize(db) == 0 || (volatile && s.keyspace.ExpiresCount(db) == 0) {
					continue
				}
				for _, k := range s.keyspace.SampleShard(i, db, samples, volatile) {
					d := storage.DB{KS: s.keyspace, Idx: db}
					e := d.Peek(k)
					if e == nil {
						continue
					}
					var score float64
					switch policy {
					case config.PolicyAllKeysLRU, config.PolicyVolatileLRU:
						score = float64(s.keyspace.Clock.Load() - e.LRU())
					case config.PolicyAllKeysLFU, config.PolicyVolatileLFU:
						score = 255 - float64(s.keyspace.LFUCounter(e))
					case config.PolicyVolatileTTL:
						score = -float64(e.ExpireAt)
					default:
						score = rand.Float64()
					}
					if best == nil || score > best.score {
						best = &cand{db, k, score}
					}
				}
			}
			s.keyspace.UnlockShard(i, false)
		}
		if best == nil {
			// Nothing sampled: check whether anything is evictable at all.
			any := false
			for db := 0; db < s.keyspace.NumDB; db++ {
				if (!volatile && s.keyspace.DBSize(db) > 0) || (volatile && s.keyspace.ExpiresCount(db) > 0) {
					any = true
				}
			}
			if !any {
				return evictFail
			}
			continue
		}
		i := s.keyspace.ShardOf(best.key)
		s.keyspace.LockShard(i, true)
		if s.keyspace.EvictKey(best.db, best.key) {
			s.stats.evictedKeys.Add(1)
			if s.keyObservers != nil {
				s.observeKey(best.db, best.key, nil)
			}
			s.propagator.propagate([]propagatedCommand{{db: best.db, args: [][]byte{[]byte("DEL"), []byte(best.key)}}}, false)
			s.watches.touchNow(best.db, []string{best.key})
			s.trackInvalidateKey(best.key)
			s.notifyNow(config.NotifyEvicted, "evicted", best.key, best.db)
		}
		s.keyspace.UnlockShard(i, true)
	}
	return evictOK
}

// startBackgroundEviction keeps running eviction passes in a goroutine until
// memory fits or nothing more can be evicted, like Redis' eviction time
// proc. At most one runs at a time; it stops when the server shuts down.
func (s *Server) startBackgroundEviction() {
	if !s.evicting.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer s.evicting.Store(false)
		for !s.closing.Load() && s.performEvictions() == evictRunning {
		}
	}()
}
