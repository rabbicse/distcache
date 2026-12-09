// Shared demo checks for the Explore catalogue: runFamilyDemos runs every
// example of a family through the runner, and the family tests of the demo
// catalogue files use it.

package web

import (
	"strings"
	"testing"

	"github.com/rabbicse/distcache/src/internal/server"
)

// commandsInGroup lists the commands whose COMMAND DOCS group is group, the
// server's command family that the catalogue follows. COMMAND LIST FILTERBY
// ACLCAT filters by ACL category instead, as in Redis.
func commandsInGroup(t *testing.T, db *server.Session, group string) []string {
	t.Helper()
	v, err := db.Exec("COMMAND", "DOCS")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for i := 0; i+1 < len(v.Elems); i += 2 {
		doc := v.Elems[i+1].Elems
		for j := 0; j+1 < len(doc); j += 2 {
			if string(doc[j].Str) == "group" && string(doc[j+1].Str) == group {
				out = append(out, string(v.Elems[i].Str))
			}
		}
	}
	return out
}

// kindConsoleAllowed names the keyspace entries that are handed to the
// Console instead of running as demos.
var kindConsoleAllowed = map[string]bool{"MOVE": true, "SWAPDB": true, "FLUSHDB": true, "FLUSHALL": true, "MIGRATE": true}

// scriptingCards names the scripting administration entries that are
// reference cards instead of demos.
var scriptingCards = map[string]bool{"SCRIPT": true, "FUNCTION": true}

// runFamilyDemos checks every catalogue entry of the given families: the
// entry text, the number of examples, and that each example runs unedited on
// a fresh console session without refusal or failure (unedited, and again
// with the panel's last line posted as the edited line, as the browser does), changes a watched key
// exactly when Changes says so, and does not end in an accidental error.
func runFamilyDemos(t *testing.T, families ...string) {
	t.Helper()
	by := opsByFamily()
	for _, fam := range families {
		ops := by[fam]
		if len(ops) == 0 {
			t.Errorf("family %s has no entries", fam)
		}
		for _, op := range ops {
			op := op
			t.Run(fam+"/"+op.Name, func(t *testing.T) {
				if strings.TrimSpace(op.Summary) == "" {
					t.Error("empty summary")
				}
				if !strings.HasPrefix(strings.ToUpper(op.Syntax), op.Name) {
					t.Errorf("syntax %q does not start with %s", op.Syntax, op.Name)
				}
				if op.Kind != kindDemo {
					if op.Kind == kindConsole && fam == "keyspace" && kindConsoleAllowed[op.Name] {
						return
					}
					if fam == "scripting" && scriptingCards[op.Name] {
						return
					}
					t.Fatalf("kind %s is not allowed in family %s", op.Kind, fam)
				}
				if n := len(op.Examples); n < 1 || n > 3 {
					t.Fatalf("%d examples, want 1 to 3", n)
				}
				for i, ex := range op.Examples {
					e := newConsoleEnv(t)
					res, err := e.c.runExample(e.s, op, i, "")
					if err != nil {
						t.Fatalf("example %d refused: %v", i, err)
					}
					if res.Failed != "" {
						t.Fatalf("example %d failed: %s", i, res.Failed)
					}
					changed := false
					for _, d := range res.Diffs {
						if !d.Empty() {
							changed = true
						}
					}
					if changed != ex.Changes {
						t.Errorf("example %d (%s): changed=%v, Changes=%v", i, ex.Title, changed, ex.Changes)
					}
					if n := len(res.Steps); n > 0 {
						last := res.Steps[n-1].Reply
						if last.Kind == "error" && !strings.Contains(strings.ToLower(ex.Title), "error") {
							t.Errorf("example %d (%s) ends in an error reply: %s", i, ex.Title, last.Text)
						}
					}
					// The browser always posts the panel's editable last step.
					e2 := newConsoleEnv(t)
					panel := buildPanel(op, i, e2.s)
					res2, err := e2.c.runExample(e2.s, op, i, panel.Last)
					if err != nil {
						t.Fatalf("example %d refused with its panel line %q: %v", i, panel.Last, err)
					}
					if res2.Failed != "" {
						t.Fatalf("example %d failed with its panel line %q: %s", i, panel.Last, res2.Failed)
					}
					if n, n2 := len(res.Steps), len(res2.Steps); n > 0 && n2 > 0 && res.Steps[n-1].Reply.Kind != res2.Steps[n2-1].Reply.Kind {
						t.Errorf("example %d: panel line replies %s, unedited replies %s", i, res2.Steps[n2-1].Reply.Kind, res.Steps[n-1].Reply.Kind)
					}
				}
			})
		}
	}
}

func TestDemos_StringsKeys(t *testing.T) {
	runFamilyDemos(t, "string", "bitmap", "hyperloglog", "keyspace")
}

func TestCatalog_FamilyCoverage_StringsKeys(t *testing.T) {
	e := newConsoleEnv(t)
	db := e.c.srv.NewSession()
	defer db.Close()
	total := 0
	for _, g := range []string{"string", "bitmap", "hyperloglog", "keyspace"} {
		for _, n := range commandsInGroup(t, db, g) {
			total++
			op, ok := lookupOp(n)
			if !ok {
				t.Errorf("%s has no catalogue entry", n)
			} else if op.Family != g {
				t.Errorf("%s is in family %s, want %s", n, op.Family, g)
			}
		}
	}
	if total < 60 {
		t.Fatalf("only %d commands listed", total)
	}
}

func TestDemos_HashList(t *testing.T) {
	runFamilyDemos(t, "hash", "list")
}

func TestCatalog_FamilyCoverage_HashList(t *testing.T) {
	e := newConsoleEnv(t)
	db := e.c.srv.NewSession()
	defer db.Close()
	total := 0
	for _, g := range []string{"hash", "list"} {
		for _, n := range commandsInGroup(t, db, g) {
			total++
			op, ok := lookupOp(n)
			if !ok {
				t.Errorf("%s has no catalogue entry", n)
			} else if op.Family != g {
				t.Errorf("%s is in family %s, want %s", n, op.Family, g)
			}
		}
	}
	if total < 50 {
		t.Fatalf("only %d commands listed", total)
	}
}

// TestDemos_Sets runs every set and sorted-set demo.
func TestDemos_Sets(t *testing.T) {
	runFamilyDemos(t, "set", "sortedset")
}

// TestCatalog_FamilyCoverage_Sets checks every set and sorted-set command has
// a catalogue entry in the right family.
func TestCatalog_FamilyCoverage_Sets(t *testing.T) {
	e := newConsoleEnv(t)
	db := e.c.srv.NewSession()
	defer db.Close()
	total := 0
	for _, g := range []string{"set", "sortedset"} {
		for _, n := range commandsInGroup(t, db, g) {
			total++
			op, ok := lookupOp(n)
			if !ok {
				t.Errorf("%s has no catalogue entry", n)
			} else if op.Family != g {
				t.Errorf("%s is in family %s, want %s", n, op.Family, g)
			}
		}
	}
	if total < 50 {
		t.Fatalf("only %d commands listed", total)
	}
}

// TestDemos_StreamsGeoTx runs every stream, geo, transaction and scripting
// demo. The scripting family also holds the SCRIPT and FUNCTION console
// entries, which are not demos.
func TestDemos_StreamsGeoTx(t *testing.T) {
	runFamilyDemos(t, "stream", "geo", "transaction", "scripting")
}
