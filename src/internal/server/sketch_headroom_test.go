// Tests that creating a sketch respects maxmemory.
package server_test

import (
	"net"
	"testing"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// The errors for a sketch that does not fit.
const (
	cmsNoMemory  = "-CMS: Insufficient memory to create the key"
	topKNoMemory = "-ERR Insufficient memory to create topk data structure"
)

// TestSketches_CreateWithinMaxmemory checks a sketch larger than what is left
// under maxmemory is refused, and that no such limit applies without
// maxmemory.
func TestSketches_CreateWithinMaxmemory(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	testutil.RunScript(t, testutil.MustDial(t, addr), []testutil.Step{
		testutil.S("+OK", "CONFIG", "SET", "maxmemory", "10mb"),
		// 40 MB of counters, 28 MB of heap, 16 MB of buckets.
		testutil.S(cmsNoMemory, "CMS.INITBYDIM", "big", "10000000", "1"),
		testutil.S(cmsNoMemory, "CMS.INITBYPROB", "big", "0.0000001", "0.5"),
		testutil.S(topKNoMemory, "TOPK.RESERVE", "big", "1000000"),
		testutil.S(topKNoMemory, "TOPK.RESERVE", "big", "1", "2000000", "1", "0.9"),
		testutil.S(":0", "EXISTS", "big"),
		// 6 MB fits once; what it uses no longer counts as free.
		testutil.S("+OK", "CMS.INITBYDIM", "a", "1500000", "1"),
		testutil.S(cmsNoMemory, "CMS.INITBYDIM", "b", "1500000", "1"),
		testutil.S("+OK", "TOPK.RESERVE", "small", "10"),
		testutil.S("+OK", "CONFIG", "SET", "maxmemory", "0"),
		testutil.S("+OK", "CMS.INITBYDIM", "big", "10000000", "1"),
		testutil.S("+OK", "TOPK.RESERVE", "bigk", "1000000"),
	})
}

// TestSketches_MaxmemoryNotAppliedToReplay checks a replica and an AOF reload
// create the sketches their source made, whatever their own maxmemory.
func TestSketches_MaxmemoryNotAppliedToReplay(t *testing.T) {
	_, maddr := testutil.StartServer(t, nil)
	m := testutil.MustDial(t, maddr)
	dir := t.TempDir()
	rs, r := startAOFServer(t, dir)
	host, port, _ := net.SplitHostPort(maddr)
	testutil.RunScript(t, r, []testutil.Step{
		testutil.S("+OK", "CONFIG", "SET", "maxmemory", "1mb"),
		testutil.S("+OK", "REPLICAOF", host, port),
	})
	m.DoS("SET", "synced", "1")
	waitDBSize(t, r, 1)
	// Each is about 3 to 4 MB, more than the replica's maxmemory.
	m.DoS("CMS.INITBYDIM", "c", "1000000", "1")
	m.DoS("TOPK.RESERVE", "t", "100000")
	waitDBSize(t, r, 3)
	if err := rs.Shutdown(false); err != nil {
		t.Fatal(err)
	}
	_, addr := testutil.StartServer(t, func(c *config.Config) {
		c.Dir = dir
		c.AppendOnly.Store(true)
		c.MaxMemory.Store(1 << 20)
	})
	testutil.RunScript(t, testutil.MustDial(t, addr), []testutil.Step{
		testutil.S("+TopK-TYPE", "TYPE", "t"),
		testutil.S("+CMSk-TYPE", "TYPE", "c"),
	})
}
