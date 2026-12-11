//go:build !race

// Whether the tests run under the race detector (see TestCompressAllocations).

package compress

// raceEnabled reports a -race build, where sync.Pool drops objects at random
// and allocation counts are not meaningful.
const raceEnabled = false
