// Approximate stream trimming and group lag after trimming. The expected
// replies were taken from Redis 8.4.8.
package server_test

import (
	"strconv"
	"testing"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// TestStreamCommands_ApproximateTrim checks how many entries a ~ trim removes
// under each strategy, with and without a LIMIT.
func TestStreamCommands_ApproximateTrim(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	fill := func(n int) {
		c.DoS("DEL", "s")
		for i := 1; i <= n; i++ {
			c.DoS("XADD", "s", strconv.Itoa(i)+"-0", "f", "v")
		}
	}
	for _, tc := range []struct {
		entries int
		trim    []string
		// removed with KEEPREF, and with DELREF or ACKED.
		keepRef, exact string
	}{
		{5, []string{"MAXLEN", "~", "0"}, ":5", ":5"},
		{5, []string{"MAXLEN", "~", "2"}, ":0", ":3"},
		{5, []string{"MINID", "~", "3-0"}, ":0", ":2"},
		{5, []string{"MINID", "~", "9-0"}, ":5", ":5"},
		{250, []string{"MAXLEN", "~", "0"}, ":250", ":250"},
		{250, []string{"MAXLEN", "~", "120"}, ":100", ":130"},
		{250, []string{"MAXLEN", "~", "50"}, ":200", ":200"},
		{250, []string{"MAXLEN", "~", "0", "LIMIT", "150"}, ":100", ":100"},
		{250, []string{"MAXLEN", "~", "0", "LIMIT", "50"}, ":0", ":0"},
		{250, []string{"MINID", "~", "150-0"}, ":100", ":149"},
		{250, []string{"MINID", "~", "251-0"}, ":250", ":250"},
	} {
		for _, strategy := range []string{"KEEPREF", "DELREF", "ACKED"} {
			want := tc.exact
			if strategy == "KEEPREF" {
				want = tc.keepRef
			}
			fill(tc.entries)
			args := append(append([]string{"XTRIM", "s"}, tc.trim...), strategy)
			if got := c.DoS(args...); got != want {
				t.Errorf("%d entries, %v: got %s, want %s", tc.entries, args, got, want)
			}
		}
	}
}

// TestStreamCommands_LagAfterTrim checks a group's lag once entries it has or
// has not read are trimmed away.
func TestStreamCommands_LagAfterTrim(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	const lag = "local g = redis.call('XINFO', 'GROUPS', KEYS[1])[1] for i = 1, #g, 2 do if g[i] == 'lag' then return g[i+1] end end"
	for _, tc := range []struct {
		read, keep int
		want       string
	}{
		{1, 0, ":0"}, {1, 1, ":1"}, {1, 2, ":2"}, {1, 4, ":4"},
		{2, 1, ":1"}, {2, 2, ":2"}, {2, 4, ":3"},
		{4, 1, ":1"}, {4, 2, ":1"}, {4, 4, ":1"},
		{5, 2, ":0"},
	} {
		c.DoS("DEL", "l")
		for i := 1; i <= 5; i++ {
			c.DoS("XADD", "l", strconv.Itoa(i)+"-0", "f", "v")
		}
		c.DoS("XGROUP", "CREATE", "l", "g", "0")
		c.DoS("XREADGROUP", "GROUP", "g", "c", "COUNT", strconv.Itoa(tc.read), "STREAMS", "l", ">")
		c.DoS("XTRIM", "l", "MAXLEN", strconv.Itoa(tc.keep))
		if got := c.DoS("EVAL", lag, "1", "l"); got != tc.want {
			t.Errorf("read %d, kept %d: lag %s, want %s", tc.read, tc.keep, got, tc.want)
		}
	}
}
