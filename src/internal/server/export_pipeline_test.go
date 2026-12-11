// Test hook that serves a caller-supplied connection.

package server

import "net"

// ServeConn runs conn through the same client loop an accepted connection
// gets and returns when the loop ends. It lets a benchmark drive the whole
// request path with a connection that costs no system calls.
func (s *Server) ServeConn(conn net.Conn) { s.serveClient(s.newClient(conn)) }
