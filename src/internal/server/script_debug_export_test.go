// Test-only exports for the Lua debugger tests.

package server

import "time"

// SetLdbSendTimeout shortens the Lua debugger's write deadline and returns a
// function that restores it. Tests using it must not run in parallel.
func SetLdbSendTimeout(d time.Duration) (restore func()) {
	old := ldbSendTimeout
	ldbSendTimeout = d
	return func() { ldbSendTimeout = old }
}
