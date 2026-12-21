// The machine's memory on Linux, from sysinfo(2).

package gcfloor

import "syscall"

// systemMemory returns the machine's RAM in bytes, or 0 if it is unknown.
func systemMemory() int64 {
	var info syscall.Sysinfo_t
	if err := syscall.Sysinfo(&info); err != nil {
		return 0
	}
	return int64(info.Totalram) * int64(info.Unit)
}
