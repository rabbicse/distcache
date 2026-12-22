// The vset-gpu* configuration parameters, which control whether and when
// vector set searches go to the distcache-gpu helper (gpu_client.go). All are
// live: the command path reads them through their handles, which are atomic
// loads, and applyConfigChange tells the client when vset-gpu,
// vset-gpu-socket or dir change.

package server

import (
	"fmt"
	"math"
	"path/filepath"
	"runtime"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
)

// GPU modes of vset-gpu.
const (
	// gpuModeAuto routes TRUTH searches, and normal ones while the CPU is
	// busy, to the helper.
	gpuModeAuto = "auto"
	// gpuModeOff never connects to the helper.
	gpuModeOff = "off"
	// gpuModeTruthOnly routes only TRUTH searches to the helper.
	gpuModeTruthOnly = "truth-only"
)

// vsetGPU is vset-gpu: auto, off or truth-only. The default is truth-only:
// handing normal searches to a GTX 970 when the CPU was busy cut throughput
// at 50 and 100 clients by 18-27% on an i7-6700 (and by 4-8% with the
// searches waiting on the helper capped at 2-8), so auto is opt-in.
var vsetGPU = config.RegisterModuleEnum(config.ModuleEnumParam{
	Name:    "vset-gpu",
	Default: gpuModeTruthOnly,
	Values:  []string{gpuModeAuto, gpuModeOff, gpuModeTruthOnly},
})

// vsetGPUSocket is vset-gpu-socket, the helper's unix socket; empty means
// distcache-gpu.sock in the server's dir.
var vsetGPUSocket = config.RegisterModuleString(config.ModuleStringParam{
	Name: "vset-gpu-socket",
})

// vsetGPUMinSize is vset-gpu-min-size, the element count from which a set is
// mirrored on the helper.
var vsetGPUMinSize = config.RegisterModuleInt(config.ModuleIntParam{
	Name:    "vset-gpu-min-size",
	Default: 100000, Min: 1, Max: math.MaxInt64,
})

// vsetGPUBusy is vset-gpu-busy, the goroutines waiting for a CPU (the Go run
// queue, sampled every few milliseconds and smoothed: gpu_busy.go) that count
// as a saturated CPU; 0 means GOMAXPROCS.
var vsetGPUBusy = config.RegisterModuleInt(config.ModuleIntParam{
	Name:    "vset-gpu-busy",
	Default: 0, Min: 0, Max: math.MaxInt32,
})

// vsetGPUMaxCount is vset-gpu-max-count, the largest COUNT sent to the helper.
var vsetGPUMaxCount = config.RegisterModuleInt(config.ModuleIntParam{
	Name:    "vset-gpu-max-count",
	Default: 1000, Min: 1, Max: math.MaxInt32,
})

// vsetGPUTimeoutMs is vset-gpu-timeout-ms, how long a routed search waits for
// the helper before it runs on the CPU. The default leaves room for a loaded
// helper: a GTX 970 took 50-81 ms per batch at 50 and more clients on 1.18M
// vectors, so a 50 ms limit sent most searches back to a CPU that needs
// 0.8-1.6 s for the same exact search.
var vsetGPUTimeoutMs = config.RegisterModuleInt(config.ModuleIntParam{
	Name:    "vset-gpu-timeout-ms",
	Default: 1000, Min: 1, Max: 10000,
})

// gpuSocketFile is the socket's file name in dir when vset-gpu-socket is empty.
const gpuSocketFile = "distcache-gpu.sock"

// gpuSocket returns the helper socket: vset-gpu-socket, else
// distcache-gpu.sock in dir. It reads cfg.Dir, so call it only where that is
// safe: at start, or from the goroutine running CONFIG SET.
func (s *Server) gpuSocket() gpuTarget {
	if p := vsetGPUSocket.Get(s.cfg); p != "" {
		return gpuTarget{path: p, explicit: true}
	}
	return gpuTarget{path: filepath.Join(s.cfg.Dir, gpuSocketFile)}
}

// gpuBusyLimit returns vset-gpu-busy, with 0 resolved to GOMAXPROCS as
// cached in gpuProcs: vset-gpu-busy is a live atomic, so CONFIG SET needs no
// hook, and the command path never takes the scheduler lock GOMAXPROCS(0)
// takes.
func (s *Server) gpuBusyLimit() int64 {
	if n := vsetGPUBusy.Get(s.cfg); n > 0 {
		return n
	}
	return s.gpuProcs.Load()
}

// gpuRefreshProcs caches GOMAXPROCS in gpuProcs for gpuBusyLimit. New calls
// it, and the cron on every tick: nothing in the server sets GOMAXPROCS, but
// the runtime may change its default while running (container CPU limits).
func (s *Server) gpuRefreshProcs() {
	s.gpuProcs.Store(int64(runtime.GOMAXPROCS(0)))
}

// gpuTimeout returns vset-gpu-timeout-ms as a duration.
func gpuTimeout(cfg *config.Config) time.Duration {
	return time.Duration(vsetGPUTimeoutMs.Get(cfg)) * time.Millisecond
}

// gpuInfoFields returns the name and value pairs of the INFO gpu section, in
// the order the section lists them. gpu_helper is off when vset-gpu is off,
// else connected or disconnected. The device, compute capability and memory
// are those of the connected helper, "none" and 0 without one.
func (s *Server) gpuInfoFields() []any {
	var st gpuStats
	if s.gpu != nil {
		st = s.gpu.stats()
	}
	state := "disconnected"
	switch {
	case s.gpu == nil || vsetGPU.Get(s.cfg) == gpuModeOff:
		state = "off"
	case st.Connected:
		state = "connected"
	}
	device, compute := "none", "none"
	if st.Connected {
		device = st.Device
		compute = fmt.Sprintf("%d.%d", st.CC/10, st.CC%10)
	}
	var avgBatch, avgBatchUS float64
	if st.Batches > 0 {
		avgBatch = float64(st.Queries) / float64(st.Batches)
		avgBatchUS = float64(st.GPUNanos) / float64(st.Batches) / 1000
	}
	return []any{
		"gpu_helper", state,
		"gpu_device", device,
		"gpu_compute", compute,
		"gpu_mem_used", st.MemUsed,
		"gpu_mem_total", st.MemTotal,
		"gpu_mirrors", st.Mirrors,
		"gpu_routed_truth", st.RoutedTruth,
		"gpu_routed_busy", st.RoutedBusy,
		"gpu_fallback_stale", st.Fallback["stale"],
		"gpu_fallback_version", st.Fallback["version"],
		"gpu_fallback_timeout", st.Fallback["timeout"],
		"gpu_fallback_error", st.Fallback["error"],
		"gpu_fallback_nomirror", st.Fallback["nomirror"],
		"gpu_batches", st.Batches,
		"gpu_avg_batch", fmt.Sprintf("%.2f", avgBatch),
		"gpu_avg_batch_us", fmt.Sprintf("%.1f", avgBatchUS),
	}
}
