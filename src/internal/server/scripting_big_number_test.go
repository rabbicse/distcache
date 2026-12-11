// Tests that a script cannot break the reply stream with a big number.
package server_test

import (
	"testing"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// A big number is a one-line reply: a CR or LF in the string a script returns
// would end it early and send the rest as further replies. As Redis does, both
// become spaces.
func TestScript_BigNumberCannotInjectReplies(t *testing.T) {
	for version, wantType := range map[string]byte{"2": '$', "3": '('} {
		t.Run("RESP"+version, func(t *testing.T) {
			_, addr := testutil.StartServer(t, nil)
			c := testutil.MustDial(t, addr)
			if _, err := c.Do("HELLO", version); err != nil {
				t.Fatal(err)
			}
			v, err := c.Do("EVAL", `return {big_number='12\r\n+INJECTED\n3\r'}`, "0")
			if err != nil {
				t.Fatal(err)
			}
			if want := "12  +INJECTED 3 "; v.Type != wantType || string(v.Str) != want {
				t.Fatalf("got %c %q, want %c %q", v.Type, v.Str, wantType, want)
			}
			// The next reply is the next command's.
			if got := c.DoS("ECHO", "next"); got != `"next"` {
				t.Fatalf("got %s after the big number", got)
			}
		})
	}
}
