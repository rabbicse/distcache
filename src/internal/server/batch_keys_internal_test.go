// Test of what runBatch assumes about the batchable commands' keys.

package server

import (
	"testing"

	"github.com/rabbicse/distcache/src/internal/config"
)

// runBatch gives every command of a batch the first one's key string instead
// of reading the command's key spec, so the spec of a batchable command must
// name exactly argument 1.
func TestBatchableCommands_OnlyKeyIsFirstArgument(t *testing.T) {
	s := &Server{cfg: config.Default()}
	s.registerCommands()
	for _, name := range batchableCommands {
		cmd := s.commands[name]
		if cmd == nil || cmd.First != 1 || cmd.Last != 1 || cmd.Step != 1 || cmd.Keys != nil || cmd.LockKeys != nil || cmd.Has(FlagLockAll) {
			t.Errorf("%s: not a command whose only key is argument 1: %+v", name, cmd)
		}
	}
}
