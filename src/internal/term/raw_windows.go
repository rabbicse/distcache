//go:build windows

// Raw console mode and window size on Windows through kernel32's console
// API. With ENABLE_VIRTUAL_TERMINAL_INPUT the console delivers arrow keys
// as the same escape sequences a Unix terminal sends, so the editor needs
// no Windows-specific key handling.

package term

import (
	"syscall"
	"unsafe"
)

// Console mode flags from the Windows SDK (wincon.h).
const (
	enableProcessedInput       = 0x0001
	enableLineInput            = 0x0002
	enableEchoInput            = 0x0004
	enableVirtualTerminalInput = 0x0200

	enableProcessedOutput           = 0x0001
	enableVirtualTerminalProcessing = 0x0004
)

var (
	kernel32                       = syscall.NewLazyDLL("kernel32.dll")
	procGetConsoleMode             = kernel32.NewProc("GetConsoleMode")
	procSetConsoleMode             = kernel32.NewProc("SetConsoleMode")
	procGetConsoleScreenBufferInfo = kernel32.NewProc("GetConsoleScreenBufferInfo")
)

// coord is the Windows COORD structure.
type coord struct{ X, Y int16 }

// smallRect is the Windows SMALL_RECT structure.
type smallRect struct{ Left, Top, Right, Bottom int16 }

// screenBufferInfo is CONSOLE_SCREEN_BUFFER_INFO.
type screenBufferInfo struct {
	Size              coord
	CursorPosition    coord
	Attributes        uint16
	Window            smallRect
	MaximumWindowSize coord
}

// getConsoleMode returns the mode of console handle h.
func getConsoleMode(h uintptr) (uint32, error) {
	var mode uint32
	r, _, err := procGetConsoleMode.Call(h, uintptr(unsafe.Pointer(&mode)))
	if r == 0 {
		return 0, err
	}
	return mode, nil
}

// setConsoleMode sets the mode of console handle h.
func setConsoleMode(h uintptr, mode uint32) error {
	r, _, err := procSetConsoleMode.Call(h, uintptr(mode))
	if r == 0 {
		return err
	}
	return nil
}

// IsTerminal reports whether fd is a console handle.
func IsTerminal(fd uintptr) bool {
	_, err := getConsoleMode(fd)
	return err == nil
}

// MakeRaw switches the console input handle fd to raw mode: no line
// input, no echo, Ctrl-C delivered as a key, and virtual-terminal input.
// The returned function restores the previous mode.
func MakeRaw(fd uintptr) (restore func() error, err error) {
	old, err := getConsoleMode(fd)
	if err != nil {
		return nil, err
	}
	raw := old&^(enableProcessedInput|enableLineInput|enableEchoInput) | enableVirtualTerminalInput
	if err := setConsoleMode(fd, raw); err != nil {
		return nil, err
	}
	return func() error { return setConsoleMode(fd, old) }, nil
}

// EnableVirtualTerminal makes the console output handle fd interpret the
// escape sequences the editor writes.
func EnableVirtualTerminal(fd uintptr) error {
	mode, err := getConsoleMode(fd)
	if err != nil {
		return err
	}
	return setConsoleMode(fd, mode|enableProcessedOutput|enableVirtualTerminalProcessing)
}

// Width returns the console window's width in columns, or 80 when
// unknown. fd must be an output handle.
func Width(fd uintptr) int {
	var info screenBufferInfo
	r, _, _ := procGetConsoleScreenBufferInfo.Call(fd, uintptr(unsafe.Pointer(&info)))
	if r == 0 {
		return 80
	}
	if w := int(info.Window.Right-info.Window.Left) + 1; w > 0 {
		return w
	}
	return 80
}
