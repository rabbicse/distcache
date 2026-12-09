// Internal test of the order COMMAND INFO lists command flags in.
package server

import (
	"slices"
	"testing"
)

// TestFlagWireRedisOrder checks that flagWire lists the flags Redis shows
// in the order of Redis 8.4's addReplyFlagsForCommand (server.c).
func TestFlagWireRedisOrder(t *testing.T) {
	redis := []string{"write", "readonly", "denyoom", "module", "admin", "pubsub", "noscript", "blocking",
		"loading", "stale", "skip_monitor", "skip_slowlog", "asking", "fast", "no_auth", "no_mandatory_keys",
		"no_async_loading", "no_multi", "movablekeys", "allow_busy"}
	last := -1
	for _, f := range flagWire {
		i := slices.Index(redis, f.name)
		if i < 0 {
			continue // a flag Redis hides, such as may_replicate
		}
		if i < last {
			t.Errorf("flag %q is listed after %q", f.name, redis[last])
		}
		last = i
	}
}
