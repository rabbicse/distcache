// Tests of the GPU tab of the Server section: it is listed and shows the
// helper's fields while INFO gpu reports a helper (connected or not), and is
// neither listed nor filled when vset-gpu is off.

package web

import (
	"net/http"
	"strings"
	"testing"
)

// TestServerGPUTab checks the tab with no helper connected (disconnected, the
// default) and then with vset-gpu off.
func TestServerGPUTab(t *testing.T) {
	e := newConsoleEnv(t)
	code, body := e.get("/server/gpu", nil)
	if code != http.StatusOK {
		t.Fatalf("got status %d, want 200", code)
	}
	wantAll(t, "gpu page", body, `aria-current="page">GPU</a>`, "disconnected",
		"Routed for TRUTH", "Fallbacks", "stale", "nomirror", "Mirrors")
	_, body = e.get("/server/slowlog", nil)
	wantAll(t, "slow log page", body, `<a href="/server/gpu">GPU</a>`)

	e.exec(t, "CONFIG SET vset-gpu off")
	_, body = e.get("/server/slowlog", nil)
	if strings.Contains(body, `/server/gpu`) {
		t.Error("slow log page lists the GPU tab with vset-gpu off")
	}
	_, body = e.get("/server/gpu", nil)
	if strings.Contains(body, "Routed for TRUTH") {
		t.Error("GPU page shows the fields with vset-gpu off")
	}
}
