// The vset-gpu* configuration parameters, which control whether and when
// vector set searches go to the distcache-gpu helper (gpu_client.go). All are
// live: the command path reads them through their handles, which are atomic
// loads, and applyConfigChange tells the client when vset-gpu,
// vset-gpu-socket or dir change.

package server

import (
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

// vsetGPU is vset-gpu: auto, off or truth-only.
var vsetGPU = config.RegisterModuleEnum(config.ModuleEnumParam{
	Name:    "vset-gpu",
	Default: gpuModeAuto,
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

// vsetGPUBusy is vset-gpu-busy, the in-flight CPU searches that count as a
// saturated CPU; 0 means GOMAXPROCS.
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
// the helper before it runs on the CPU.
var vsetGPUTimeoutMs = config.RegisterModuleInt(config.ModuleIntParam{
	Name:    "vset-gpu-timeout-ms",
	Default: 50, Min: 1, Max: 10000,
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
