// Tests that a script's verbatim string is well-formed whatever format it
// names.
package server_test

import (
	"testing"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// The format of a verbatim string is exactly three bytes. As Redis does, a
// longer one is cut and a shorter one padded with spaces.
func TestScript_VerbatimFormatIsThreeBytes(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	if _, err := c.Do("HELLO", "3"); err != nil {
		t.Fatal(err)
	}
	for table, want := range map[string]string{
		`{format='markdown', string='hi'}`: "mar:hi",
		`{format='mkd', string='hi'}`:      "mkd:hi",
		`{format='md', string='hi'}`:       "md :hi",
		`{format='', string='hi'}`:         "   :hi",
		`{format='a\0bc', string='hi'}`:    "a  :hi", // ends at a NUL
		`{format='markdown', string=''}`:   "mar:",
		`{string='hi'}`:                    "txt:hi",
	} {
		v, err := c.Do("EVAL", "return {verbatim_string="+table+"}", "0")
		if err != nil {
			t.Fatalf("%s: %v", table, err)
		}
		if v.Type != '=' || string(v.Str) != want {
			t.Errorf("%s: got %c %q, want = %q", table, v.Type, v.Str, want)
		}
		if got := c.DoS("ECHO", "next"); got != `"next"` {
			t.Fatalf("%s: got %s from the next command", table, got)
		}
	}
}
