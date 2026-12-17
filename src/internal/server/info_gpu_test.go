// Tests of the INFO gpu section: its fields and their order with a helper
// connected, "off" when vset-gpu is off, and that only a request for the
// section, "all" or "everything" shows it.

package server_test

import (
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/server"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// infoGPUFields are the fields of INFO gpu in the order the section lists them.
var infoGPUFields = []string{
	"gpu_helper", "gpu_device", "gpu_compute", "gpu_mem_used", "gpu_mem_total",
	"gpu_mirrors", "gpu_routed_truth", "gpu_routed_busy", "gpu_fallback_stale",
	"gpu_fallback_version", "gpu_fallback_timeout", "gpu_fallback_error",
	"gpu_fallback_nomirror", "gpu_batches", "gpu_avg_batch", "gpu_avg_batch_us",
}

// infoGPUKeys returns the field names of the "# Gpu" section of info, in
// order, and whether the section is there.
func infoGPUKeys(info string) ([]string, bool) {
	var keys []string
	in := false
	for _, line := range strings.Split(info, "\r\n") {
		switch {
		case strings.HasPrefix(line, "# "):
			in = line == "# Gpu"
			if in && keys == nil {
				keys = []string{}
			}
		case in && strings.Contains(line, ":"):
			keys = append(keys, line[:strings.Index(line, ":")])
		}
	}
	return keys, keys != nil
}

// infoText sends an INFO command and returns the bulk reply as plain text;
// DoS would quote it, hiding the CRLF line breaks infoGPUKeys splits on.
func infoText(t *testing.T, c *testutil.Client, args ...string) string {
	t.Helper()
	v, err := c.Do(args...)
	if err != nil || v.Type == '-' {
		t.Fatalf("%v: %v %s", args, err, v.Str)
	}
	return string(v.Str)
}

// TestInfoGPUSection checks the section with a fake helper connected, with
// vset-gpu off, and its absence from a plain INFO.
func TestInfoGPUSection(t *testing.T) {
	f := server.StartFakeGPU(t)
	srv, addr := testutil.StartServerOpts(t, testutil.Options{
		Mutate: func(c *config.Config) {
			if err := c.Set("vset-gpu-socket", f.Path, true); err != nil {
				t.Fatal(err)
			}
		},
	})
	gpuWaitFor(t, "connect", 3*time.Second, srv.GPU().Connected)
	c := testutil.MustDial(t, addr)

	info := infoText(t, c, "INFO", "gpu")
	keys, ok := infoGPUKeys(info)
	if !ok {
		t.Fatalf("INFO gpu has no # Gpu section:\n%s", info)
	}
	if strings.Join(keys, ",") != strings.Join(infoGPUFields, ",") {
		t.Errorf("fields = %v, want %v", keys, infoGPUFields)
	}
	for want, line := range map[string]string{
		"connected": "gpu_helper:connected", "fake": "gpu_device:fake", "7.5": "gpu_compute:7.5",
	} {
		if !strings.Contains(info, line+"\r\n") {
			t.Errorf("INFO gpu lacks %q (%s)", line, want)
		}
	}

	for _, arg := range []string{"all", "everything"} {
		if _, ok := infoGPUKeys(infoText(t, c, "INFO", arg)); !ok {
			t.Errorf("INFO %s has no # Gpu section", arg)
		}
	}
	for _, args := range [][]string{{"INFO"}, {"INFO", "default"}, {"INFO", "server"}} {
		if _, ok := infoGPUKeys(infoText(t, c, args...)); ok {
			t.Errorf("%v has a # Gpu section", args)
		}
	}

	if r, err := c.Do("CONFIG", "SET", "vset-gpu", "off"); err != nil || r.Type == 'e' {
		t.Fatalf("CONFIG SET vset-gpu off: %v %v", r, err)
	}
	info = infoText(t, c, "INFO", "gpu")
	if !strings.Contains(info, "gpu_helper:off\r\n") {
		t.Errorf("vset-gpu off: INFO gpu lacks gpu_helper:off:\n%s", info)
	}
	if keys, _ := infoGPUKeys(info); len(keys) != len(infoGPUFields) {
		t.Errorf("vset-gpu off: %d fields, want %d", len(keys), len(infoGPUFields))
	}
}
