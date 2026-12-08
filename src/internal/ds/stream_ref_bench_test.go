// Benchmarks for ACKED trimming with several consumer groups.

package ds

import "testing"

// BenchmarkTrimWithStrategyAckedLagging trims a 100,000-entry stream with
// MAXLEN 0 ACKED while one of eight groups lags at entry 1,000 with every
// entry it was delivered still pending, so the trim removes nothing: the
// steady state of XADD ... ACKED MAXLEN on a stream with a slow consumer.
func BenchmarkTrimWithStrategyAckedLagging(b *testing.B) {
	const n, lag, groups = 100_000, 1_000, 8
	s := streamWith(n)
	pending := make([]StreamID, lag)
	for i := range pending {
		pending[i] = StreamID{Ms: uint64(i + 1)}
	}
	groupWith(s, "lagging", StreamID{Ms: lag}, pending...)
	for g := 1; g < groups; g++ {
		groupWith(s, "g"+string(rune('a'+g)), StreamID{Ms: n})
	}
	stop := func(_ StreamID, length int) bool { return length <= 0 }
	b.ReportAllocs()
	for b.Loop() {
		if removed := s.TrimWithStrategy(Acked, stop); removed != 0 {
			b.Fatalf("removed %d", removed)
		}
	}
}
