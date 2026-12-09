// Test of the XREADGROUP CLAIM wake timer.
package server_test

import (
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// TestXReadGroupClaimHugeMinIdleDoesNotSpin checks a blocked CLAIM whose
// min-idle-time is too large for a timer sleeps instead of waking every
// millisecond and re-running the command.
func TestXReadGroupClaimHugeMinIdleDoesNotSpin(t *testing.T) {
	s, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S(`"1-0"`, "XADD", "s", "1-0", "f", "v"),
		testutil.S("+OK", "XGROUP", "CREATE", "s", "g", "0"),
		testutil.S(`*[*["s", *[*["1-0", *["f", "v"]]]]]`, "XREADGROUP", "GROUP", "g", "c1", "STREAMS", "s", ">"),
	})
	r := testutil.MustDial(t, addr)
	before := s.BlockWaits()
	if err := r.Send("XREADGROUP", "GROUP", "g", "c2", "BLOCK", "0", "CLAIM", "10000000000000", "STREAMS", "s", ">"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(400 * time.Millisecond)
	// One block, plus at most a few re-runs; a 1 ms spin would be ~400.
	if n := s.BlockWaits() - before; n > 5 {
		t.Errorf("blocked %d times in 400 ms", n)
	}
	// A write to the stream still wakes the reader and serves new entries.
	testutil.RunScript(t, c, []testutil.Step{testutil.S(`"2-0"`, "XADD", "s", "2-0", "f", "w")})
	v, err := r.Read()
	if err != nil {
		t.Fatal(err)
	}
	if got := testutil.Render(v, false); got != `*[*["s", *[*["2-0", *["f", "w"], :0, :0]]]]` {
		t.Errorf("reply %s", got)
	}
}
