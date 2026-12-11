package cluster

import "runtime"

// runtimeMem measures the bytes allocated while a function runs.
type runtimeMem struct{ bytes uint64 }

func (m *runtimeMem) measure(f func()) {
	var a, b runtime.MemStats
	runtime.ReadMemStats(&a)
	f()
	runtime.ReadMemStats(&b)
	m.bytes = b.TotalAlloc - a.TotalAlloc
}
