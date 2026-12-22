//go:build !windows

// Errno wording on platforms whose errors already read as the C library's.

package cli

import "syscall"

// errnoText renders errno as strerror would: "Connection refused".
func errnoText(errno syscall.Errno) string { return capitalize(errno.Error()) }
