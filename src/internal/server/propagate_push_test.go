// Tests for the lock-free append onto the replication/AOF stream: writes
// push their encoded unit onto a stack without taking the propagator mutex,
// and whoever holds the mutex drains the stack in push order. They check
// that a stalled lock holder no longer stalls writers, that nothing pushed is
// stranded, that database context survives interleaved pushes, that a
// switch between appendfsync policies keeps every acknowledged write, that
// snapshot cuts see every pushed unit, and that a reply never precedes its
// own unit's AOF bytes.

package server_test

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/resp"
	"github.com/rabbicse/distcache/src/internal/server"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// pushMaster starts a master (AOF on with fsync when fsync is not empty) and
// one replica attached to it with its link up. It returns the master, its
// address, its AOF path and a client on the replica.
func pushMaster(t *testing.T, fsync string) (*server.Server, string, string, *testutil.Client) {
	t.Helper()
	dir := t.TempDir()
	s, addr := testutil.StartServer(t, func(c *config.Config) {
		c.Dir = dir
		if fsync != "" {
			c.AppendOnly.Store(true)
			c.AppendFsync = fsync
		}
	})
	_, rAddr := testutil.StartServer(t, nil)
	r := testutil.MustDial(t, rAddr)
	replicaOf(t, r, addr)
	waitInfoField(t, r, "replication", "master_link_status:up")
	return s, addr, filepath.Join(dir, s.Config().AppendFilename), r
}

// sendAsync sends args on c and delivers the rendered reply on the returned
// channel.
func sendAsync(c *testutil.Client, args ...string) <-chan string {
	ch := make(chan string, 1)
	go func() { ch <- c.DoS(args...) }()
	return ch
}

