// Regression tests for blank inline request lines: Redis ignores them, so
// the connection stays open and the next command is answered, with or
// without a password and before AUTH.
package server_test

import (
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// TestBlankInlineLineIgnored sends blank and whitespace-only inline lines
// before PING and expects +PONG and no recovered panic.
func TestBlankInlineLineIgnored(t *testing.T) {
	s, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	if _, err := c.Conn.Write([]byte("\r\n\n   \r\nPING\r\n")); err != nil {
		t.Fatal(err)
	}
	v, err := c.Read()
	if err != nil {
		t.Fatalf("read after blank lines: %v", err)
	}
	if got := testutil.Render(v, false); got != "+PONG" {
		t.Fatalf("PING after blank lines: got %q, want +PONG", got)
	}
	if n := s.UnexpectedErrors(); n != 0 {
		t.Fatalf("unexpected errors = %d, want 0", n)
	}
}

// TestBlankInlineLineBeforeAuth sends a blank line to a password-protected
// server before AUTH: the throttle check must not see an empty command.
func TestBlankInlineLineBeforeAuth(t *testing.T) {
	s, addr := testutil.StartServer(t, func(c *config.Config) {
		if err := c.Set("requirepass", "secret", true); err != nil {
			t.Fatalf("requirepass: %v", err)
		}
	})
	c := testutil.MustDial(t, addr)
	if _, err := c.Conn.Write([]byte("\r\nAUTH secret\r\n\r\nPING\r\n")); err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"+OK", "+PONG"} {
		v, err := c.Read()
		if err != nil {
			t.Fatalf("reply %d: %v", i, err)
		}
		if got := testutil.Render(v, false); got != want {
			t.Fatalf("reply %d: got %q, want %q", i, got, want)
		}
	}
	if n := s.UnexpectedErrors(); n != 0 {
		t.Fatalf("unexpected errors = %d, want 0", n)
	}
}

// TestBlankLineEndsBatch sends a command and a trailing blank line in one
// write: the blank line is the last input buffered, so the PING's reply must
// be flushed then, not held until more input arrives.
func TestBlankLineEndsBatch(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	for _, in := range []string{"PING\r\n\r\n", "PING\r\n\n", "PING\r\n*0\r\n"} {
		c := testutil.MustDial(t, addr)
		if _, err := c.Conn.Write([]byte(in)); err != nil {
			t.Fatal(err)
		}
		if err := c.Conn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
			t.Fatal(err)
		}
		v, err := c.Read()
		if err != nil {
			t.Fatalf("%q: no reply: %v", in, err)
		}
		if got := testutil.Render(v, false); got != "+PONG" {
			t.Fatalf("%q: got %q, want +PONG", in, got)
		}
	}
}
