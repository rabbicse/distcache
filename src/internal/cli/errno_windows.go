//go:build windows

// Errno wording on Windows: Winsock codes get the C library's text, so
// messages read as redis-cli prints them on Linux and macOS.

package cli

import "syscall"

// wsaECONNREFUSED is the Winsock code for a refused connection (winerror.h).
const wsaECONNREFUSED = syscall.Errno(10061)

// errnoText renders errno as strerror would: "Connection refused".
func errnoText(errno syscall.Errno) string {
	if errno == wsaECONNREFUSED {
		return "Connection refused"
	}
	return capitalize(errno.Error())
}
