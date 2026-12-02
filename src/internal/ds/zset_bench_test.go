// Benchmarks for the sorted set: one large set (a leaderboard under ZADD)
// and many small ones (one sorted set per key).
package ds

import (
	"math/rand/v2"
	"strconv"
	"testing"
)

// BenchmarkZSetUpdateLarge re-scores random members of a one-million-member
// sorted set, which is what a leaderboard under ZADD does: each call removes
// the member from its old position and inserts it at the new one.
func BenchmarkZSetUpdateLarge(b *testing.B) {
	const n = 1_000_000
	members := make([]string, n)
	z := NewZSet()
	rnd := rand.New(rand.NewPCG(1, 2))
	for i := range members {
		members[i] = "element:" + strconv.Itoa(i)
		z.Add(members[i], float64(rnd.IntN(n)))
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		z.Add(members[rnd.IntN(n)], float64(rnd.IntN(n)))
	}
}

// BenchmarkZSetAddLarge is the load tool's one-key ZADD: random members and
// scores from a million each, so the set grows towards a million members and
// later calls mostly re-score members it already has.
func BenchmarkZSetAddLarge(b *testing.B) {
	const n = 1_000_000
	members := make([]string, n)
	for i := range members {
		members[i] = "element:" + strconv.Itoa(i)
	}
	z := NewZSet()
	rnd := rand.New(rand.NewPCG(1, 2))
	for range n {
		z.Add(members[rnd.IntN(n)], float64(rnd.IntN(n)))
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		z.Add(members[rnd.IntN(n)], float64(rnd.IntN(n)))
	}
}

// BenchmarkZSetAddSmall is the load tool's ZADD over many keys: 100,000
// sorted sets that each grow to about 20 members.
func BenchmarkZSetAddSmall(b *testing.B) {
	const keys, perKey = 100_000, 20
	members := make([]string, 1_000_000)
	for i := range members {
		members[i] = "element:" + strconv.Itoa(i)
	}
	rnd := rand.New(rand.NewPCG(1, 2))
	b.ReportAllocs()
	for b.Loop() {
		sets := make([]*ZSet, keys)
		for range keys * perKey {
			k := rnd.IntN(keys)
			if sets[k] == nil {
				sets[k] = NewZSet()
			}
			sets[k].Add(members[rnd.IntN(len(members))], float64(rnd.IntN(1_000_000)))
		}
	}
}
