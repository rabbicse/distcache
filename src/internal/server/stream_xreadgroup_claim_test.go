// Tests for the Redis 8.4 XREADGROUP CLAIM min-idle-time option: pending
// entries idle long enough are claimed for the reading consumer ahead of new
// entries and replied as four-element arrays (ID, fields, idle time, delivery
// count), blocked readers wake when an entry becomes claimable, and the
// claims replay from the AOF with the outcome they had.
package server_test

import (
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// TestXReadGroupClaim covers the reply shape, COUNT, history IDs and the
// option errors, on a fake clock so idle times are exact.
func TestXReadGroupClaim(t *testing.T) {
	fc := testutil.NewFakeClock(time.Unix(1_700_000_000, 0))
	_, addr := testutil.StartServerOpts(t, testutil.Options{Clock: fc.Now})
	c := testutil.MustDial(t, addr)
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S(`"1-0"`, "XADD", "q", "1-0", "f", "1"),
		testutil.S(`"2-0"`, "XADD", "q", "2-0", "f", "2"),
		testutil.S(`"3-0"`, "XADD", "q", "3-0", "f", "3"),
		testutil.S("+OK", "XGROUP", "CREATE", "q", "g", "0"),
		testutil.S(`*[*["q", *[*["1-0", *["f", "1"]], *["2-0", *["f", "2"]], *["3-0", *["f", "3"]]]]]`,
			"XREADGROUP", "GROUP", "g", "c1", "STREAMS", "q", ">"),
	})
	fc.Advance(5 * time.Second)
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S(`"4-0"`, "XADD", "q", "4-0", "f", "4"),
		// Claimed entries first (oldest delivery first), then the new one with
		// idle time and delivery count 0.
		testutil.S(`*[*["q", *[*["1-0", *["f", "1"], :5000, :1], *["2-0", *["f", "2"], :5000, :1], *["3-0", *["f", "3"], :5000, :1], *["4-0", *["f", "4"], :0, :0]]]]`,
			"XREADGROUP", "GROUP", "g", "c2", "CLAIM", "1000", "STREAMS", "q", ">"),
		testutil.S(`*[*["1-0", "c2", :0, :2], *["2-0", "c2", :0, :2], *["3-0", "c2", :0, :2], *["4-0", "c2", :0, :1]]`,
			"XPENDING", "q", "g", "-", "+", "10"),
	})
	fc.Advance(2 * time.Second)
	testutil.RunScript(t, c, []testutil.Step{
		// COUNT bounds claimed plus new entries together.
		testutil.S(`*[*["q", *[*["1-0", *["f", "1"], :2000, :2], *["2-0", *["f", "2"], :2000, :2]]]]`,
			"XREADGROUP", "GROUP", "g", "c3", "COUNT", "2", "CLAIM", "1000", "STREAMS", "q", ">"),
		// Only claimable entries and no new ones: claims alone are served.
		testutil.S(`*[*["q", *[*["3-0", *["f", "3"], :2000, :2], *["4-0", *["f", "4"], :2000, :1]]]]`,
			"XREADGROUP", "GROUP", "g", "c3", "CLAIM", "1000", "STREAMS", "q", ">"),
		// Nothing idle enough and nothing new.
		testutil.S("(nil-array)", "XREADGROUP", "GROUP", "g", "c3", "CLAIM", "1000", "STREAMS", "q", ">"),
		// A history ID ignores CLAIM: plain two-element entries.
		testutil.S(`*[*["q", *[*["1-0", *["f", "1"]], *["2-0", *["f", "2"]], *["3-0", *["f", "3"]], *["4-0", *["f", "4"]]]]]`,
			"XREADGROUP", "GROUP", "g", "c3", "CLAIM", "1000", "STREAMS", "q", "0"),
		// Option errors.
		testutil.S("-ERR The CLAIM option is only supported by XREADGROUP. You called XREAD instead.",
			"XREAD", "CLAIM", "10", "STREAMS", "q", "0"),
		testutil.S("-ERR min-idle-time must be a positive integer",
			"XREADGROUP", "GROUP", "g", "c3", "CLAIM", "-1", "STREAMS", "q", ">"),
		testutil.S("-ERR min-idle-time is not an integer or out of range",
			"XREADGROUP", "GROUP", "g", "c3", "CLAIM", "abc", "STREAMS", "q", ">"),
	})
}

