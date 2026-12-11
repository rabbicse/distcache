//go:build linux

// loopConn: the net.Conn of a client served by an event loop (net-mode
// epoll). It owns a raw non-blocking socket that Go's own poller does not
// know about; when the client is handed to a goroutine it becomes a normal
// net.Conn and every method is passed on to that.

package server

import (
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// errWouldBlock is what a loopConn read returns when the socket has no
// input: the event loop waits for epoll instead.
var errWouldBlock = errors.New("would block")

// errLoopConnClosed is returned by a loopConn used after it was closed.
var errLoopConnClosed = errors.New("use of closed network connection")

// loopConn is a client socket served by an event loop.
type loopConn struct {
	// mu guards fd, closed and backlog. Writes hold it for each
	// non-blocking write call and the loop to close or hand over fd, so a
	// write never reaches a reused descriptor.
	mu     sync.Mutex
	fd     int  // -1 once released or handed over
	closed bool // Close was called: the socket is shut down
	// backlog is output the socket could not take; once there is some the
	// loop hands the client over, and the new goroutine writes it first.
	backlog []byte
	// nc is the goroutine-mode connection after a hand-over.
	nc           atomic.Pointer[net.Conn]
	laddr, raddr net.Addr
	// writeDeadline is the write deadline in Unix nanoseconds; 0 is none.
	writeDeadline atomic.Int64
	// c is the client the loop serves on this socket.
	c *Client
}

// handed returns the goroutine-mode connection, or nil while the loop
// serves the client.
func (h *loopConn) handed() net.Conn {
	if p := h.nc.Load(); p != nil {
		return *p
	}
	return nil
}

// Read reads what the socket has without waiting: errWouldBlock when
// nothing has arrived, io.EOF when the peer closed. Only the loop reads.
func (h *loopConn) Read(p []byte) (int, error) {
	if nc := h.handed(); nc != nil {
		return nc.Read(p)
	}
	if len(p) == 0 {
		return 0, nil
	}
	fd := h.fd // only the loop changes fd, and only the loop reads
	if fd < 0 {
		return 0, errLoopConnClosed
	}
	for {
		n, err := syscall.Read(fd, p)
		switch {
		case err == syscall.EINTR:
			continue
		case err == syscall.EAGAIN:
			return 0, errWouldBlock
		case err != nil:
			return 0, err
		case n == 0:
			return 0, io.EOF
		}
		return n, nil
	}
}

// Write writes p without waiting. What the socket cannot take is kept in
// backlog (and so is all later output, to keep the order), and Write
// reports success: the loop sees backlogged and hands the client to a
// goroutine, which sends the backlog first. A client that stops reading
// therefore never holds up its loop. Safe from any goroutine.
func (h *loopConn) Write(p []byte) (int, error) {
	h.mu.Lock()
	if nc := h.handed(); nc != nil {
		h.mu.Unlock()
		return nc.Write(p)
	}
	defer h.mu.Unlock()
	if h.fd < 0 || h.closed {
		return 0, errLoopConnClosed
	}
	if len(h.backlog) > 0 {
		h.backlog = append(h.backlog, p...)
		return len(p), nil
	}
	done := 0
	for done < len(p) {
		n, err := syscall.Write(h.fd, p[done:])
		switch {
		case err == syscall.EINTR:
			continue
		case err == syscall.EAGAIN:
			h.backlog = append(h.backlog, p[done:]...)
			return len(p), nil
		case err != nil:
			return done, err
		}
		done += n
	}
	return done, nil
}

// backlogged reports whether output is waiting for room in the socket.
func (h *loopConn) backlogged() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.backlog) > 0
}

