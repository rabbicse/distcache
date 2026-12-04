//go:build !race

// raceEnabled reports that the race detector is off (built without -race).

package server_test

// raceEnabled is false in builds without -race, where timing-sensitive
// checks run.
const raceEnabled = false
