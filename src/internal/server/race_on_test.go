//go:build race

// raceEnabled reports that the race detector is on (built with -race).

package server_test

// raceEnabled is true in -race builds, where timing-sensitive checks are
// skipped.
const raceEnabled = true
