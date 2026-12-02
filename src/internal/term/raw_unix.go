//go:build darwin || linux

// Raw terminal mode and window size on Linux and macOS through termios
// ioctls; the request numbers differ per OS and live in raw_linux.go and
// raw_darwin.go.

package term

import (
	"syscall"
	"unsafe"
)

// IsTerminal reports whether fd is a terminal.
func IsTerminal(fd uintptr) bool {
	_, err := getTermios(fd)
	return err == nil
}

// MakeRaw puts the terminal fd into raw mode: no echo, no line buffering,
// no signals from Ctrl-C and no CR-to-LF translation, so the editor sees
// every key. Output processing stays on. The returned function restores
// the previous mode.
func MakeRaw(fd uintptr) (restore func() error, err error) {
	old, err := getTermios(fd)
	if err != nil {
		return nil, err
	}
	raw := *old
	raw.Iflag &^= syscall.BRKINT | syscall.ICRNL | syscall.INPCK | syscall.ISTRIP | syscall.IXON
	raw.Cflag |= syscall.CS8
	raw.Lflag &^= syscall.ECHO | syscall.ICANON | syscall.IEXTEN | syscall.ISIG
	raw.Cc[syscall.VMIN] = 1
	raw.Cc[syscall.VTIME] = 0
	if err := setTermios(fd, &raw); err != nil {
		return nil, err
	}
	return func() error { return setTermios(fd, old) }, nil
}

// winsize is the kernel's struct winsize.
type winsize struct {
	Rows, Cols, XPixels, YPixels uint16
}

// Width returns the terminal's width in columns, or 80 when unknown.
func Width(fd uintptr) int {
	var ws winsize
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, uintptr(syscall.TIOCGWINSZ), uintptr(unsafe.Pointer(&ws)))
	if errno != 0 || ws.Cols == 0 {
		return 80
	}
	return int(ws.Cols)
}

// EnableVirtualTerminal is a no-op on Unix terminals, which always
// understand escape sequences.
func EnableVirtualTerminal(fd uintptr) error { return nil }

// getTermios reads the terminal attributes of fd.
func getTermios(fd uintptr) (*syscall.Termios, error) {
	var t syscall.Termios
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, ioctlGetTermios, uintptr(unsafe.Pointer(&t)))
	if errno != 0 {
		return nil, errno
	}
	return &t, nil
}

// setTermios applies t to fd.
func setTermios(fd uintptr, t *syscall.Termios) error {
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, ioctlSetTermios, uintptr(unsafe.Pointer(t)))
	if errno != 0 {
		return errno
	}
	return nil
}
