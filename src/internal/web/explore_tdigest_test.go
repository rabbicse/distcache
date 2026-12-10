// Tests of the t-digest explorer demos and its key page.
package web

import (
	"strings"
	"testing"
)

// TestDemos_TDigest runs every TDIGEST example against a live server.
func TestDemos_TDigest(t *testing.T) {
	runFamilyDemos(t, "tdigest")
}

// TestCatalog_FamilyCoverage_TDigest checks every command in the tdigest ACL
// category has a catalogue entry in the tdigest family.
func TestCatalog_FamilyCoverage_TDigest(t *testing.T) {
	e := newConsoleEnv(t)
	db := e.c.srv.NewSession()
	defer db.Close()
	v, err := db.Exec("COMMAND", "LIST", "FILTERBY", "ACLCAT", "tdigest")
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Elems) != 14 {
		t.Fatalf("%d tdigest commands listed, want 14", len(v.Elems))
	}
	for _, n := range v.Elems {
		op, ok := lookupOp(string(n.Str))
		if !ok {
			t.Errorf("%s has no catalogue entry", n.Str)
		} else if op.Family != "tdigest" {
			t.Errorf("%s is in family %s, want tdigest", n.Str, op.Family)
		}
	}
}

// TestKeyViews_TDigest checks a t-digest key opens with the module viewer
// showing the TDIGEST.INFO properties.
func TestKeyViews_TDigest(t *testing.T) {
	e := newConsoleEnv(t)
	e.must(t, "TDIGEST.CREATE", "td")
	e.must(t, "TDIGEST.ADD", "td", "1", "2", "3")
	body := e.openKey(t, "td")
	for _, want := range []string{
		`data-viewer="module"`, "TDIS-TYPE", "t-digest", "TDIGEST.INFO",
		"Compression", "Observations", "<dd>raw</dd>",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("key page lacks %q", want)
		}
	}
}
