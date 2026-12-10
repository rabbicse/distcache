// Tests for the console's vector set support: the V* catalogue entries, the
// family's coverage, and the key page of a vector set.

package web

import (
	"strings"
	"testing"
)

// TestDemos_VectorSet runs every vector set demo.
func TestDemos_VectorSet(t *testing.T) {
	runFamilyDemos(t, "vectorset")
}

// TestCatalog_FamilyCoverage_VectorSet checks every command of the
// vectorset module has a catalogue entry in the vectorset family. The
// commands have no ACL category, so they are listed by module.
func TestCatalog_FamilyCoverage_VectorSet(t *testing.T) {
	e := newConsoleEnv(t)
	db := e.c.srv.NewSession()
	defer db.Close()
	v, err := db.Exec("COMMAND", "LIST", "FILTERBY", "MODULE", "vectorset")
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Elems) != 13 {
		t.Fatalf("%d vectorset commands listed, want 13", len(v.Elems))
	}
	for _, n := range v.Elems {
		op, ok := lookupOp(string(n.Str))
		if !ok {
			t.Errorf("%s has no catalogue entry", n.Str)
		} else if op.Family != "vectorset" {
			t.Errorf("%s is in family %s, want vectorset", n.Str, op.Family)
		}
	}
}

// TestKeyViews_VectorSet checks a vector set key opens with the module
// viewer showing its VINFO properties and VCARD count.
func TestKeyViews_VectorSet(t *testing.T) {
	e := newConsoleEnv(t)
	e.must(t, "VADD", "vs", "VALUES", "2", "1", "0", "a")
	e.must(t, "VADD", "vs", "VALUES", "2", "0", "1", "b")
	body := e.openKey(t, "vs")
	for _, want := range []string{
		`data-viewer="module"`, "vectorset", "Vector set", "VINFO",
		"quant-type", "int8", "vector-dim", "<dd>2</dd>",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("key page lacks %q", want)
		}
	}
}
