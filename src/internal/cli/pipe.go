// --pipe: mass insertion. Raw protocol from stdin is streamed to the
// server while the replies are read concurrently. After the input ends an
// ECHO of a random marker is sent; its reply tells us the server has
// answered everything, exactly as redis-cli detects the end of transfer.

package cli

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"sync/atomic"
	"time"

	"github.com/rabbicse/distcache/src/internal/resp"
)

// pipe runs --pipe and returns the exit status: 1 if any reply was an
// error or the replies stopped coming.
func (c *CLI) pipe() int {
	marker := make([]byte, 20)
	if _, err := rand.Read(marker); err != nil {
		_, _ = fmt.Fprintf(c.env.Stderr, "Error: %s\n", err)
		return 1
	}
	magic := []byte(hex.EncodeToString(marker))

	var transferDone atomic.Bool
	writeErr := make(chan error, 1)
	go func() {
		w := c.conn.Writer()
		_, err := io.Copy(w, c.env.Stdin)
		if err == nil {
			_, err = w.Write(resp.AppendCommand(nil, []byte("ECHO"), magic))
		}
		if err == nil {
			err = w.Flush()
		}
		if err == nil {
			_, _ = fmt.Fprintln(c.env.Stdout, "All data transferred. Waiting for the last reply...")
			transferDone.Store(true)
			if c.opts.PipeTimeout > 0 {
				c.conn.SetReadDeadline(time.Now().Add(c.opts.PipeTimeout))
			}
		}
		writeErr <- err
	}()

	var errorCount, replies int64
	for {
		v, err := c.conn.Read()
		if err != nil {
			var netErr net.Error
			if errors.As(err, &netErr) && netErr.Timeout() && transferDone.Load() {
				_, _ = fmt.Fprintf(c.env.Stderr, "No replies for %d seconds: exiting.\n", int(c.opts.PipeTimeout/time.Second))
				return 1
			}
			if werr := drainError(writeErr); werr != nil {
				err = werr
			}
			_, _ = fmt.Fprintf(c.env.Stderr, "Error reading replies from server: %s\n", describeNetError(err))
			return 1
		}
		if transferDone.Load() && c.opts.PipeTimeout > 0 {
			c.conn.SetReadDeadline(time.Now().Add(c.opts.PipeTimeout))
		}
		if v.Type == '$' && bytes.Equal(v.Str, magic) {
			break
		}
		replies++
		if v.Type == '-' {
			errorCount++
			_, _ = fmt.Fprintf(c.env.Stderr, "%s\n", v.Str)
		}
	}
	if err := <-writeErr; err != nil {
		_, _ = fmt.Fprintf(c.env.Stderr, "Error writing to the server: %s\n", describeNetError(err))
		return 1
	}
	_, _ = fmt.Fprintln(c.env.Stdout, "Last reply received from server.")
	_, _ = fmt.Fprintf(c.env.Stdout, "errors: %d, replies: %d\n", errorCount, replies)
	if errorCount > 0 {
		return 1
	}
	return 0
}

// drainError returns the writer's error if it has finished, else nil.
func drainError(ch <-chan error) error {
	select {
	case err := <-ch:
		return err
	default:
		return nil
	}
}
