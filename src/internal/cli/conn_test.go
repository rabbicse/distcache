// Tests for the CLI connection against a hostile server.

package cli

import (
	"net"
	"strings"
	"testing"
)

// TestCLIRejectsDeepReply points the CLI at a fake server that answers PING
// with 2000 nested array levels. The CLI must print an error and exit
// non-zero instead of overflowing its stack.
func TestCLIRejectsDeepReply(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = c.Close() }()
		buf := make([]byte, 4096)
		if _, err := c.Read(buf); err != nil {
			return
		}
		_, _ = c.Write([]byte(strings.Repeat("*1\r\n", 2000) + ":1\r\n"))
	}()
	r := runCLI(t, ln.Addr().String(), "", "PING")
	if r.status == 0 {
		t.Errorf("status 0, want non-zero: %+v", r)
	}
	if !strings.Contains(r.stderr, "nested") {
		t.Errorf("stderr %q does not mention nesting", r.stderr)
	}
}
