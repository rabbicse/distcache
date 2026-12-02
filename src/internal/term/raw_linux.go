// termios ioctl request numbers on Linux.

package term

import "syscall"

// The Linux names for reading and writing terminal attributes.
const (
	ioctlGetTermios = syscall.TCGETS
	ioctlSetTermios = syscall.TCSETS
)
