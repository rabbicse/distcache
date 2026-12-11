// Tests that commands pipelined behind each other each see the current time.
package server_test

import (
	"testing"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// A key whose TTL runs out while a pipeline is being served is gone for the
// commands after that moment, and a slow command in the middle of a pipeline
// is timed as slow while the ones around it are not.
func TestPipelineClock_AdvancesBetweenCommands(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	expectPipeline(t, c,
		[]string{"CONFIG SET slowlog-log-slower-than 40000", "SLOWLOG RESET",
			"SET k v PX 30", "GET k", "DEBUG SLEEP 0.06", "GET k", "PTTL k", "SET after v PX 100000", "SLOWLOG LEN"},
		// DEBUG SLEEP is the only command over the threshold.
		[]string{"+OK", "+OK", "+OK", `"v"`, "+OK", "(nil)", ":-2", "+OK", ":1"})
}
