// The busy signal of VSIM routing (gpu_route.go): how many goroutines are
// ready to run but waiting for a CPU. A count of the searches running on the
// CPU cannot tell a saturated CPU apart: a goroutine is counted only once it
// holds a P, and a search well under a millisecond is rarely preempted, so
// that count stays at or under GOMAXPROCS while requests queue behind it. On
// .196 (4 CPUs, 50 clients, CPU-bound at 8,000 searches/s) it reached the
// limit on 591 of 362,169 searches. The Go run queue is where that waiting
// shows, so gpuBusyLoop samples /sched/goroutines/runnable:goroutines, which
// costs the scheduler lock for one pass over the Ps and no stop of the world.
//
// It samples only while a search could be routed for it (gpuBusySampling):
// otherwise it checks again every gpuBusyIdleEvery and keeps the signal at 0.

package server

import (
	"runtime/metrics"
	"time"
)

// Timing of gpuBusyLoop.
const (
	// gpuBusySampleEvery is the sampling interval while busy routing is on.
	gpuBusySampleEvery = 5 * time.Millisecond
	// gpuBusyIdleEvery is how often it looks whether busy routing is on.
	gpuBusyIdleEvery = 100 * time.Millisecond
)

// gpuRunnableMetric is the runtime metric gpuBusyLoop samples.
const gpuRunnableMetric = "/sched/goroutines/runnable:goroutines"

// gpuBusySampling reports whether gpuBusyLoop samples the run queue: a
// helper is connected with vset-gpu auto and some set is mirrored, the only
// case gpuBusyRoute reads the signal.
func (s *Server) gpuBusySampling() bool {
	return s.gpu != nil && s.gpu.connected() && vsetGPU.Get(s.cfg) == gpuModeAuto &&
		s.gpuMirrorCount.Load() > 0
}

// gpuBusyLoop keeps gpuRunnable, the run queue smoothed over the last few
// samples (each sample weighs half), until the server shuts down.
func (s *Server) gpuBusyLoop() {
	defer s.wg.Done()
	t := time.NewTimer(gpuBusyIdleEvery)
	defer t.Stop()
	// avg is the smoothed count in sixteenths, so a queue that empties
	// decays to 0 in a few samples instead of staying at 1.
	var avg int64
	for {
		select {
		case <-s.done:
			return
		case <-t.C:
		}
		if !s.gpuBusySampling() {
			avg = 0
			s.gpuRunnable.Store(0)
			t.Reset(gpuBusyIdleEvery)
			continue
		}
		avg = (avg + 16*s.gpuSampleRunnable()) / 2
		s.gpuRunnable.Store((avg + 8) / 16)
		t.Reset(gpuBusySampleEvery)
	}
}

// gpuSampleRunnable returns the goroutines waiting for a CPU now, from the
// sampler tests set (gpuRunnableFn) or the runtime metric.
func (s *Server) gpuSampleRunnable() int64 {
	if fn := s.gpuRunnableFn.Load(); fn != nil {
		return (*fn)()
	}
	return readRunnable()
}

// readRunnable reads gpuRunnableMetric; 0 when the runtime does not have it.
func readRunnable() int64 {
	sample := [1]metrics.Sample{{Name: gpuRunnableMetric}}
	metrics.Read(sample[:])
	if sample[0].Value.Kind() != metrics.KindUint64 {
		return 0
	}
	return int64(sample[0].Value.Uint64())
}
