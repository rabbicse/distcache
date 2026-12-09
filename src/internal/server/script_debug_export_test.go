// Test-only exports for the Lua debugger tests.

package server

import (
	"errors"
	"time"

	"github.com/rabbicse/distcache/src/internal/storage"
)

// SetLdbSendTimeout shortens the Lua debugger's write deadline and returns a
// function that restores it. Tests using it must not run in parallel.
func SetLdbSendTimeout(d time.Duration) (restore func()) {
	old := ldbSendTimeout
	ldbSendTimeout = d
	return func() { ldbSendTimeout = old }
}

// FailLdbUndo makes starting a YES-mode session's undo log fail, and returns a
// function that restores it. Tests using it must not run in parallel.
func FailLdbUndo() (restore func()) {
	old := ldbBeginUndo
	ldbBeginUndo = func(*storage.Keyspace) error { return errors.New("undo log unavailable") }
	return func() { ldbBeginUndo = old }
}
