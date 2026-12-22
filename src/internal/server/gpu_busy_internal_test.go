package server

import (
	"runtime/metrics"
	"testing"
)

// TestRunnableMetricExists checks the runtime has the metric the busy
// sampler reads as a uint64, so readRunnable does not quietly return 0.
func TestRunnableMetricExists(t *testing.T) {
	for _, d := range metrics.All() {
		if d.Name == gpuRunnableMetric {
			if d.Kind != metrics.KindUint64 {
				t.Fatalf("%s has kind %v, want uint64", d.Name, d.Kind)
			}
			if n := readRunnable(); n < 0 {
				t.Fatalf("readRunnable %d", n)
			}
			return
		}
	}
	t.Fatalf("runtime has no %s", gpuRunnableMetric)
}
