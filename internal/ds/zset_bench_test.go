// Benchmarks for the sorted set on the sizes where the skiplist dominates.
package ds

import (
	"math/rand/v2"
	"strconv"
	"testing"
)

// BenchmarkZSetUpdateLarge re-scores random members of a one-million-member
// sorted set, which is what a leaderboard under ZADD does: each call removes
// the member from the skiplist and inserts it again.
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
