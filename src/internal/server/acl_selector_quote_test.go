// Test that an ACL selector with a stray quote parses like Redis 8.4.
package server_test

import (
	"strings"
	"testing"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// TestACLSelectorStrayQuoteIsEmptySelector pins Redis's behaviour: acl.c's
// aclCreateSelectorFromOpSet gets NULL from sdssplitargs for unbalanced
// quotes, applies no operation, and still returns the (empty) selector, so
// ACL SETUSER succeeds and adds a selector that allows nothing.
func TestACLSelectorStrayQuoteIsEmptySelector(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S("+OK", "ACL", "SETUSER", "q", "(~a '+get)"),
	})
	if got := c.DoS("ACL", "LIST"); !strings.Contains(got, `"user q off sanitize-payload resetchannels -@all (resetchannels -@all)"`) {
		t.Fatalf("ACL LIST: %s", got)
	}
}
