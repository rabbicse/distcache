// The machine's memory on macOS, from the hw.memsize sysctl.

package gcfloor

import (
	"encoding/binary"
	"syscall"
)

// systemMemory returns the machine's RAM in bytes, or 0 if it is unknown.
// syscall.Sysctl returns the raw little-endian uint64 as a string with
// trailing zero bytes trimmed, so they are put back before decoding.
func systemMemory() int64 {
	s, err := syscall.Sysctl("hw.memsize")
	if err != nil || len(s) == 0 || len(s) > 8 {
		return 0
	}
	var b [8]byte
	copy(b[:], s)
	return int64(binary.LittleEndian.Uint64(b[:]))
}
