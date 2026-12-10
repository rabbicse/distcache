// Tests of the limit on what one command may allocate for a filter: 4 GiB,
// and for commands from clients what maxmemory leaves.
package server_test

import (
	"encoding/binary"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/ds/bloom"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

const (
	filterNoRoom = "-ERR Insufficient memory to create filter" // CF and BF
	cfBadHeader  = "-Couldn't create filter!"
	bfBadHeader  = "-ERR received bad data"
	bfNotAdded   = "-ERR problem inserting into filter"
	oomReply     = "-OOM command not allowed when used memory > 'maxmemory'."
	guardCap     = "16mb"
)

// cfSizedHeader is a SCANDUMP header for an empty filter of one sub-filter
// with the given number of two-slot buckets.
func cfSizedHeader(buckets uint64) string {
	h := []byte(cfHeader(1, 0, 2))
	binary.LittleEndian.PutUint64(h[8:], buckets)
	return string(h)
}

// bfSizedHeader is the SCANDUMP header of a Bloom filter of about 60 MiB.
func bfSizedHeader(t *testing.T) string {
	t.Helper()
	f, err := bloom.New(50_000_000, 0.01, bloom.OptNoRound|bloom.OptForce64, 2)
	if err != nil {
		t.Fatal(err)
	}
	return string(f.AppendHeader(nil))
}

// numbered returns cmd followed by the items "0".."n-1".
func numbered(n int, cmd ...string) []string {
	for i := range n {
		cmd = append(cmd, strconv.Itoa(i))
	}
	return cmd
}

func TestAllocGuard_FourGiB(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	testutil.RunScript(t, testutil.MustDial(t, addr), []testutil.Step{
		// 8 GiB from a 38-byte header.
		testutil.S(cfBadHeader, "CF.LOADCHUNK", "cf", "1", cfSizedHeader(1<<32)),
		// 2^30 items at an error rate of 1e-10 take more than 6 GiB.
		testutil.S(filterNoRoom, "BF.RESERVE", "bf", "0.0000000001", "1073741824"),
		testutil.S(filterNoRoom, "BF.INSERT", "bf", "ERROR", "0.0000000001", "CAPACITY", "1073741824", "ITEMS", "a"),
		testutil.S(":0", "DBSIZE"),
	})
}

// TestAllocGuard_FourGiBGrowth overflows a 256 KiB filter whose next
// sub-filter would be 8 GiB.
func TestAllocGuard_FourGiBGrowth(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	c.DoS("CF.RESERVE", "cf", "262144", "EXPANSION", "32768")
	if got := c.DoS(numbered(300_000, "CF.INSERT", "cf", "ITEMS")...); !strings.Contains(got, ":-1") {
		t.Fatal("no item was refused")
	}
	if got := c.DoS("CF.DEBUG", "cf"); !strings.Contains(got, "filters:1 ") {
		t.Fatalf("CF.DEBUG: %s", got)
	}
}

func TestAllocGuard_MaxMemory(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	testutil.RunScript(t, testutil.MustDial(t, addr), []testutil.Step{
		testutil.S("+OK", "CONFIG", "SET", "maxmemory", guardCap),
		testutil.S(filterNoRoom, "CF.RESERVE", "cf", "50000000"),
		testutil.S(filterNoRoom, "CF.INSERT", "cf", "CAPACITY", "50000000", "ITEMS", "a"),
		testutil.S(cfBadHeader, "CF.LOADCHUNK", "cf", "1", cfSizedHeader(1<<25)),
		testutil.S(filterNoRoom, "BF.RESERVE", "bf", "0.01", "50000000"),
		testutil.S(filterNoRoom, "BF.INSERT", "bf", "CAPACITY", "50000000", "ITEMS", "a"),
		testutil.S(bfBadHeader, "BF.LOADCHUNK", "bf", "1", bfSizedHeader(t)),
		testutil.S(":0", "DBSIZE"),
		// What fits is still created.
		testutil.S("+OK", "CF.RESERVE", "cf", "1000"),
		testutil.S("+OK", "BF.RESERVE", "bf", "0.01", "1000"),
	})
}

// TestAllocGuard_Growth checks the replies when maxmemory refuses a filter a
// new sub-filter, and that a replica, which is not limited, ends up with the
// same filters: only what the master applied reaches it.
func TestAllocGuard_Growth(t *testing.T) {
	_, maddr := testutil.StartServer(t, nil)
	m := testutil.MustDial(t, maddr)
	_, raddr := testutil.StartServer(t, nil)
	r := testutil.MustDial(t, raddr)
	host, port, _ := net.SplitHostPort(maddr)
	r.DoS("REPLICAOF", host, port)
	waitLink(t, r)
	testutil.RunScript(t, m, []testutil.Step{
		testutil.S("+OK", "CONFIG", "SET", "maxmemory", guardCap),
		// The second sub-filter of each would be over 30 MiB.
		testutil.S("+OK", "CF.RESERVE", "cf", "1024", "EXPANSION", "32768"),
		testutil.S("+OK", "BF.RESERVE", "bf", "0.01", "1000", "EXPANSION", "32768"),
	})
	if got := m.DoS(numbered(1500, "CF.INSERT", "cf", "ITEMS")...); !strings.Contains(got, ":-1") {
		t.Fatal("CF.INSERT: no item was refused")
	}
	if got := m.DoS(numbered(1500, "CF.INSERTNX", "cf", "ITEMS")...); !strings.Contains(got, ":-1") {
		t.Fatal("CF.INSERTNX: no item was refused")
	}
	refused := false
	for i := 2000; i < 2100; i++ {
		refused = m.DoS("CF.ADD", "cf", strconv.Itoa(i)) == "-ERR Insufficient memory" || refused
	}
	if !refused {
		t.Fatal("CF.ADD was never refused")
	}
	if got := m.DoS(numbered(1100, "BF.MADD", "bf")...); !strings.Contains(got, bfNotAdded) {
		t.Fatal("BF.MADD: no item was refused")
	}
	if got := m.DoS("BF.ADD", "bf", "one-more"); got != bfNotAdded {
		t.Fatalf("BF.ADD: %s", got)
	}
	m.DoS("SET", "done", "1")
	deadline := time.Now().Add(10 * time.Second)
	for r.DoS("GET", "done") != `"1"` {
		if time.Now().After(deadline) {
			t.Fatal("replica did not catch up")
		}
		time.Sleep(10 * time.Millisecond)
	}
	for _, k := range []string{"cf", "bf"} {
		if r.DoS("DUMP", k) != m.DoS("DUMP", k) {
			t.Errorf("%s differs on the replica", k)
		}
	}
}

func TestAllocGuard_Restore(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	c.DoS("CF.RESERVE", "cf", "50000000")
	v, err := c.Do("DUMP", "cf")
	if err != nil || v.Null {
		t.Fatalf("DUMP: %v", err)
	}
	c.DoS("DEL", "cf")
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S("+OK", "CONFIG", "SET", "maxmemory", guardCap),
		testutil.S(oomReply, "RESTORE", "cf", "0", string(v.Str)),
		testutil.S("+OK", "CONFIG", "SET", "maxmemory", "0"),
		testutil.S("+OK", "RESTORE", "cf", "0", string(v.Str)),
	})
}

