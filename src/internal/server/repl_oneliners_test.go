// Tests for REPLICAOF edge cases around the replica link: a REPLICAOF
// arriving on the master link itself must not wait for its own link, and
// concurrent REPLICAOF NO ONE must promote only once.
package server_test

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/resp"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// wedged reports a wedged server and exits the test binary: the server's
// shutdown would wait on the wedged link too, so a t.Fatal would hang the
// package until its timeout instead of failing.
func wedged(t *testing.T, format string, args ...any) {
	t.Helper()
	fmt.Fprintf(os.Stderr, "FAIL %s: "+format+"\n", append([]any{t.Name()}, args...)...)
	os.Exit(1)
}

// doWithin runs c.DoS(args...) and fails if it does not return within d.
func doWithin(t *testing.T, d time.Duration, c *testutil.Client, args ...string) string {
	t.Helper()
	ch := make(chan string, 1)
	go func() { ch <- c.DoS(args...) }()
	select {
	case got := <-ch:
		return got
	case <-time.After(d):
		wedged(t, "%v did not return within %v (deadlock)", args, d)
		return ""
	}
}

// TestReplicaofOnMasterLinkDoesNotWedge checks that a master that sends
// REPLICAOF NO ONE over the replication link does not deadlock the link: the
// command used to wait for the link's own applier, which was running it.
func TestReplicaofOnMasterLinkDoesNotWedge(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	snap := emptySnapshot(t)
	fm := fakeMaster(t, func(conn net.Conn, br *bufio.Reader) {
		msg := "+FULLRESYNC " + fakeReplID + " 0\r\n$" + strconv.Itoa(len(snap)) + "\r\n" + string(snap)
		msg += string(resp.AppendCommandStrings(nil, "REPLICAOF", "NO", "ONE"))
		_, _ = conn.Write([]byte(msg))
		_, _ = io.Copy(io.Discard, br)
	})
	replicaOf(t, c, fm.addr)
	// The master's REPLICAOF NO ONE must run on the replica (role master).
	deadline := time.Now().Add(5 * time.Second)
	for infoStr(t, c, "replication", "role") != "master" {
		if time.Now().After(deadline) {
			wedged(t, "the master's REPLICAOF NO ONE never promoted the replica")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := doWithin(t, 3*time.Second, c, "PING"); got != "+PONG" {
		t.Fatalf("PING: got %s", got)
	}
	// Whatever the replica did with it, later commands still work in bounded time.
	if got := doWithin(t, 5*time.Second, c, "REPLICAOF", "NO", "ONE"); got != "+OK" {
		t.Fatalf("REPLICAOF NO ONE: got %s, want +OK", got)
	}
}

// TestConcurrentReplicaofNoOnePromotesOnce checks that racing REPLICAOF NO
// ONE commands promote once: replid2 stays the former master's id instead of
// becoming the first promotion's id.
func TestConcurrentReplicaofNoOnePromotesOnce(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	// The applier sleeps in the master's DEBUG SLEEP, so every promotion
	// below waits on the old link together.
	replicaOf(t, c, startSwitchSource(t, switchStream(1000)))
	waitApplying(t, c)
	id := infoStr(t, c, "replication", "master_replid")
	const n = 8
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		cl := testutil.MustDial(t, addr)
		wg.Add(1)
		go func() {
			defer wg.Done()
			if got := cl.DoS("REPLICAOF", "NO", "ONE"); got != "+OK" {
				t.Errorf("REPLICAOF NO ONE: got %s, want +OK", got)
			}
		}()
	}
	wg.Wait()
	if got := infoStr(t, c, "replication", "master_replid2"); got != id {
		t.Fatalf("master_replid2 %s, want the former master's %s (promoted twice)", got, id)
	}
}

// TestReplicaofOnStaleLinkIsIgnored checks that a REPLICAOF NO ONE the old
// master sends while the user's REPLICAOF host port is waiting for that link
// does not act on the link that replaced it: the replica must follow the new
// master.
func TestReplicaofOnStaleLinkIsIgnored(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	snap := emptySnapshot(t)
	a := fakeMaster(t, func(conn net.Conn, br *bufio.Reader) {
		hdr := "+FULLRESYNC " + fakeReplID + " 0\r\n$" + strconv.Itoa(len(snap)) + "\r\n"
		_, _ = conn.Write(append([]byte(hdr), snap...))
		time.Sleep(200 * time.Millisecond)
		msg := resp.AppendCommandStrings(nil, "SET", "d", "1")
		_, _ = conn.Write(msg)
		time.Sleep(100 * time.Millisecond)
		msg = resp.AppendCommandStrings(nil, "DEBUG", "SLEEP", "1")
		msg = resp.AppendCommandStrings(msg, "REPLICAOF", "NO", "ONE")
		_, _ = conn.Write(msg)
		_, _ = io.Copy(io.Discard, br)
	})
	b := fakeMaster(t, func(conn net.Conn, br *bufio.Reader) {
		hdr := "+FULLRESYNC " + fakeReplID + " 0\r\n$" + strconv.Itoa(len(snap)) + "\r\n"
		_, _ = conn.Write(append([]byte(hdr), snap...))
		_, _ = io.Copy(io.Discard, br)
	})
	replicaOf(t, c, a.addr)
	waitApplying(t, c) // the applier is in DEBUG SLEEP, REPLICAOF NO ONE behind it
	bHost, bPort, _ := net.SplitHostPort(b.addr)
	if got := doWithin(t, 10*time.Second, c, "REPLICAOF", bHost, bPort); got != "+OK" {
		t.Fatalf("REPLICAOF B: got %s", got)
	}
	deadline := time.Now().Add(10 * time.Second)
	for infoStr(t, c, "replication", "master_link_status") != "up" {
		if time.Now().After(deadline) {
			t.Fatalf("role %s, link status %s: the replica does not follow B",
				infoStr(t, c, "replication", "role"), infoStr(t, c, "replication", "master_link_status"))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestReplicaofOnMasterLinkStopsBatch checks that commands the master sends
// after a REPLICAOF NO ONE in the same batch are not applied, as in Redis,
// where that link is dropped.
func TestReplicaofOnMasterLinkStopsBatch(t *testing.T) {
	for _, workers := range []int{1, 4} {
		t.Run("workers="+strconv.Itoa(workers), func(t *testing.T) {
			_, addr := testutil.StartServer(t, nil)
			c := testutil.MustDial(t, addr)
			setApplyWorkers(t, c, workers)
			snap := emptySnapshot(t)
			fm := fakeMaster(t, func(conn net.Conn, br *bufio.Reader) {
				hdr := "+FULLRESYNC " + fakeReplID + " 0\r\n$" + strconv.Itoa(len(snap)) + "\r\n"
				_, _ = conn.Write(append([]byte(hdr), snap...))
				time.Sleep(200 * time.Millisecond)
				msg := resp.AppendCommandStrings(nil, "SET", "before", "1")
				msg = resp.AppendCommandStrings(msg, "REPLICAOF", "NO", "ONE")
				msg = resp.AppendCommandStrings(msg, "SET", "after", "1")
				_, _ = conn.Write(msg)
				_, _ = io.Copy(io.Discard, br)
			})
			replicaOf(t, c, fm.addr)
			deadline := time.Now().Add(5 * time.Second)
			for infoStr(t, c, "replication", "role") != "master" {
				if time.Now().After(deadline) {
					wedged(t, "the master's REPLICAOF NO ONE never promoted the replica")
				}
				time.Sleep(10 * time.Millisecond)
			}
			time.Sleep(200 * time.Millisecond) // anything still applying lands
			if got := c.DoS("GET", "before"); got != `"1"` {
				t.Errorf("GET before: %s, want \"1\"", got)
			}
			if got := c.DoS("GET", "after"); got != "(nil)" && got != "$-1" {
				t.Errorf("GET after: %s, want nil (applied after the master's REPLICAOF)", got)
			}
		})
	}
}

// TestReplicaofMultiNoOneDuringSwitch checks that a MULTI/EXEC with REPLICAOF
// NO ONE that runs while another client's REPLICAOF host port waits for the
// old link leaves the node a master, whichever finishes first: the switch
// used to set replica mode after the wait, outside r.mu, and undo the
// promotion.
func TestReplicaofMultiNoOneDuringSwitch(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	x := testutil.MustDial(t, addr)
	y := testutil.MustDial(t, addr)
	replicaOf(t, x, startSwitchSource(t, switchStream(10)))
	waitApplying(t, x) // the applier sleeps in DEBUG SLEEP 1
	snap := emptySnapshot(t)
	b := fakeMaster(t, func(conn net.Conn, br *bufio.Reader) {
		hdr := "+FULLRESYNC " + fakeReplID + " 0\r\n$" + strconv.Itoa(len(snap)) + "\r\n"
		_, _ = conn.Write(append([]byte(hdr), snap...))
		_, _ = io.Copy(io.Discard, br)
	})
	done := make(chan struct{})
	go func() {
		defer close(done)
		replicaOf(t, x, b.addr) // waits for the sleeping applier
	}()
	time.Sleep(100 * time.Millisecond)
	if got := doWithin(t, 5*time.Second, y, "MULTI"); got != "+OK" {
		t.Fatalf("MULTI: %s", got)
	}
	doWithin(t, 5*time.Second, y, "REPLICAOF", "NO", "ONE")
	doWithin(t, 5*time.Second, y, "EXEC")
	<-done
	time.Sleep(200 * time.Millisecond)
	if got := infoStr(t, y, "replication", "role"); got != "master" {
		t.Fatalf("role %s, want master (the switch undid the promotion)", got)
	}
}
