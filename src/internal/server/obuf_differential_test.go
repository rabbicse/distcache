// Differential test of CONFIG GET/SET client-output-buffer-limit against a real Redis.

package server_test

import (
	"testing"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// defaultOutputLimits is the Redis default value of client-output-buffer-limit.
const defaultOutputLimits = "normal 0 0 0 slave 268435456 67108864 60 pubsub 33554432 8388608 60"

// TestOutputLimitConfigDifferential compares CONFIG replies for
// client-output-buffer-limit with Redis. It changes the shared Redis, so it
// is not parallel and resets the setting at the end and on cleanup.
func TestOutputLimitConfigDifferential(t *testing.T) {
	if addr, ok := testutil.StartRedis(t); ok {
		t.Cleanup(func() {
			c := testutil.MustDial(t, addr)
			_, _ = c.Do("CONFIG", "SET", "client-output-buffer-limit", defaultOutputLimits)
		})
	}
	testutil.Differential(t, []testutil.Step{
		testutil.S("", "CONFIG", "GET", "client-output-buffer-limit"),
		testutil.S("", "CONFIG", "SET", "client-output-buffer-limit", "pubsub 32mb 8mb 60"),
		testutil.S("", "CONFIG", "SET", "client-output-buffer-limit", "replica 1gb 0 0 normal 1mb 512kb 10"),
		testutil.S("", "CONFIG", "GET", "client-output-buffer-limit"),
		testutil.S("", "CONFIG", "SET", "client-output-buffer-limit", "bogus 1 2 3"),
		testutil.S("", "CONFIG", "SET", "client-output-buffer-limit", "normal 1 2"),
		testutil.S("", "CONFIG", "SET", "client-output-buffer-limit", "normal -1 0 0"),
		testutil.S("", "CONFIG", "SET", "client-output-buffer-limit", defaultOutputLimits),
	}, nil)
}
