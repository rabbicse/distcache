//go:build windows

// Socket error classes on Windows, where sockets fail with Winsock codes and
// the syscall package's POSIX-named constants (syscall.EADDRNOTAVAIL and so
// on) are invented values that no socket call returns.

package server

import (
	"errors"
	"syscall"
)

// Winsock error codes (winerror.h).
const (
	wsaEAFNOSUPPORT  = syscall.Errno(10047)
	wsaEADDRNOTAVAIL = syscall.Errno(10049)
	wsaECONNREFUSED  = syscall.Errno(10061)
)

// addrUnavailable reports a listen error meaning this host has no such
// address or address family.
func addrUnavailable(err error) bool {
	return errors.Is(err, wsaEADDRNOTAVAIL) || errors.Is(err, wsaEAFNOSUPPORT)
}

// connRefused reports a dial error meaning nothing listens there, which is
// also what a Unix-domain socket file without a listener gives on Windows.
func connRefused(err error) bool { return errors.Is(err, wsaECONNREFUSED) }
