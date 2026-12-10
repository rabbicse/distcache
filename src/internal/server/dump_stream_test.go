// Tests of the streamed DUMP reply and MIGRATE send of large module values.

package server_test

import (
	"net"
	"testing"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// reserveBigFilter creates a Bloom filter whose encoding is over 2 MiB, past
// the size from which DUMP and MIGRATE stream, with a few items.
func reserveBigFilter(t *testing.T, c *testutil.Client, key string) {
	t.Helper()
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S("+OK", "BF.RESERVE", key, "0.001", "2000000"),
		testutil.S(":1", "BF.ADD", key, "alice"),
		testutil.S(":1", "BF.ADD", key, "bob"),
	})
}

// dumpString returns the DUMP payload of key.
func dumpString(t *testing.T, c *testutil.Client, key string) string {
	t.Helper()
	v, err := c.Do("DUMP", key)
	if err != nil {
		t.Fatal(err)
	}
	return string(v.Str)
}

func TestDumpStreamsLargeModuleValue(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	reserveBigFilter(t, c, "big")
	p := dumpString(t, c, "big")
	if len(p) < 2<<20 {
		t.Fatalf("payload is only %d bytes", len(p))
	}
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S("+OK", "RESTORE", "copy", "0", p),
		testutil.S(":1", "BF.EXISTS", "copy", "alice"),
		testutil.S("+PONG", "PING"),
	})
	if dumpString(t, c, "copy") != p {
		t.Fatal("the copy dumps differently")
	}
	// Inside a transaction the reply is captured, not sent as it is made.
	c.DoS("MULTI")
	c.DoS("DUMP", "big")
	v, err := c.Do("EXEC")
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Elems) != 1 || string(v.Elems[0].Str) != p {
		t.Fatal("DUMP inside MULTI differs")
	}
}

func TestMigrateStreamsLargeModuleValue(t *testing.T) {
	_, srcAddr := testutil.StartServer(t, nil)
	_, dstAddr := testutil.StartServer(t, nil)
	src, dst := testutil.MustDial(t, srcAddr), testutil.MustDial(t, dstAddr)
	reserveBigFilter(t, src, "a")
	reserveBigFilter(t, src, "b")
	testutil.RunScript(t, src, []testutil.Step{testutil.S("+OK", "SET", "s", "plain")})
	want := dumpString(t, src, "a")
	host, port, err := net.SplitHostPort(dstAddr)
	if err != nil {
		t.Fatal(err)
	}
	// Streamed and buffered values share one pipeline.
	testutil.RunScript(t, src, []testutil.Step{
		testutil.S("+OK", "MIGRATE", host, port, "", "0", "5000", "KEYS", "a", "s", "b"),
		testutil.S(":0", "EXISTS", "a", "b", "s"),
	})
	testutil.RunScript(t, dst, []testutil.Step{
		testutil.S(":1", "BF.EXISTS", "a", "alice"),
		testutil.S(":1", "BF.EXISTS", "b", "bob"),
		testutil.S(`"plain"`, "GET", "s"),
	})
	if dumpString(t, dst, "a") != want {
		t.Fatal("the migrated filter differs")
	}
}
