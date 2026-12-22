// Platform checks shared by tests.

package testutil

import (
	"runtime"
	"testing"
)

// FileModes reports whether this platform has Unix file modes and owners.
// Windows has neither: os.Stat reports 0666 or 0444 and chmod changes only
// the read-only bit, so the server's permission rules do not apply there.
const FileModes = runtime.GOOS != "windows"

// SkipWithoutFileModes skips a test of Unix permission rules on platforms
// without them.
func SkipWithoutFileModes(t testing.TB) {
	t.Helper()
	if !FileModes {
		t.Skip("no Unix file modes or owners on " + runtime.GOOS)
	}
}