// waitGet polls GET key on c until it renders as want or d elapses, and
// reports whether it did.
func waitGet(c *testutil.Client, key, want string, d time.Duration) bool {
	deadline := time.Now().Add(d)
	for {
		if c.DoS("GET", key) == want {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(time.Millisecond)
	}
}

// TestPushAppend_NoMuOnWritePath holds the propagator mutex from the test
// and checks that writes still complete. With the AOF off a SET is
// acknowledged within 1 s. With everysec the SET's shard lock is released
// within 1 s, so another client reads the new value, while the SET's own
// reply may wait for the drain (a reply never precedes its AOF bytes). After
// release the write reaches the replica, and the AOF where there is one.
func TestPushAppend_NoMuOnWritePath(t *testing.T) {
	t.Run("aof_off", func(t *testing.T) {
		s, addr, _, r := pushMaster(t, "")
		c := testutil.MustDial(t, addr)
		unlockRaw, unlockDrain := s.LockPropagator()
		reply := sendAsync(c, "SET", "nomu:a", "v1")
		select {
		case got := <-reply:
			if got != "+OK" {
				t.Errorf("SET while mu is held: got %s, want +OK", got)
			}
			unlockDrain()
		case <-time.After(time.Second):
			unlockRaw()
			<-reply
			t.Fatal("SET with the AOF off did not reply within 1s while the propagator mutex was held")
		}
		if !waitGet(r, "nomu:a", `"v1"`, 5*time.Second) {
			t.Fatal("SET never reached the replica")
		}
	})
	t.Run("everysec", func(t *testing.T) {
		s, addr, aof, r := pushMaster(t, "everysec")
		c := testutil.MustDial(t, addr)
		reader := testutil.MustDial(t, addr)
		if got := c.DoS("SET", "nomu:b", "v0"); got != "+OK" {
			t.Fatalf("SET: got %s", got)
		}
		unlockRaw, unlockDrain := s.LockPropagator()
		reply := sendAsync(c, "SET", "nomu:b", "v1")
		seen := make(chan bool, 1)
		go func() { seen <- waitGet(reader, "nomu:b", `"v1"`, time.Second) }()
		select {
		case ok := <-seen:
			if !ok {
				unlockRaw()
				<-reply
				t.Fatal("another client did not read the new value within 1s")
			}
		case <-time.After(1100 * time.Millisecond):
			// The GET itself is stuck behind the SET's shard lock.
			unlockRaw()
			<-reply
			<-seen
			t.Fatal("another client's GET did not return within 1s: the SET kept its shard lock while the propagator mutex was held")
		}
		unlockDrain()
		if got := <-reply; got != "+OK" {
			t.Fatalf("SET: got %s, want +OK", got)
		}
		requireInAOF(t, aof, "v1")
		if !waitGet(r, "nomu:b", `"v1"`, 5*time.Second) {
			t.Fatal("SET never reached the replica")
		}
	})
}

// TestPushAppend_NoStrandedUnit pushes one SET while the propagator mutex is
// held, releases it through propagator.unlock and checks that the replica
// gets the write within 100 ms with no other write to carry it.
func TestPushAppend_NoStrandedUnit(t *testing.T) {
	s, addr, _, r := pushMaster(t, "")
	c := testutil.MustDial(t, addr)
	unlockRaw, unlockDrain := s.LockPropagator()
	reply := sendAsync(c, "SET", "stranded", "v")
	select {
	case got := <-reply:
		if got != "+OK" {
			t.Fatalf("SET: got %s, want +OK", got)
		}
	case <-time.After(time.Second):
		unlockRaw()
		<-reply
		t.Fatal("SET did not reply within 1s while the propagator mutex was held")
	}
	unlockDrain()
	if !waitGet(r, "stranded", `"v"`, 100*time.Millisecond) {
		t.Fatal("the pushed SET did not reach the replica within 100ms of the unlock")
	}
}

// TestPushAppend_InterleavedDatabases runs 16 clients, half writing to db 0
// and half to db 3, some through MULTI/EXEC blocks that switch databases,
// then checks that the replica's databases equal the master's and that every
// command in the recorded stream runs in the database its key names.
func TestPushAppend_InterleavedDatabases(t *testing.T) {
	_, addr, _, r := pushMaster(t, "everysec")
	rec := recordStream(t, addr)
	m := testutil.MustDial(t, addr)
	const clients, per = 16, 300
	var wg sync.WaitGroup
	for w := range clients {
		c := testutil.MustDial(t, addr)
		db := strconv.Itoa(w % 2 * 3)
		wg.Add(1)
		go func() {
			defer wg.Done()
			if got := c.DoS("SELECT", db); got != "+OK" {
				t.Errorf("SELECT %s: %s", db, got)
				return
			}
			for i := range per {
				k := strconv.Itoa(w) + ":" + strconv.Itoa(i)
				if i%10 == 0 {
					other := "0"
					if db == "0" {
						other = "3"
					}
					for _, cmd := range [][]string{{"MULTI"}, {"SET", "d" + db + ":tx:" + k, "v"},
						{"SELECT", other}, {"SET", "d" + other + ":tx:" + k, "v"}, {"SELECT", db}, {"EXEC"}} {
						if _, err := c.Do(cmd...); err != nil {
							t.Errorf("client %d: %v", w, err)
							return
						}
					}
					continue
				}
				if got := c.DoS("SET", "d"+db+":"+k, "v"); got != "+OK" {
					t.Errorf("client %d SET: %s", w, got)
					return
				}
			}
		}()
	}
	wg.Wait()
	if got := m.DoS("WAIT", "1", "5000"); got != ":2" && got != ":1" {
		t.Fatalf("WAIT: %s", got)
	}
	end, err := strconv.ParseInt(infoStr(t, m, "replication", "master_repl_offset"), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	for _, db := range []string{"0", "3"} {
		m.DoS("SELECT", db)
		r.DoS("SELECT", db)
		want := m.DoS("DBSIZE")
		deadline := time.Now().Add(5 * time.Second)
		for r.DoS("DBSIZE") != want && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if got := r.DoS("DBSIZE"); got != want {
			t.Fatalf("db %s: replica DBSIZE %s, master %s", db, got, want)
		}
		if got, want := r.DoS("DEBUG", "DIGEST"), m.DoS("DEBUG", "DIGEST"); got != want {
			t.Fatalf("db %s: replica digest %s, master %s", db, got, want)
		}
	}
	cur := -1
	sets := 0
	for _, f := range splitFrames(t, rec.ReadTo(t, end)) {
		args, err := resp.NewReader(bytes.NewReader(f), 1<<16).ReadCommand()
		if err != nil {
			t.Fatal(err)
		}
		switch strings.ToUpper(string(args[0])) {
		case "SELECT":
			cur, _ = strconv.Atoi(string(args[1]))
		case "SET":
			sets++
			key := string(args[1])
			if want := "d" + strconv.Itoa(cur) + ":"; !strings.HasPrefix(key, want) {
				t.Fatalf("SET %s ran in db %d", key, cur)
			}
		}
	}
	if want := clients * (per - per/10 + 2*per/10); sets != want {
		t.Fatalf("stream holds %d SETs, want %d", sets, want)
	}
}

// copyAOF copies the AOF at src into a fresh directory, as kill -9 would
// leave it (the page cache), and returns the directory.
func copyAOF(t *testing.T, src string) string {
	t.Helper()
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, filepath.Base(src)), data, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// TestPushAppend_FsyncModeSwitchUnderLoad has 50 clients INCR their own
// counters for 2 s while appendfsync flips between always and everysec every
// 50 ms. The AOF as it stands once the last reply arrived, loaded into a
// fresh server, must hold every counter at exactly the number of replies its
// client received.
func TestPushAppend_FsyncModeSwitchUnderLoad(t *testing.T) {
	dir := t.TempDir()
	s, addr := testutil.StartServer(t, func(c *config.Config) {
		c.Dir = dir
		c.AppendOnly.Store(true)
		c.AppendFsync = "everysec"
	})
	aof := filepath.Join(dir, s.Config().AppendFilename)
	const clients = 50
	acked := make([]int, clients)
	stop := time.Now().Add(2 * time.Second)
	var wg sync.WaitGroup
	for w := range clients {
		c := testutil.MustDial(t, addr)
		wg.Add(1)
		go func() {
			defer wg.Done()
			key := "ctr:" + strconv.Itoa(w)
			for time.Now().Before(stop) {
				v, err := c.Do("INCR", key)
				if err != nil {
					t.Errorf("client %d: %v", w, err)
					return
				}
				if v.Type != ':' {
					t.Errorf("client %d: INCR replied %v", w, v)
					return
				}
				acked[w]++
			}
		}()
	}
	admin := testutil.MustDial(t, addr)
	var flips atomic.Int64
	toggleDone := make(chan struct{})
	go func() {
		defer close(toggleDone)
		modes := []string{"always", "everysec"}
		for i := 0; time.Now().Before(stop); i++ {
			if got := admin.DoS("CONFIG", "SET", "appendfsync", modes[i%2]); got != "+OK" {
				t.Errorf("CONFIG SET appendfsync: %s", got)
				return
			}
			flips.Add(1)
			time.Sleep(50 * time.Millisecond)
		}
	}()
	wg.Wait()
	<-toggleDone
	snap := copyAOF(t, aof)
	_, addr2 := testutil.StartServer(t, func(c *config.Config) {
		c.Dir = snap
		c.AppendOnly.Store(true)
	})
	c := testutil.MustDial(t, addr2)
	for w := range clients {
		want := `"` + strconv.Itoa(acked[w]) + `"`
		if acked[w] == 0 {
			want = "(nil)"
		}
		if got := c.DoS("GET", "ctr:"+strconv.Itoa(w)); got != want {
			t.Errorf("counter %d after reload: got %s, want %s (acknowledged INCRs)", w, got, want)
		}
	}
	t.Logf("%d appendfsync flips", flips.Load())
}

// TestPushAppend_SnapshotCutSeesPushed attaches a replica (full sync) and
// runs BGREWRITEAOF while 16 clients write; once they stop, the replica and
// the reloaded AOF must both equal the master.
func TestPushAppend_SnapshotCutSeesPushed(t *testing.T) {
	dir := t.TempDir()
	s, addr := testutil.StartServer(t, func(c *config.Config) {
		c.Dir = dir
		c.AppendOnly.Store(true)
		c.AppendFsync = "everysec"
	})
	aof := filepath.Join(dir, s.Config().AppendFilename)
	m := testutil.MustDial(t, addr)
	_, rAddr := testutil.StartServer(t, nil)
	r := testutil.MustDial(t, rAddr)
	const clients = 16
	var stop atomic.Bool
	var wg sync.WaitGroup
	for w := range clients {
		c := testutil.MustDial(t, addr)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; !stop.Load(); i++ {
				k := strconv.Itoa(w) + ":" + strconv.Itoa(i%200)
				var err error
				if i%2 == 0 {
					_, err = c.Do("INCR", "n:"+k)
				} else {
					_, err = c.Do("RPUSH", "l:"+strconv.Itoa(w), strconv.Itoa(i))
				}
				if err != nil {
					t.Errorf("client %d: %v", w, err)
					return
				}
			}
		}()
	}
	time.Sleep(100 * time.Millisecond)
	replicaOf(t, r, addr)
	if got := m.DoS("BGREWRITEAOF"); strings.HasPrefix(got, "-") {
		t.Fatalf("BGREWRITEAOF: %s", got)
	}
	waitInfoField(t, r, "replication", "master_link_status:up")
	waitInfoField(t, m, "persistence", "aof_rewrite_in_progress:0")
	time.Sleep(100 * time.Millisecond)
	stop.Store(true)
	wg.Wait()
	if got := m.DoS("WAIT", "1", "5000"); got != ":1" {
		t.Fatalf("WAIT 1 5000: %s", got)
	}
	want := m.DoS("DEBUG", "DIGEST")
	if got := r.DoS("DEBUG", "DIGEST"); got != want {
		t.Fatalf("replica digest %s, master %s", got, want)
	}
	snap := copyAOF(t, aof)
	_, addr2 := testutil.StartServer(t, func(c *config.Config) {
		c.Dir = snap
		c.AppendOnly.Store(true)
	})
	if got := testutil.MustDial(t, addr2).DoS("DEBUG", "DIGEST"); got != want {
		t.Fatalf("reloaded AOF digest %s, master %s", got, want)
	}
}

// TestPushAppend_AckGateCoversOwnUnit pauses the background AOF writer and
// holds the propagator mutex for 50 ms while a client sends a SET: the reply
// must not arrive before the AOF file holds the SET, so the reply path drains
// the client's own pushed unit and writes it before acknowledging.
func TestPushAppend_AckGateCoversOwnUnit(t *testing.T) {
	dir := t.TempDir()
	s, addr := testutil.StartServer(t, func(c *config.Config) {
		c.Dir = dir
		c.AppendOnly.Store(true)
		c.AppendFsync = "everysec"
	})
	aof := filepath.Join(dir, s.Config().AppendFilename)
	s.PauseAOFWriter(true)
	c := testutil.MustDial(t, addr)
	for i := range 20 {
		key := fmt.Sprintf("own:%d", i)
		unlockRaw, _ := s.LockPropagator()
		released := make(chan struct{})
		go func() {
			defer close(released)
			time.Sleep(50 * time.Millisecond)
			unlockRaw()
		}()
		if got := c.DoS("SET", key, "v"); got != "+OK" {
			t.Fatalf("SET %s: %s", key, got)
		}
		requireInAOF(t, aof, key)
		<-released
	}
}
