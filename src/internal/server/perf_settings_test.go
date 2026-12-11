// Integration tests for the performance settings: threads in INFO and
// CONFIG GET/SET, and reply-coalesce on a split pipeline.

package server_test

import (
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// TestThreads_InfoAndConfig checks that INFO server reports threads and that
// CONFIG SET refuses it, as an immutable parameter.
func TestThreads_InfoAndConfig(t *testing.T) {
	_, addr := testutil.StartServer(t, func(c *config.Config) {
		if err := c.Set("threads", "3", true); err != nil {
			t.Fatal(err)
		}
	})
	c := testutil.MustDial(t, addr)
	info, err := c.Do("INFO", "server")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(info.Str), "\r\nthreads:3\r\n") {
		t.Errorf("INFO server has no threads:3:\n%s", info.Str)
	}
	if got := c.DoS("CONFIG", "GET", "threads"); !strings.Contains(got, "3") {
		t.Errorf("CONFIG GET threads = %s", got)
	}
	if got := c.DoS("CONFIG", "GET", "io-threads"); !strings.Contains(got, "3") {
		t.Errorf("CONFIG GET io-threads = %s", got)
	}
	if got := c.DoS("CONFIG", "SET", "threads", "2"); !strings.Contains(got, "immutable") {
		t.Errorf("CONFIG SET threads = %s, want an immutable config error", got)
	}
}

// infoStat returns an integer field of INFO stats.
func infoStat(t *testing.T, c *testutil.Client, field string) int64 {
	t.Helper()
	v, err := c.Do("INFO", "stats")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(v.Str), "\r\n") {
		if val, ok := strings.CutPrefix(line, field+":"); ok {
			n, err := strconv.ParseInt(val, 10, 64)
			if err != nil {
				t.Fatalf("INFO %s = %q", field, val)
			}
			return n
		}
	}
	t.Fatalf("INFO stats has no %s", field)
	return 0
}

// splitPipeline sends PING, DEBUG SLEEP 0.1 and SET k v in one segment, then
// GET k 20 ms later, while the sleep runs, and checks the four replies.
func splitPipeline(t *testing.T, c *testutil.Client) {
	t.Helper()
	first := "*1\r\n$4\r\nPING\r\n*3\r\n$5\r\nDEBUG\r\n$5\r\nSLEEP\r\n$3\r\n0.1\r\n" +
		"*3\r\n$3\r\nSET\r\n$1\r\nk\r\n$1\r\nv\r\n"
	if _, err := c.Conn.Write([]byte(first)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	if _, err := c.Conn.Write([]byte("*2\r\n$3\r\nGET\r\n$1\r\nk\r\n")); err != nil {
		t.Fatal(err)
	}
	var got []string
	for range 4 {
		v, err := c.Read()
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, testutil.Render(v, false))
	}
	want := []string{"+PONG", "+OK", "+OK", "v"}
	for i := range want {
		if !strings.Contains(got[i], want[i]) {
			t.Fatalf("replies = %q, want %q", got, want)
		}
	}
}

// TestReplyCoalesce_SplitPipeline checks that with reply-coalesce yes the
// second segment of a split pipeline, arrived while the first ran, is run
// before the replies are written (reply_coalesced counts it), with the
// replies unchanged; and that with no nothing is counted.
func TestReplyCoalesce_SplitPipeline(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("reply-coalesce reads without waiting only on Unix")
	}
	for _, on := range []string{"yes", "no"} {
		t.Run(on, func(t *testing.T) {
			_, addr := testutil.StartServer(t, func(c *config.Config) {
				if err := c.Set("reply-coalesce", on, true); err != nil {
					t.Fatal(err)
				}
			})
			c := testutil.MustDial(t, addr)
			splitPipeline(t, c)
			n := infoStat(t, testutil.MustDial(t, addr), "reply_coalesced")
			if on == "yes" && n < 1 {
				t.Errorf("reply_coalesced = %d with reply-coalesce yes, want >= 1", n)
			}
			if on == "no" && n != 0 {
				t.Errorf("reply_coalesced = %d with reply-coalesce no, want 0", n)
			}
			// One request at a time never coalesces.
			c2 := testutil.MustDial(t, addr)
			before := infoStat(t, c2, "reply_coalesced")
			for range 20 {
				if got := c2.DoS("PING"); got != "+PONG" {
					t.Fatalf("PING = %s", got)
				}
			}
			if after := infoStat(t, c2, "reply_coalesced"); after != before {
				t.Errorf("reply_coalesced moved from %d to %d for single requests", before, after)
			}
		})
	}
}
