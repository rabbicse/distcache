// Tests for the explorer catalogue registry, placeholder expansion and the
// key-namespace guard.

package web

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/server"
)

// resetOps swaps in an empty catalogue registry and restores the previous one
// when the test ends.
func resetOps(t *testing.T) {
	t.Helper()
	opMu.Lock()
	old := opRegistry
	opRegistry = map[string]*opEntry{}
	opMu.Unlock()
	t.Cleanup(func() {
		opMu.Lock()
		opRegistry = old
		opMu.Unlock()
	})
}

func TestExploreArgs(t *testing.T) {
	got := exploreArgs([]string{"ZADD", "$scores", "1", "alice", "$x1"}, "3f9a")
	want := []string{"ZADD", "ex:3f9a:scores", "1", "alice", "ex:3f9a:x1"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if g := exploreArgs([]string{"KEYS", "$*", "$*x"}, "3f9a"); !reflect.DeepEqual(g, []string{"KEYS", "ex:3f9a:*", "$*x"}) {
		t.Errorf("wildcard: got %v", g)
	}
	for _, a := range []string{"$", "$1", "a$b", "$Upper"} {
		if g := exploreArgs([]string{a}, "3f9a"); g[0] != a {
			t.Errorf("%q changed to %q", a, g[0])
		}
	}
}

func TestNewExploreTag(t *testing.T) {
	first := newExploreTag()
	differ := false
	for i := 0; i < 20; i++ {
		tag := newExploreTag()
		if len(tag) != 4 || strings.Trim(tag, "0123456789abcdef") != "" {
			t.Fatalf("bad tag %q", tag)
		}
		if tag != first {
			differ = true
		}
	}
	if !differ {
		t.Error("tags never differ")
	}
}

func TestCheckKeys(t *testing.T) {
	srv := server.New(config.Default(), nil)
	db := srv.NewSession()
	keys, err := checkKeys(db, []string{"SET", "ex:3f9a:a", "1"}, "3f9a")
	if err != nil || !reflect.DeepEqual(keys, []string{"ex:3f9a:a"}) {
		t.Errorf("SET: %v, %v", keys, err)
	}
	if keys, err := checkKeys(db, []string{"PING"}, "3f9a"); keys != nil || err != nil {
		t.Errorf("PING: %v, %v", keys, err)
	}
	for _, args := range [][]string{
		{"DEL", "user:1"},
		{"RENAME", "ex:3f9a:a", "user:1"},
		{"SORT", "ex:3f9a:l", "STORE", "user:1"},
		{"COPY", "ex:3f9a:a", "user:1"},
	} {
		if _, err := checkKeys(db, args, "3f9a"); !errors.Is(err, errOutsideNamespace) {
			t.Errorf("%v: err = %v", args, err)
		}
	}
	if _, err := checkKeys(db, []string{"GET"}, "3f9a"); err == nil || errors.Is(err, errOutsideNamespace) {
		t.Errorf("GET: err = %v", err)
	}
}

func TestLockedStep(t *testing.T) {
	if !lockedStep("eval") || !lockedStep("FCALL_RO") || lockedStep("GET") {
		t.Error("lockedStep wrong")
	}
}

func TestRegisterOps(t *testing.T) {
	resetOps(t)
	registerOps(opEntry{Name: "ZADD", Family: "sortedset"})
	if e, ok := lookupOp("zadd"); !ok || e.Name != "ZADD" {
		t.Errorf("lookup: %v, %v", e, ok)
	}
	if got := opsByFamily()["sortedset"]; len(got) != 1 {
		t.Errorf("opsByFamily: %v", got)
	}
	mustPanic := func(name string, f func()) {
		t.Helper()
		defer func() {
			if recover() == nil {
				t.Errorf("%s: no panic", name)
			}
		}()
		f()
	}
	mustPanic("duplicate", func() { registerOps(opEntry{Name: "zadd", Family: "sortedset"}) })
	mustPanic("family", func() { registerOps(opEntry{Name: "X", Family: "nope"}) })
}
