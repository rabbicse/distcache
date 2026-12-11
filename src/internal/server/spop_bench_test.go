// Benchmarks for SPOP, draining a whole set.
package server_test

import (
	"fmt"
	"strconv"
	"testing"

	"github.com/rabbicse/distcache/src/internal/server"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// setMember returns member i as distcache-bench writes it.
func setMember(i int) string { return fmt.Sprintf("element:%012d", i) }

// fillSet adds n members to key.
func fillSet(b *testing.B, ss *server.Session, key string, n int) {
	b.Helper()
	args := []string{"SADD", key}
	for i := range n {
		args = append(args, setMember(i))
		if len(args) == 1002 || i == n-1 {
			if _, err := ss.Exec(args...); err != nil {
				b.Fatal(err)
			}
			args = args[:2]
		}
	}
}

// BenchmarkSPopDrain pops one member at a time from a set of n until it is
// empty, then refills it with the timer stopped. ns/op is the mean over a
// whole drain when b.N is a multiple of n (use -benchtime=<n>x).
func BenchmarkSPopDrain(b *testing.B) {
	for _, n := range []int{100, 1_000, 10_000, 100_000, 1_000_000} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			s, _ := testutil.StartServer(b, nil)
			ss := s.NewSession()
			b.Cleanup(ss.Close)
			run := s.DispatchFunc([][]byte{[]byte("SPOP"), []byte("s")})
			b.ReportAllocs()
			left := 0
			for b.Loop() {
				if left == 0 {
					b.StopTimer()
					fillSet(b, ss, "s", n)
					left = n
					b.StartTimer()
				}
				run()
				left--
			}
		})
	}
}

// BenchmarkSPopCount pops ten members at a time from a large set, putting
// them back with the timer running (SADD is the same before and after any
// change to how members are picked).
func BenchmarkSPopCount(b *testing.B) {
	for _, n := range []int{1_000, 100_000} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			s, _ := testutil.StartServer(b, nil)
			ss := s.NewSession()
			b.Cleanup(ss.Close)
			fillSet(b, ss, "s", n)
			b.ReportAllocs()
			for b.Loop() {
				v, err := ss.Exec("SPOP", "s", "10")
				if err != nil {
					b.Fatal(err)
				}
				args := []string{"SADD", "s"}
				for _, m := range v.Elems {
					args = append(args, string(m.Str))
				}
				if _, err := ss.Exec(args...); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// BenchmarkSetCommands covers the set commands that share SPOP's data
// structure, on a set of n: SISMEMBER, SADD of a member already there, and
// SADD of a new member followed by its SREM (so the size stays put).
func BenchmarkSetCommands(b *testing.B) {
	// spread members are used in turn, so that on the large set the lookups
	// miss the CPU caches as real ones do.
	const spread = 1024
	for _, n := range []int{100, 100_000} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			s, _ := testutil.StartServer(b, nil)
			ss := s.NewSession()
			b.Cleanup(ss.Close)
			fillSet(b, ss, "s", n)
			dispatch := func(cmd string, member func(i int) int) []func() {
				runs := make([]func(), spread)
				for i := range runs {
					runs[i] = s.DispatchFunc([][]byte{[]byte(cmd), []byte("s"), []byte(setMember(member(i)))})
				}
				return runs
			}
			present := func(i int) int { return i * 97 % n }
			absent := func(i int) int { return n + i }
			has, hit := dispatch("SISMEMBER", present), dispatch("SADD", present)
			add, rem := dispatch("SADD", absent), dispatch("SREM", absent)
			b.Run("SISMEMBER", func(b *testing.B) {
				b.ReportAllocs()
				for i := 0; b.Loop(); i++ {
					has[i%spread]()
				}
			})
			b.Run("SADDexisting", func(b *testing.B) {
				b.ReportAllocs()
				for i := 0; b.Loop(); i++ {
					hit[i%spread]()
				}
			})
			b.Run("SADD+SREM", func(b *testing.B) {
				b.ReportAllocs()
				for i := 0; b.Loop(); i++ {
					add[i%spread]()
					rem[i%spread]()
				}
			})
		})
	}
}
