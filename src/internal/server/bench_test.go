// Microbenchmarks for the command path: in-process Exec, raw dispatch,
// parallel shard contention and a pipelined TCP client. Baseline numbers live
// in bench/results/microbench-baseline.txt (make microbench).
package server_test

import (
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/rabbicse/distcache/src/internal/resp"
	"github.com/rabbicse/distcache/src/internal/server"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

const benchKeyCount = 10_000

// benchKeys returns "key:<i>" for i < benchKeyCount.
func benchKeys() []string {
	keys := make([]string, benchKeyCount)
	for i := range keys {
		keys[i] = "key:" + strconv.Itoa(i)
	}
	return keys
}

// startBenchServer starts a server preloaded with every benchKeys key.
func startBenchServer(b *testing.B) (*server.Server, string, []string) {
	b.Helper()
	s, addr := testutil.StartServer(b, nil)
	keys := benchKeys()
	ss := s.NewSession()
	b.Cleanup(ss.Close)
	for _, k := range keys {
		if _, err := ss.Exec("SET", k, "xxx"); err != nil {
			b.Fatal(err)
		}
	}
	return s, addr, keys
}

func BenchmarkExecGet(b *testing.B) {
	s, _, keys := startBenchServer(b)
	ss := s.NewSession()
	b.Cleanup(ss.Close)
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		if _, err := ss.Exec("GET", keys[i%len(keys)]); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkExecSet(b *testing.B) {
	s, _, keys := startBenchServer(b)
	ss := s.NewSession()
	b.Cleanup(ss.Close)
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		if _, err := ss.Exec("SET", keys[i%len(keys)], "yyy"); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkExecHSet writes one field into one of 10,000 hashes, the
// collection write path whose memory accounting runs ValueBytes.
func BenchmarkExecHSet(b *testing.B) {
	s, _, keys := startBenchServer(b)
	ss := s.NewSession()
	b.Cleanup(ss.Close)
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		if _, err := ss.Exec("HSET", "h"+keys[i%len(keys)], "f", "v"); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkProcessCommandGet(b *testing.B) {
	s, _, _ := startBenchServer(b)
	run := s.DispatchFunc([][]byte{[]byte("GET"), []byte("key:42")})
	b.ReportAllocs()
	for b.Loop() {
		run()
	}
}

// BenchmarkProcessCommandSet is BenchmarkProcessCommandGet for a single-shard
// write, which goes through the shard combiner's path, including its
// post-processing (WATCH, wake-ups, notifications and client-side caching
// invalidation, all off here).
func BenchmarkProcessCommandSet(b *testing.B) {
	s, _, _ := startBenchServer(b)
	run := s.DispatchFunc([][]byte{[]byte("SET"), []byte("key:42"), []byte("yyy")})
	b.ReportAllocs()
	for b.Loop() {
		run()
	}
}

// BenchmarkProcessCommandGetACLAllowed dispatches GET for a restricted user
// that may run it (+get ~key:*): the full ACL check, command bitmap and key
// pattern, on top of BenchmarkProcessCommandGet.
func BenchmarkProcessCommandGetACLAllowed(b *testing.B) {
	s, _, _ := startBenchServer(b)
	if v, err := s.Exec("ACL", "SETUSER", "bench", "on", ">pw", "+get", "~key:*"); err != nil || v.Type == '-' {
		b.Fatalf("ACL SETUSER: %v %q", err, v.Str)
	}
	run := s.DispatchFuncAs("bench", "pw", [][]byte{[]byte("GET"), []byte("key:42")})
	b.ReportAllocs()
	for b.Loop() {
		run()
	}
}

// BenchmarkProcessCommandGetACLDenied dispatches a GET the user's key
// patterns refuse: the check, the ACL LOG entry (merged into one) and the
// NOPERM reply.
func BenchmarkProcessCommandGetACLDenied(b *testing.B) {
	s, _, _ := startBenchServer(b)
	if v, err := s.Exec("ACL", "SETUSER", "bench", "on", ">pw", "+get", "~other:*"); err != nil || v.Type == '-' {
		b.Fatalf("ACL SETUSER: %v %q", err, v.Str)
	}
	run := s.DispatchFuncAs("bench", "pw", [][]byte{[]byte("GET"), []byte("key:42")})
	b.ReportAllocs()
	for b.Loop() {
		run()
	}
}

// parallelExec runs cmd(i) on one Session per goroutine.
func parallelExec(b *testing.B, s *server.Server, cmd func(i int) []string) {
	b.Helper()
	var seed atomic.Int64
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		ss := s.NewSession()
		defer ss.Close()
		i := int(seed.Add(7919))
		for pb.Next() {
			if _, err := ss.Exec(cmd(i)...); err != nil {
				b.Error(err)
				return
			}
			i++
		}
	})
}

func BenchmarkParallelGet(b *testing.B) {
	s, _, keys := startBenchServer(b)
	parallelExec(b, s, func(i int) []string { return []string{"GET", keys[i%len(keys)]} })
}

func BenchmarkParallelSet(b *testing.B) {
	s, _, keys := startBenchServer(b)
	parallelExec(b, s, func(i int) []string { return []string{"SET", keys[i%len(keys)], "yyy"} })
}

// BenchmarkParallelHotKeyGet has every goroutine read one key, exposing
// contention on that key's shard lock and its LRU/LFU touch.
func BenchmarkParallelHotKeyGet(b *testing.B) {
	s, _, _ := startBenchServer(b)
	parallelExec(b, s, func(int) []string { return []string{"GET", "key:42"} })
}

// BenchmarkPipeline16 sends 16 GETs per write over one TCP connection; one
// op is one command.
func BenchmarkPipeline16(b *testing.B) {
	_, addr, keys := startBenchServer(b)
	c := testutil.MustDial(b, addr)
	var batch []byte
	for i := range 16 {
		batch = resp.AppendCommandStrings(batch, "GET", keys[i])
	}
	b.ReportAllocs()
	b.ResetTimer()
	for n := 0; n < b.N; n += 16 {
		if _, err := c.Conn.Write(batch); err != nil {
			b.Fatal(err)
		}
		for range 16 {
			if _, err := c.Read(); err != nil {
				b.Fatal(err)
			}
		}
	}
}

// BenchmarkParallelHotKeySAdd has every goroutine add random members to one
// set, as the load tool's one-key SADD does: the members come from a
// million, so the set grows large and later calls often find the member.
func BenchmarkParallelHotKeySAdd(b *testing.B) {
	s, _, _ := startBenchServer(b)
	parallelExec(b, s, func(i int) []string {
		return []string{"SADD", "myset", "element:" + strconv.Itoa(int(uint32(i*2654435761))%1_000_000)}
	})
}

// BenchmarkParallelHotKeyZAdd is the one-key ZADD of the load tool: random
// scores and members from a million each, all on one sorted set.
func BenchmarkParallelHotKeyZAdd(b *testing.B) {
	s, _, _ := startBenchServer(b)
	parallelExec(b, s, func(i int) []string {
		h := uint32(i * 2654435761)
		return []string{"ZADD", "myzset", strconv.Itoa(int(h>>8) % 1_000_000), "element:" + strconv.Itoa(int(h)%1_000_000)}
	})
}
