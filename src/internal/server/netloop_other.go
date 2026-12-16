//go:build !linux

// net-mode epoll exists only on Linux; elsewhere connections stay on
// goroutines.

package server

import "errors"

// markLoopHandOff has nothing to mark without event loops.
func markLoopHandOff(map[string]*Command) {}

// newEventLoops reports that event loops are not available here.
func newEventLoops(*Server) (eventLoops, error) {
	return nil, errors.New("net-mode epoll needs Linux")
}
