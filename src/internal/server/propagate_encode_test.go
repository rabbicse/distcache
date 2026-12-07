// Tests for encoding propagated units outside p.mu into pooled buffers.

package server

import (
	"bytes"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"sync"
	"testing"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/resp"
)

// legacyEncode is the encoding loop propagate ran under p.mu before the
// encoder moved out of the lock; it is the byte-for-byte reference.
func legacyEncode(lastDB int, cmds []propagatedCommand, wrap bool) (out []byte, newLastDB int) {
	p := struct{ lastDB int }{lastDB}
	var buf []byte
	if len(cmds) > 1 {
		wrap = true
	}
	if wrap {
		// The SELECT must precede MULTI.
		if cmds[0].db != p.lastDB {
			buf = resp.AppendCommand(buf, []byte("SELECT"), []byte(strconv.Itoa(cmds[0].db)))
			p.lastDB = cmds[0].db
		}
		buf = resp.AppendCommand(buf, bMulti)
	}
	for _, c := range cmds {
		if c.db != p.lastDB {
			buf = resp.AppendCommand(buf, []byte("SELECT"), []byte(strconv.Itoa(c.db)))
			p.lastDB = c.db
		}
		buf = resp.AppendCommand(buf, c.args...)
	}
	if wrap {
		buf = resp.AppendCommand(buf, bExec)
	}
	return buf, p.lastDB
}

// newEncodeUnit encodes cmds the way propagate does for a stream whose last
// database is lastDB, returning the bytes and the new last database.
func newEncodeUnit(lastDB int, cmds []propagatedCommand, wrap bool) ([]byte, int) {
	wrap = wrap || len(cmds) > 1
	buf := encodeUnit(make([]byte, selectRoom, 512), cmds, wrap)
	from := selectRoom
	if cmds[0].db != lastDB {
		from = putSelect(buf, cmds[0].db)
	}
	return buf[from:], cmds[len(cmds)-1].db
}

// TestEncodeUnit_MatchesLegacyEncoder checks that encodeUnit plus putSelect
// produces the same bytes and final db as the old encoder under p.mu, for
// every previous db and for single, multi-db, wrapped and large-db units.
func TestEncodeUnit_MatchesLegacyEncoder(t *testing.T) {
	set := func(db int) propagatedCommand {
		return propagatedCommand{db: db, args: [][]byte{[]byte("SET"), []byte("k"), []byte("v")}}
	}
	units := map[string]struct {
		cmds []propagatedCommand
		wrap bool
	}{
		"one db0":      {[]propagatedCommand{set(0)}, false},
		"one db3":      {[]propagatedCommand{set(3)}, false},
		"forced wrap":  {[]propagatedCommand{set(3)}, true},
		"two 0,0":      {[]propagatedCommand{set(0), set(0)}, false},
		"three 3,0,3":  {[]propagatedCommand{set(3), set(0), set(3)}, false},
		"db15":         {[]propagatedCommand{set(15)}, false},
		"db16":         {[]propagatedCommand{set(16)}, false},
		"db9999":       {[]propagatedCommand{set(9999)}, false},
		"db MaxInt32":  {[]propagatedCommand{set(math.MaxInt32)}, false},
		"wrap db16,15": {[]propagatedCommand{set(16), set(15)}, true},
	}
	for name, u := range units {
		for _, last := range []int{-1, 0, 3} {
			t.Run(fmt.Sprintf("%s/last%d", name, last), func(t *testing.T) {
				want, wantDB := legacyEncode(last, u.cmds, u.wrap)
				got, gotDB := newEncodeUnit(last, u.cmds, u.wrap)
				if !bytes.Equal(got, want) {
					t.Fatalf("bytes differ\n got %q\nwant %q", got, want)
				}
				if gotDB != wantDB {
					t.Fatalf("lastDB = %d, want %d", gotDB, wantDB)
				}
			})
		}
	}
}

// TestPutSelect_LargeDB checks that putSelect fits the SELECT frame of any db
// number, up to 1<<62, into the reserved headroom.
func TestPutSelect_LargeDB(t *testing.T) {
	for _, db := range []int{0, 15, 16, 63, math.MaxInt32, 1 << 62} {
		buf := make([]byte, selectRoom)
		start := putSelect(buf, db)
		if start < 0 {
			t.Fatalf("db %d: start %d < 0", db, start)
		}
		want := resp.AppendCommand(nil, []byte("SELECT"), []byte(strconv.Itoa(db)))
		if !bytes.Equal(buf[start:selectRoom], want) {
			t.Fatalf("db %d: got %q want %q", db, buf[start:selectRoom], want)
		}
	}
}

// aofServer returns a server with its AOF open under a temp dir.
func aofServer(t *testing.T) *Server {
	t.Helper()
	cfg := config.Default()
	cfg.Dir = t.TempDir()
	cfg.AppendFsync = "everysec"
	s := New(cfg, nil)
	if err := s.propagator.openAOF(); err != nil {
		t.Fatal(err)
	}
	return s
}

// TestPropagate_PooledBuffersNotReused runs concurrent writers with pooled
// buffers poisoned on return and checks that the AOF holds every SET intact
// and no poison byte, so no buffer is reused while it is still being read.
func TestPropagate_PooledBuffersNotReused(t *testing.T) {
	poisonEncodeBufs.Store(true)
	t.Cleanup(func() { poisonEncodeBufs.Store(false) })
	s := aofServer(t)

	const workers, per = 8, 2000
	var wg sync.WaitGroup
	for g := 0; g < workers; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ss := s.NewSession()
			defer ss.Close()
			for i := 0; i < per; i++ {
				if _, err := ss.Exec("SET", fmt.Sprintf("k:%d:%d", g, i), fmt.Sprintf("v:%d:%d", g, i)); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	wg.Wait()
	s.propagator.closeAOF()

	raw, err := os.ReadFile(s.propagator.aofPath())
	if err != nil {
		t.Fatal(err)
	}
	if bytes.IndexByte(raw, 0xEE) >= 0 {
		t.Fatal("AOF contains a poison byte: a pooled buffer was reused while still read")
	}
	seen := map[string]string{}
	r := resp.NewReader(bytes.NewReader(raw), 4096)
	for {
		args, err := r.ReadCommand()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if string(args[0]) == "SET" {
			seen[string(args[1])] = string(args[2])
		}
	}
	if len(seen) != workers*per {
		t.Fatalf("got %d distinct SETs, want %d", len(seen), workers*per)
	}
	for g := 0; g < workers; g++ {
		for i := 0; i < per; i++ {
			k := fmt.Sprintf("k:%d:%d", g, i)
			if seen[k] != fmt.Sprintf("v:%d:%d", g, i) {
				t.Fatalf("%s = %q", k, seen[k])
			}
		}
	}
}

// TestPropagate_NoAllocsAfterWarmup checks that propagating a single-command
// unit to the AOF allocates nothing once the buffer pool is warm.
func TestPropagate_NoAllocsAfterWarmup(t *testing.T) {
	s := aofServer(t)
	t.Cleanup(s.propagator.closeAOF)
	cmds := []propagatedCommand{{db: 0, args: [][]byte{[]byte("SET"), []byte("k"), []byte("v")}}}
	p := s.propagator
	p.propagate(cmds, false)
	if n := testing.AllocsPerRun(1000, func() { p.propagate(cmds, false) }); n != 0 {
		t.Fatalf("propagate allocates %v per call, want 0", n)
	}
}
