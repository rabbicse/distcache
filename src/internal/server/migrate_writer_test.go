// Test of the writer that streams a value to a MIGRATE target.

package server

import (
	"io"
	"net"
	"testing"
	"time"
)

// Bytes past the length announced to the target would be read as the next
// command, so they must not be sent.
func TestMigrateWriterRejectsOverrun(t *testing.T) {
	conn, peer := net.Pipe()
	received := make(chan string, 1)
	go func() {
		b, _ := io.ReadAll(peer)
		received <- string(b)
	}()
	w := &migrateWriter{conn: &migrateConn{conn: conn}, timeout: time.Second, size: 4}
	if _, err := w.Write([]byte("abc")); err != nil {
		t.Fatal(err)
	}
	if n, err := w.Write([]byte("de")); err == nil || n != 0 {
		t.Errorf("Write past the size = %d, %v, want an error", n, err)
	}
	_ = conn.Close()
	if got := <-received; got != "abc" {
		t.Errorf("sent %q, want %q", got, "abc")
	}
}
