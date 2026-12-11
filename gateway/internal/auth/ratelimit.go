// A token-bucket rate limiter, one per token.

package auth

import (
	"math"
	"sync"
	"time"
)

// Bucket is a token bucket: it holds up to burst tokens, refills at rate
// per second, and each request takes one.
type Bucket struct {
	rate  float64
	burst float64

	mu     sync.Mutex
	tokens float64
	last   time.Time
}

// NewBucket returns a full bucket.
func NewBucket(rate float64, burst int) *Bucket {
	return &Bucket{rate: rate, burst: float64(burst), tokens: float64(burst)}
}

// Same reports whether b and o have the same limits.
func (b *Bucket) Same(o *Bucket) bool { return b.rate == o.rate && b.burst == o.burst }

// Allow takes one token at time now. When none is left it returns false and
// how long until one is.
func (b *Bucket) Allow(now time.Time) (ok bool, retryAfter time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.last.IsZero() {
		if d := now.Sub(b.last).Seconds(); d > 0 {
			b.tokens = math.Min(b.burst, b.tokens+d*b.rate)
		}
	}
	if now.After(b.last) {
		b.last = now
	}
	if b.tokens >= 1 {
		b.tokens--
		return true, 0
	}
	wait := (1 - b.tokens) / b.rate
	return false, time.Duration(math.Ceil(wait * float64(time.Second)))
}
