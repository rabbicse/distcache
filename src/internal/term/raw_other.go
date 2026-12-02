//go:build !darwin && !linux && !windows

// Fallback for platforms without raw-mode support: the CLI reads plain
// lines there, as it does when stdin is not a terminal.

package term

import "errors"

// errUnsupported is returned by MakeRaw on platforms without support.
var errUnsupported = errors.New("raw terminal mode is not supported on this platform")

// IsTerminal reports false: without raw mode the editor cannot be used.
func IsTerminal(fd uintptr) bool { return false }

// MakeRaw is not supported here.
func MakeRaw(fd uintptr) (restore func() error, err error) { return nil, errUnsupported }

// Width returns 80.
func Width(fd uintptr) int { return 80 }

// EnableVirtualTerminal is a no-op.
func EnableVirtualTerminal(fd uintptr) error { return nil }
