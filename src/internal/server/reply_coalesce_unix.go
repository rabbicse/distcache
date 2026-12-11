//go:build unix

// Non-blocking read for reply coalescing on Unix.

package server

import (
	"net"
	"syscall"
)

// readNow reads, without waiting, what conn has already received into
// pending (at most coalesceReadSize bytes) and returns the byte count. Go
// keeps sockets in non-blocking mode, so the read fails with EAGAIN when
// nothing has arrived. It reads nothing while earlier input is pending, a
// read error is recorded, or conn is not a plain socket (TLS, tests).
func (c *countingReader) readNow(conn net.Conn) int {
	if len(c.pending) > 0 || c.err != nil {
		return 0
	}
	sc, ok := conn.(syscall.Conn)
	if !ok {
		return 0
	}
	rc, err := sc.SyscallConn()
	if err != nil {
		return 0
	}
	if cap(c.spare) < coalesceReadSize {
		c.spare = make([]byte, coalesceReadSize)
	}
	buf := c.spare[:coalesceReadSize]
	n := 0
	// Returning true from the callback tells RawConn.Read not to wait.
	_ = rc.Read(func(fd uintptr) bool {
		for {
			k, rerr := syscall.Read(int(fd), buf)
			if rerr == syscall.EINTR {
				continue
			}
			if rerr == nil && k > 0 {
				n = k
			}
			return true
		}
	})
	if n > 0 {
		c.n.Add(int64(n))
		c.pending = buf[:n]
	}
	return n
}
