// The GPU tab of the Server section: the state of the distcache-gpu helper
// and the counters of the searches routed to it, read from INFO gpu. The tab
// is listed only while INFO gpu reports a helper, connected or disconnected;
// with vset-gpu off it is not listed and its page only says so. Everything
// here is read-only.

package web

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/rabbicse/distcache/src/internal/server"
)

// gpuFallbackReasons are the fallback reasons of INFO gpu, in its order.
var gpuFallbackReasons = []string{"stale", "version", "timeout", "error", "nomirror"}

// gpuView is the data for "server-gpu-body".
type gpuView struct {
	// Off is true when vset-gpu is off.
	Off bool
	// Error is why INFO gpu could not be read, "" on success.
	Error string
	// Helper is connected or disconnected.
	Helper string
	// Device and Compute describe the helper's GPU, "none" without one.
	Device, Compute string
	// MemUsed and MemTotal are the helper's memory, readable.
	MemUsed, MemTotal string
	// Mirrors, RoutedTruth, RoutedBusy and Batches are counters.
	Mirrors, RoutedTruth, RoutedBusy, Batches string
	// AvgBatch is the mean searches per batch; AvgBatchUS the mean batch time.
	AvgBatch, AvgBatchUS string
	// Fallbacks counts the searches sent back to the CPU, by reason.
	Fallbacks []gpuFallback
}

// gpuFallback is one row of the fallback table.
type gpuFallback struct {
	Reason, Count string
}

// handleServerGPU renders the GPU tab.
func (c *Console) handleServerGPU(w http.ResponseWriter, r *http.Request) {
	c.serverPage(w, r, "gpu")
}

// gpuInfo reads INFO gpu through d as a map of field to value, nil when it
// cannot be read.
func (c *Console) gpuInfo(d *server.Session) map[string]string {
	r, err := d.Exec("INFO", "gpu")
	if err != nil || isErrReply(r) {
		c.log.Warn("web info gpu", "err", replyErr(r, err))
		return nil
	}
	m := map[string]string{}
	for line := range strings.SplitSeq(string(r.Str), "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), ":"); ok {
			m[k] = v
		}
	}
	return m
}

// gpuListed reports whether the GPU tab is listed: INFO gpu says the helper
// is connected or disconnected.
func (c *Console) gpuListed(d *server.Session) bool {
	h := c.gpuInfo(d)["gpu_helper"]
	return h == "connected" || h == "disconnected"
}

// gpuBytes returns the byte count n as a readable size, n itself when it is
// not a number.
func gpuBytes(n string) string {
	v, err := strconv.ParseInt(n, 10, 64)
	if err != nil {
		return n
	}
	return humanBytes(v)
}

// gpuView reads INFO gpu through d.
func (c *Console) gpuView(d *server.Session) gpuView {
	m := c.gpuInfo(d)
	if m == nil {
		return gpuView{Error: "The GPU state could not be read."}
	}
	if m["gpu_helper"] == "off" || m["gpu_helper"] == "" {
		return gpuView{Off: true}
	}
	v := gpuView{
		Helper: m["gpu_helper"], Device: m["gpu_device"], Compute: m["gpu_compute"],
		MemUsed: gpuBytes(m["gpu_mem_used"]), MemTotal: gpuBytes(m["gpu_mem_total"]),
		Mirrors: m["gpu_mirrors"], RoutedTruth: m["gpu_routed_truth"], RoutedBusy: m["gpu_routed_busy"],
		Batches: m["gpu_batches"], AvgBatch: m["gpu_avg_batch"], AvgBatchUS: m["gpu_avg_batch_us"],
	}
	for _, r := range gpuFallbackReasons {
		v.Fallbacks = append(v.Fallbacks, gpuFallback{Reason: r, Count: m["gpu_fallback_"+r]})
	}
	return v
}
