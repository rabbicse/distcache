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

// TestCatalog_PublishUsesSyntheticChannel checks the runnable PUBLISH and
// SPUBLISH examples use the explorer's own channel, so a run never reaches a
// real subscriber.
func TestCatalog_PublishUsesSyntheticChannel(t *testing.T) {
	for _, name := range []string{"PUBLISH", "SPUBLISH"} {
		op, ok := lookupOp(name)
		if !ok {
			t.Fatalf("%s missing", name)
		}
		for _, ex := range op.Examples {
			for _, st := range ex.Steps {
				if !strings.Contains(st.Line, " explorer:demo ") {
					t.Errorf("%s step %q does not use channel explorer:demo", name, st.Line)
				}
			}
		}
	}
}
