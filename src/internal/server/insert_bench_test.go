// Benchmarks for SET on a growing keyspace, the insert-heavy load of
// redis-benchmark --cluster (its random hash tags make almost every key
// new), and for SET overwriting keys spread over a large keyspace. They
// dispatch already parsed commands, so parsing and sockets are not measured.
package server_test

import (
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// growCount is how many new keys a growing-keyspace benchmark sets before
// FLUSHALL (outside the timer) empties the keyspace again, so every run
// measures growth from empty to this size whatever b.N is.
const growCount = 1 << 20

// growKeys returns growCount distinct keys shaped like redis-benchmark's
// cluster keys.
func growKeys() [][]byte {
	keys := make([][]byte, growCount)
	for i := range keys {
		keys[i] = []byte("key:{" + strconv.Itoa(i%16384) + "}:" + strconv.Itoa(i))
	}
	return keys
}

// benchSetNew dispatches SET key xxx extra... with a key that does not exist
// yet on every iteration, on a server configured by mutate.
func benchSetNew(b *testing.B, mutate func(*config.Config), extra ...string) {
	s, _ := testutil.StartServer(b, mutate)
	keys := growKeys()
	argv := [][]byte{[]byte("SET"), nil, []byte("xxx")}
	for _, a := range extra {
		argv = append(argv, []byte(a))
	}
	run := s.DispatchFunc(argv)
	flush := s.DispatchFunc([][]byte{[]byte("FLUSHALL")})
	b.ReportAllocs()
	n := 0
	for b.Loop() {
		if n == growCount {
			b.StopTimer()
			flush()
			n = 0
			b.StartTimer()
		}
		argv[1] = keys[n]
		n++
		run()
	}
}

// BenchmarkSetNewKeys is SET of a new key per command, single client.
func BenchmarkSetNewKeys(b *testing.B) { benchSetNew(b, nil) }

// BenchmarkSetNewKeysEX is SET key value EX 1000 of a new key per command.
func BenchmarkSetNewKeysEX(b *testing.B) { benchSetNew(b, nil, "EX", "1000") }

// BenchmarkSetNewKeysNX is SET key value NX of a new key per command.
func BenchmarkSetNewKeysNX(b *testing.B) { benchSetNew(b, nil, "NX") }

// BenchmarkSetOverwriteSpread overwrites keys picked at random from a
// million existing ones: the overwrite path with the map out of cache.
func BenchmarkSetOverwriteSpread(b *testing.B) {
	s, _ := testutil.StartServer(b, nil)
	keys := growKeys()
	argv := [][]byte{[]byte("SET"), nil, []byte("xxx")}
	run := s.DispatchFunc(argv)
	for _, k := range keys {
		argv[1] = k
		run()
	}
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		argv[1] = keys[int(uint32(i)*2654435761>>7)%growCount]
		run()
	}
}

// benchParallelSetNew runs SET of new keys from every goroutine, each on
// its own session; the keyspace grows by b.N keys, so compare runs with a
// fixed -benchtime=Nx.
func benchParallelSetNew(b *testing.B, mutate func(*config.Config)) {
	s, _ := testutil.StartServer(b, mutate)
	var next atomic.Int64
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		ss := s.NewSession()
		defer ss.Close()
		for pb.Next() {
			i := next.Add(1)
			k := "key:{" + strconv.FormatInt(i%16384, 10) + "}:" + strconv.FormatInt(i, 10)
			if _, err := ss.Exec("SET", k, "xxx"); err != nil {
				b.Error(err)
				return
			}
		}
	})
}

// BenchmarkParallelSetNewKeys is SET of new keys from GOMAXPROCS clients.
func BenchmarkParallelSetNewKeys(b *testing.B) { benchParallelSetNew(b, nil) }

// presizeTo returns a config mutation setting expected-keys to n.
func presizeTo(b *testing.B, n int) func(*config.Config) {
	return func(c *config.Config) {
		if err := c.Set("expected-keys", strconv.Itoa(n), true); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkSetNewKeysPresized is BenchmarkSetNewKeys with expected-keys set
// to the keys each run stores.
func BenchmarkSetNewKeysPresized(b *testing.B) { benchSetNew(b, presizeTo(b, growCount)) }

// parallelPresize is the expected-keys of BenchmarkParallelSetNewKeysPresized;
// run it with -benchtime of at most this many iterations.
const parallelPresize = 4 << 20

// BenchmarkParallelSetNewKeysPresized is BenchmarkParallelSetNewKeys with
// expected-keys set to parallelPresize.
func BenchmarkParallelSetNewKeysPresized(b *testing.B) {
	benchParallelSetNew(b, presizeTo(b, parallelPresize))
}
