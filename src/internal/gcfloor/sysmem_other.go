//go:build !linux && !darwin

// The machine's memory on other systems: not read, so auto sizing falls back
// to maxmemory or AutoMinBase.

package gcfloor

// systemMemory returns 0: the machine's memory is not known here.
func systemMemory() int64 { return 0 }
