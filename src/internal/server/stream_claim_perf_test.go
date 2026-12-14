// Cost tests for XREADGROUP CLAIM on a large pending list: a call must cost
// O(claimed + log PEL), not O(PEL), because it runs under the shard lock.
package server_test

import (
	"strconv"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// claimPELSize is the pending list size the cost test builds.
const claimPELSize = 200_000

// bigPELClient returns a client of a server whose stream "s" has
// claimPELSize entries all pending for consumer c1 of group g.
func bigPELClient(tb testing.TB) *testutil.Client {
	tb.Helper()
	_, addr := testutil.StartServer(tb, nil)
	c := testutil.MustDial(tb, addr)
	const batch = 5000
	for i := 1; i <= claimPELSize; i += batch {
		for j := i; j < i+batch; j++ {
			if err := c.Send("XADD", "s", strconv.Itoa(j)+"-0", "f", "v"); err != nil {
				tb.Fatal(err)
			}
		}
		for j := i; j < i+batch; j++ {
			if _, err := c.Read(); err != nil {
				tb.Fatal(err)
			}
		}
	}
	if got := c.DoS("XGROUP", "CREATE", "s", "g", "0"); got != "+OK" {
		tb.Fatal(got)
	}
	if v, err := c.Do("XREADGROUP", "GROUP", "g", "c1", "STREAMS", "s", ">"); err != nil || len(v.Elems) != 1 {
		tb.Fatalf("fill PEL: %v", err)
	}
	return c
}

// TestXReadGroupClaimCostIsBounded checks CLAIM calls on a 200k pending list
// stay cheap whether nothing or a single entry is claimable.
func TestXReadGroupClaimCostIsBounded(t *testing.T) {
	c := bigPELClient(t)
	start := time.Now()
	for i := 0; i < 500; i++ {
		if got := c.DoS("XREADGROUP", "GROUP", "g", "c2", "CLAIM", "3600000", "STREAMS", "s", ">"); got != "(nil-array)" {
			t.Fatalf("nothing claimable: %s", got)
		}
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("500 CLAIM calls with nothing claimable took %v", d)
	}
	start = time.Now()
	for i := 0; i < 100; i++ {
		v, err := c.Do("XREADGROUP", "GROUP", "g", "c2", "COUNT", "1", "CLAIM", "0", "STREAMS", "s", ">")
		if err != nil || len(v.Elems) != 1 || len(v.Elems[0].Elems[1].Elems) != 1 {
			t.Fatalf("claim one: %v %v", v, err)
		}
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("100 CLAIM COUNT 1 calls took %v", d)
	}
}

// BenchmarkXReadGroupClaim measures one CLAIM call on a 200k pending list.
func BenchmarkXReadGroupClaim(b *testing.B) {
	c := bigPELClient(b)
	b.Run("nothing-claimable", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			if _, err := c.Do("XREADGROUP", "GROUP", "g", "c2", "CLAIM", "3600000", "STREAMS", "s", ">"); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("claim-one", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			if _, err := c.Do("XREADGROUP", "GROUP", "g", "c2", "COUNT", "1", "CLAIM", "0", "STREAMS", "s", ">"); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("plain-read", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			if _, err := c.Do("XREADGROUP", "GROUP", "g", "c2", "COUNT", "1", "STREAMS", "s", ">"); err != nil {
				b.Fatal(err)
			}
		}
	})
}