// TestXReadGroupClaimBlocksUntilClaimable checks a blocked XREADGROUP with
// CLAIM wakes when a pending entry becomes idle enough, without any write.
func TestXReadGroupClaimBlocksUntilClaimable(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S(`"1-0"`, "XADD", "q", "1-0", "f", "1"),
		testutil.S("+OK", "XGROUP", "CREATE", "q", "g", "0"),
		testutil.S(`*[*["q", *[*["1-0", *["f", "1"]]]]]`, "XREADGROUP", "GROUP", "g", "c1", "STREAMS", "q", ">"),
	})
	r := testutil.MustDial(t, addr)
	start := time.Now()
	v, err := r.Do("XREADGROUP", "GROUP", "g", "c2", "BLOCK", "5000", "CLAIM", "300", "STREAMS", "q", ">")
	if err != nil {
		t.Fatal(err)
	}
	took := time.Since(start)
	if took < 250*time.Millisecond || took > 3*time.Second {
		t.Fatalf("woke after %v, want about 300ms", took)
	}
	// RESP2: [[key, [[id, fields, idle, count]]]].
	ent := v.Elems[0].Elems[1].Elems[0]
	if len(ent.Elems) != 4 || string(ent.Elems[0].Str) != "1-0" || ent.Elems[2].Int < 300 || ent.Elems[3].Int != 1 {
		t.Fatalf("reply %s", testutil.Render(v, false))
	}
	// Without CLAIM-eligible entries the block still times out.
	if got := r.DoS("XREADGROUP", "GROUP", "g", "c2", "BLOCK", "100", "CLAIM", "60000", "STREAMS", "q", ">"); got != "(nil-array)" {
		t.Fatalf("timeout reply %s", got)
	}
}

// TestXReadGroupClaimReplaysFromAOF checks the claims XREADGROUP made are
// propagated as absolute XCLAIMs and rebuild the same pending list.
func TestXReadGroupClaimReplaysFromAOF(t *testing.T) {
	dir := t.TempDir()
	fc := testutil.NewFakeClock(time.Unix(1_700_000_000, 0))
	opts := testutil.Options{Clock: fc.Now, Mutate: func(c *config.Config) {
		c.Dir = dir
		c.AppendOnly.Store(true)
		c.AppendFsync = "always"
	}}
	s, addr := testutil.StartServerOpts(t, opts)
	c := testutil.MustDial(t, addr)
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S(`"1-0"`, "XADD", "q", "1-0", "f", "1"),
		testutil.S(`"2-0"`, "XADD", "q", "2-0", "f", "2"),
		testutil.S("+OK", "XGROUP", "CREATE", "q", "g", "0"),
		testutil.S(`*[*["q", *[*["1-0", *["f", "1"]], *["2-0", *["f", "2"]]]]]`, "XREADGROUP", "GROUP", "g", "c1", "STREAMS", "q", ">"),
	})
	fc.Advance(3 * time.Second)
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S(`*[*["q", *[*["1-0", *["f", "1"], :3000, :1], *["2-0", *["f", "2"], :3000, :1]]]]`,
			"XREADGROUP", "GROUP", "g", "c2", "CLAIM", "1000", "STREAMS", "q", ">"),
	})
	want := `*[*["1-0", "c2", :0, :2], *["2-0", "c2", :0, :2]]`
	if got := c.DoS("XPENDING", "q", "g", "-", "+", "10"); got != want {
		t.Fatalf("XPENDING before restart = %s, want %s", got, want)
	}
	if err := s.Shutdown(false); err != nil {
		t.Fatal(err)
	}
	fc.Advance(10 * time.Second)
	_, addr = testutil.StartServerOpts(t, opts)
	c = testutil.MustDial(t, addr)
	want = `*[*["1-0", "c2", :10000, :2], *["2-0", "c2", :10000, :2]]`
	if got := c.DoS("XPENDING", "q", "g", "-", "+", "10"); got != want {
		t.Errorf("XPENDING after AOF replay = %s, want %s", got, want)
	}
}
