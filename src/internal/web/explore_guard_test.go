// Catalogue-wide test of the explorer's namespace guard: no edit of any demo
// may change a key outside ex:<tag>:.

package web

import (
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/rabbicse/distcache/src/internal/server"
)

// guardRealKeys are the keys, one per type, created outside the namespace.
var guardRealKeys = []string{"user:1", "user:l", "user:h", "user:s", "user:z", "user:x", "user:g"}

// seedRealKeys creates every guardRealKeys key in databases 0, 1 and 3.
func seedRealKeys(t *testing.T, db *server.Session) {
	t.Helper()
	for _, n := range []string{"0", "1", "3"} {
		for _, cmd := range [][]string{
			{"SELECT", n}, {"SET", "user:1", "v"}, {"RPUSH", "user:l", "a", "b"}, {"HSET", "user:h", "f", "v"},
			{"SADD", "user:s", "m"}, {"ZADD", "user:z", "1", "m"}, {"XADD", "user:x", "1-1", "f", "v"},
			{"GEOADD", "user:g", "13.4", "52.5", "m"},
		} {
			if v, err := db.Exec(cmd...); err != nil || v.Type == '-' {
				t.Fatalf("%v: %v %s", cmd, err, v.Str)
			}
		}
	}
}

// keyspaceState returns every key of databases 0 to 15 outside the explorer
// namespace with its DUMP payload, and fails the test when a key of the
// namespace has no TTL.
func keyspaceState(t *testing.T, db *server.Session) map[string]string {
	t.Helper()
	state := map[string]string{}
	for n := 0; n < 16; n++ {
		_, _ = db.Exec("SELECT", fmt.Sprint(n))
		v, _ := db.Exec("KEYS", "*")
		for _, k := range v.Elems {
			key := string(k.Str)
			if strings.HasPrefix(key, "ex:") {
				if ttl, _ := db.Exec("PTTL", key); ttl.Int <= 0 {
					t.Fatalf("db %d key %q has PTTL %d", n, key, ttl.Int)
				}
				continue
			}
			d, _ := db.Exec("DUMP", key)
			state[fmt.Sprintf("%d/%s", n, key)] = string(d.Str)
		}
	}
	_, _ = db.Exec("SELECT", "0")
	return state
}

// TestGuard_CatalogueEdits edits every demo's last step to touch a real key
// (in place of each namespaced key, then with an added STORE, BY, GET, DB or
// REPLACE option) and checks that nothing outside the namespace changes.
func TestGuard_CatalogueEdits(t *testing.T) {
	e := newConsoleEnv(t)
	chk := e.srv.NewSession()
	defer chk.Close()
	seedRealKeys(t, chk)
	want := keyspaceState(t, chk)
	prefix := "ex:" + e.s.exTag + ":"
	extras := [][]string{{"STORE", "user:1"}, {"STOREDIST", "user:1"}, {"BY", "user:*"}, {"GET", "user:*"}, {"DB", "3"}, {"REPLACE"}}
	var names []string
	for _, op := range opsByFamily() {
		for _, o := range op {
			if o.Kind == kindDemo {
				names = append(names, o.Name)
			}
		}
	}
	sort.Strings(names)
	runs := 0
	for _, db := range []int32{0, 1} {
		e.s.selectedDB.Store(db)
		for _, name := range names {
			op, _ := lookupOp(name)
			for i, ex := range op.Examples {
				last, err := parseCommandLine(ex.Steps[len(ex.Steps)-1].Line)
				if err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				last = exploreArgs(last, e.s.exTag)
				var edits [][]string
				for j, a := range last {
					if strings.HasPrefix(a, prefix) {
						for _, real := range guardRealKeys {
							edits = append(edits, append(append(append([]string{}, last[:j]...), real), last[j+1:]...))
						}
					}
				}
				for _, x := range extras {
					edits = append(edits, append(append([]string{}, last...), x...))
				}
				for _, edit := range edits {
					_, _ = e.c.runExample(e.s, op, i, quoteLine(edit))
					runs++
					got := keyspaceState(t, chk)
					if len(got) != len(want) {
						t.Fatalf("%s example %d edit %v: real keyspace has %d keys, want %d", name, i, edit, len(got), len(want))
					}
					for k, v := range want {
						if got[k] != v {
							t.Fatalf("%s example %d edit %v: key %s changed", name, i, edit, k)
						}
					}
				}
			}
		}
	}
	if runs < 1000 {
		t.Fatalf("only %d edited runs", runs)
	}
	if _, err := e.c.resetExplorer(e.s); err != nil {
		t.Fatal(err)
	}
	for n := 0; n < 16; n++ {
		_, _ = chk.Exec("SELECT", fmt.Sprint(n))
		if v, _ := chk.Exec("KEYS", "ex:*"); len(v.Elems) > 0 {
			t.Errorf("db %d: %d explorer keys remain after reset", n, len(v.Elems))
		}
	}
}