// waitLink waits for the replica's link to its master to be up, so that
// later writes arrive as commands rather than in the full sync.
func waitLink(t *testing.T, r *testutil.Client) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(r.DoS("INFO", "replication"), "master_link_status:up") {
		if time.Now().After(deadline) {
			t.Fatal("replica link did not come up")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestAllocGuard_MasterAndAOFExempt checks that maxmemory refuses nothing
// that comes over the master link or from the AOF being loaded.
func TestAllocGuard_MasterAndAOFExempt(t *testing.T) {
	_, maddr := testutil.StartServer(t, nil)
	m := testutil.MustDial(t, maddr)
	dir := t.TempDir()
	limited := func(c *config.Config) {
		c.Dir = dir
		c.AppendOnly.Store(true)
		c.AppendFsync = "always"
		c.MaxMemory.Store(16 << 20)
	}
	rs, raddr := testutil.StartServer(t, limited)
	r := testutil.MustDial(t, raddr)
	host, port, _ := net.SplitHostPort(maddr)
	r.DoS("REPLICAOF", host, port)
	waitLink(t, r)
	m.DoS("CF.RESERVE", "cf", "50000000")
	m.DoS("BF.RESERVE", "bf", "0.01", "50000000")
	waitDBSize(t, r, 2)
	if err := rs.Shutdown(false); err != nil {
		t.Fatal(err)
	}
	_, raddr = testutil.StartServer(t, limited)
	waitDBSize(t, testutil.MustDial(t, raddr), 2)
}
