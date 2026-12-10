// Web console tests of the Count-min sketch and Top-K families.

package web

import (
	"strings"
	"testing"
)

// TestDemos_CMS runs every Count-min sketch demo.
func TestDemos_CMS(t *testing.T) {
	runFamilyDemos(t, "cms")
}

// TestDemos_TopK runs every Top-K demo.
func TestDemos_TopK(t *testing.T) {
	runFamilyDemos(t, "topk")
}

// TestCatalog_FamilyCoverage_Sketches checks every command in the cms and
// topk ACL categories has a catalogue entry in that family.
func TestCatalog_FamilyCoverage_Sketches(t *testing.T) {
	e := newConsoleEnv(t)
	db := e.c.srv.NewSession()
	defer db.Close()
	for family, count := range map[string]int{"cms": 6, "topk": 7} {
		v, err := db.Exec("COMMAND", "LIST", "FILTERBY", "ACLCAT", family)
		if err != nil {
			t.Fatal(err)
		}
		if len(v.Elems) != count {
			t.Fatalf("%d %s commands listed, want %d", len(v.Elems), family, count)
		}
		for _, n := range v.Elems {
			op, ok := lookupOp(string(n.Str))
			if !ok {
				t.Errorf("%s has no catalogue entry", n.Str)
			} else if op.Family != family {
				t.Errorf("%s is in family %s, want %s", n.Str, op.Family, family)
			}
		}
	}
}

// TestKeyViews_Sketches checks both sketch keys open with the generic module
// viewer showing their info command's properties.
func TestKeyViews_Sketches(t *testing.T) {
	e := newConsoleEnv(t)
	e.must(t, "CMS.INITBYDIM", "cms", "100", "3")
	e.must(t, "TOPK.RESERVE", "tk", "4")
	for key, wants := range map[string][]string{
		"cms": {`data-viewer="module"`, "CMSk-TYPE", "Count-min sketch", "CMS.INFO", "width", ">100</td>"},
		"tk":  {`data-viewer="module"`, "TopK-TYPE", "Top-K", "TOPK.INFO", "decay", ">0.9</td>"},
	} {
		body := e.openKey(t, key)
		for _, want := range wants {
			if !strings.Contains(body, want) {
				t.Errorf("key page of %s lacks %q", key, want)
			}
		}
	}
}
