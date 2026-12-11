// Benchmarks for the script path: EVAL through the dispatcher, from parallel
// sessions and from pipelining TCP clients.
package server_test

import (
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/resp"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// benchEvalScript is the script of the load tool's eval workload.
const benchEvalScript = "return redis.call('INCR',KEYS[1])"

// benchEval dispatches one command repeatedly through processCommand.
func benchEval(b *testing.B, args ...string) {
	s, _ := testutil.StartServer(b, nil)
	argv := make([][]byte, len(args))
	for i, a := range args {
		argv[i] = []byte(a)
	}
	run := s.DispatchFunc(argv)
	b.ReportAllocs()
	for b.Loop() {
		run()
	}
}

// BenchmarkEvalIncr is the load tool's script on one key, without a network.
func BenchmarkEvalIncr(b *testing.B) { benchEval(b, "EVAL", benchEvalScript, "1", "counter:1") }

// BenchmarkEvalReturn is the cost of running a script that calls nothing.
func BenchmarkEvalReturn(b *testing.B) { benchEval(b, "EVAL", "return 1", "0") }

// BenchmarkEvalRO is a read-only script making one read.
func BenchmarkEvalRO(b *testing.B) {
	benchEval(b, "EVAL_RO", "return redis.call('GET',KEYS[1])", "1", "counter:1")
}

// BenchmarkEvalLong runs a script of about 2 KiB, where the cost of hashing
// the body on every call shows.
func BenchmarkEvalLong(b *testing.B) {
	body := "return redis.call('INCR',KEYS[1])"
	for range 40 {
		body = "-- a comment line that pads the script body out\n" + body
	}
	benchEval(b, "EVAL", body, "1", "counter:1")
}

// BenchmarkParallelEvalIncr runs the script from one session per goroutine on
// different keys.
func BenchmarkParallelEvalIncr(b *testing.B) {
	s, _, keys := startBenchServer(b)
	parallelExec(b, s, func(i int) []string {
		return []string{"EVAL", benchEvalScript, "1", "c:" + keys[i%len(keys)]}
	})
}

// benchTCPClients runs depth-pipelined requests from many TCP connections;
// one op is one command.
func benchTCPClients(b *testing.B, depth int, cmd func(i int) []string) {
	b.Helper()
	_, addr := testutil.StartServer(b, nil)
	var seed atomic.Int64
	b.ReportAllocs()
	b.SetParallelism(6) // 48 clients on 8 CPUs, near the load tool's 50
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		c := testutil.MustDial(b, addr)
		i := int(seed.Add(7919))
		var batch []byte
		for {
			batch = batch[:0]
			n := 0
			for n < depth && pb.Next() {
				batch = resp.AppendCommandStrings(batch, cmd(i)...)
				i++
				n++
			}
			if n == 0 {
				return
			}
			if _, err := c.Conn.Write(batch); err != nil {
				b.Error(err)
				return
			}
			for range n {
				v, err := c.Read()
				if err != nil || v.Type == '-' {
					b.Error(err, string(v.Str))
					return
				}
			}
		}
	})
}

func evalIncrArgs(i int) []string {
	return []string{"EVAL", benchEvalScript, "1", "evalcounter:" + strconv.Itoa(int(uint32(i*2654435761))%100_000)}
}

// BenchmarkTCPEvalPipeline16 is the load tool's eval workload at pipeline 16.
func BenchmarkTCPEvalPipeline16(b *testing.B) { benchTCPClients(b, 16, evalIncrArgs) }

// BenchmarkTCPEvalPipeline1 is the same without pipelining.
func BenchmarkTCPEvalPipeline1(b *testing.B) { benchTCPClients(b, 1, evalIncrArgs) }

// benchDuringEval measures one ordinary command per op from 8 clients while
// 48 others send the eval workload at pipeline 16, and reports the scripts
// they completed per second as eval/s.
func benchDuringEval(b *testing.B, cmd ...string) {
	_, addr := testutil.StartServer(b, nil)
	var stop atomic.Bool
	var evals atomic.Int64
	var wg sync.WaitGroup
	for id := range 48 {
		c := testutil.MustDial(b, addr)
		wg.Add(1)
		go func() {
			defer wg.Done()
			i := id * 7919
			var batch []byte
			for !stop.Load() {
				batch = batch[:0]
				for range 16 {
					batch = resp.AppendCommandStrings(batch, evalIncrArgs(i)...)
					i++
				}
				if _, err := c.Conn.Write(batch); err != nil {
					return
				}
				for range 16 {
					if _, err := c.Read(); err != nil {
						return
					}
				}
				evals.Add(16)
			}
		}()
	}
	time.Sleep(50 * time.Millisecond) // let the script load build up
	b.SetParallelism(1)
	start, before := time.Now(), evals.Load()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		c := testutil.MustDial(b, addr)
		for pb.Next() {
			if _, err := c.Do(cmd...); err != nil {
				b.Error(err)
				return
			}
		}
	})
	b.StopTimer()
	b.ReportMetric(float64(evals.Load()-before)/time.Since(start).Seconds(), "eval/s")
	stop.Store(true)
	wg.Wait()
}

// BenchmarkGetDuringEval is an unpipelined GET competing with scripts.
func BenchmarkGetDuringEval(b *testing.B) { benchDuringEval(b, "GET", "key:1") }

// BenchmarkSetDuringEval is an unpipelined SET competing with scripts.
func BenchmarkSetDuringEval(b *testing.B) { benchDuringEval(b, "SET", "key:1", "v") }
