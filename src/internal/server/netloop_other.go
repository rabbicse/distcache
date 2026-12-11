//go:build !linux

// net-mode epoll exists only on Linux; elsewhere connections stay on
// goroutines.

package server

import "errors"

// newEventLoops reports that event loops are not available here.
func newEventLoops(*Server) (eventLoops, error) {
	return nil, errors.New("net-mode epoll needs Linux")
}
