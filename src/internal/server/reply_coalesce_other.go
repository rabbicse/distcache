//go:build !unix

// Reply coalescing is a no-op where there is no non-blocking socket read.

package server

import "net"

// readNow reads nothing on this platform.
func (c *countingReader) readNow(conn net.Conn) int { return 0 }
