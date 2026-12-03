// Whole-catalogue checks for the Explore page: every server command has an
// entry and every entry names a real command.

package web

import (
	"strings"
	"testing"
)

// TestCatalog_Coverage checks that every command in COMMAND LIST has a
// catalogue entry and that every catalogue entry names a command the server
// has.
func TestCatalog_Coverage(t *testing.T) {
	e := newConsoleEnv(t)
	db := e.c.srv.NewSession()
	defer db.Close()
	v, err := db.Exec("COMMAND", "LIST")
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Elems) < 200 {
		t.Fatalf("only %d commands listed", len(v.Elems))
	}
	real := map[string]bool{}
	for _, n := range v.Elems {
		name := strings.ToUpper(string(n.Str))
		real[name] = true
		if _, ok := lookupOp(name); !ok {
			t.Errorf("%s has no catalogue entry", name)
		}
	}
	for _, fam := range opsByFamily() {
		for _, op := range fam {
			if !real[op.Name] {
				t.Errorf("entry %s is not a server command", op.Name)
			}
		}
	}
}
