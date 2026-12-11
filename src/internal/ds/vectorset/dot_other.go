//go:build !amd64

package vectorset

// dotQ8 is the dot product of two int8 vectors of equal length.
func dotQ8(x, y []int8) int32 { return dotQ8Generic(x, y) }
