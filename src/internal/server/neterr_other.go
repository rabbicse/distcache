//go:build !windows

// Socket error classes on platforms whose errors are POSIX errno values.

package server

import (
	"errors"
	"syscall"
)

// addrUnavailable reports a listen error meaning this host has no such
// address or address family (EADDRNOTAVAIL, EAFNOSUPPORT).
func addrUnavailable(err error) bool {
	return errors.Is(err, syscall.EADDRNOTAVAIL) || errors.Is(err, syscall.EAFNOSUPPORT)
}

// connRefused reports a dial error meaning nothing listens there (ECONNREFUSED).
func connRefused(err error) bool { return errors.Is(err, syscall.ECONNREFUSED) }
