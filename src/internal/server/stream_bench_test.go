// Microbenchmarks for XADD, whose option parser the Redis 8.2 KEEPREF /
// DELREF / ACKED options rewrote: a plain append and appends that trim.
package server_test

import (
	"strconv"
	"testing"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// benchXAdd appends to one stream with extra options before the ID.
func benchXAdd(b *testing.B, opts ...string) {
	s, _ := testutil.StartServer(b, nil)
	ss := s.NewSession()
	b.Cleanup(ss.Close)
	args := append(append([]string{"XADD", "bench:stream"}, opts...), "", "f", "v")
	idPos := len(args) - 3
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		args[idPos] = strconv.Itoa(i+1) + "-0"
		if _, err := ss.Exec(args...); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkExecXAdd(b *testing.B)             { benchXAdd(b) }
func BenchmarkExecXAddMaxlen(b *testing.B)       { benchXAdd(b, "MAXLEN", "1000") }
func BenchmarkExecXAddMaxlenApprox(b *testing.B) { benchXAdd(b, "MAXLEN", "~", "1000") }