// Close shuts the socket down; the loop sees the end of input and releases
// the descriptor. After a hand-over it closes the goroutine-mode connection.
// It is safe from any goroutine.
func (h *loopConn) Close() error {
	h.mu.Lock()
	if nc := h.handed(); nc != nil {
		h.mu.Unlock()
		return nc.Close()
	}
	if h.closed {
		h.mu.Unlock()
		return nil
	}
	h.closed = true
	fd := h.fd
	if fd >= 0 {
		_ = syscall.Shutdown(fd, syscall.SHUT_RDWR) // wakes the loop with EOF
	}
	h.mu.Unlock()
	return nil
}

// release closes the descriptor. Only the loop calls it, after removing it
// from epoll.
func (h *loopConn) release() {
	h.mu.Lock()
	if h.fd >= 0 {
		_ = syscall.Close(h.fd)
		h.fd = -1
	}
	h.closed = true
	h.mu.Unlock()
}

// detach turns the socket into a goroutine-mode net.Conn, which every
// method uses from then on, and returns the backlog the caller must write
// to it before anything else. Only the loop calls it, after removing the
// descriptor from epoll. A Close that came first is applied to the new
// connection.
func (h *loopConn) detach() ([]byte, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	fd := h.fd
	if fd < 0 {
		return nil, errLoopConnClosed
	}
	h.fd = -1
	f := os.NewFile(uintptr(fd), "distcache-client")
	nc, err := net.FileConn(f) // a duplicate, registered with Go's poller
	_ = f.Close()              // closes fd itself
	if err != nil {
		h.closed = true
		return nil, err
	}
	if d := h.writeDeadline.Load(); d != 0 {
		_ = nc.SetWriteDeadline(time.Unix(0, d))
	}
	h.nc.Store(&nc)
	if h.closed {
		_ = nc.Close()
	}
	backlog := h.backlog
	h.backlog = nil
	return backlog, nil
}

// LocalAddr returns the local address.
func (h *loopConn) LocalAddr() net.Addr { return h.laddr }

// RemoteAddr returns the peer's address.
func (h *loopConn) RemoteAddr() net.Addr { return h.raddr }

// SetDeadline sets both deadlines.
func (h *loopConn) SetDeadline(t time.Time) error {
	if nc := h.handed(); nc != nil {
		return nc.SetDeadline(t)
	}
	return h.SetWriteDeadline(t)
}

// SetReadDeadline is passed on after a hand-over. On the loop reads never
// wait, and the idle timeout is the loop's sweep.
func (h *loopConn) SetReadDeadline(t time.Time) error {
	if nc := h.handed(); nc != nil {
		return nc.SetReadDeadline(t)
	}
	return nil
}

// SetWriteDeadline is kept for the goroutine-mode connection after a
// hand-over; on the loop writes never wait.
func (h *loopConn) SetWriteDeadline(t time.Time) error {
	if nc := h.handed(); nc != nil {
		return nc.SetWriteDeadline(t)
	}
	if t.IsZero() {
		h.writeDeadline.Store(0)
	} else {
		h.writeDeadline.Store(t.UnixNano())
	}
	return nil
}

// SetNoDelay sets TCP_NODELAY (applyReplicaNoDelay uses it).
func (h *loopConn) SetNoDelay(on bool) error {
	if nc := h.handed(); nc != nil {
		if tc, ok := nc.(*net.TCPConn); ok {
			return tc.SetNoDelay(on)
		}
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.fd < 0 {
		return errLoopConnClosed
	}
	v := 0
	if on {
		v = 1
	}
	return syscall.SetsockoptInt(h.fd, syscall.IPPROTO_TCP, syscall.TCP_NODELAY, v)
}

// SyscallConn gives the goroutine-mode connection's raw access after a
// hand-over; on the loop there is none (reply-coalesce then does nothing:
// the loop already reads all input that has arrived).
func (h *loopConn) SyscallConn() (syscall.RawConn, error) {
	if nc := h.handed(); nc != nil {
		if sc, ok := nc.(syscall.Conn); ok {
			return sc.SyscallConn()
		}
	}
	return nil, errors.New("no raw access to an event loop connection")
}
