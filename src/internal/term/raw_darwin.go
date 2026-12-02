// termios ioctl request numbers on macOS.

package term

import "syscall"

// The BSD names for reading and writing terminal attributes.
const (
	ioctlGetTermios = syscall.TIOCGETA
	ioctlSetTermios = syscall.TIOCSETA
)
