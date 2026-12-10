// Tests for the console's generic module-type support, using Bloom filters:
// the key page viewer, the explorer's snapshots and diffs, and the BF.*
// catalogue entries.

package web

import (
	"strings"
	"testing"
)

// TestDemos_Bloom runs every Bloom filter demo.
func TestDemos_Bloom(t *testing.T) {
	runFamilyDemos(t, "bloom")
}

// TestCatalog_FamilyCoverage_Bloom checks every command in the bloom ACL
// category has a catalogue entry in the bloom family.
func TestCatalog_FamilyCoverage_Bloom(t *testing.T) {
	e := newConsoleEnv(t)
	db := e.c.srv.NewSession()
	defer db.Close()
	v, err := db.Exec("COMMAND", "LIST", "FILTERBY", "ACLCAT", "bloom")
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Elems) != 11 {
		t.Fatalf("%d bloom commands listed, want 11", len(v.Elems))
	}
	for _, n := range v.Elems {
		op, ok := lookupOp(string(n.Str))
		if !ok {
			t.Errorf("%s has no catalogue entry", n.Str)
		} else if op.Family != "bloom" {
			t.Errorf("%s is in family %s, want bloom", n.Str, op.Family)
		}
	}
}

// TestDemos_Cuckoo runs every cuckoo filter demo.
func TestDemos_Cuckoo(t *testing.T) {
	runFamilyDemos(t, "cuckoo")
}

// TestCatalog_FamilyCoverage_Cuckoo checks every command in the cuckoo ACL
// category has a catalogue entry in the cuckoo family.
func TestCatalog_FamilyCoverage_Cuckoo(t *testing.T) {
	e := newConsoleEnv(t)
	db := e.c.srv.NewSession()
	defer db.Close()
	v, err := db.Exec("COMMAND", "LIST", "FILTERBY", "ACLCAT", "cuckoo")
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Elems) != 14 {
		t.Fatalf("%d cuckoo commands listed, want 14", len(v.Elems))
	}
	for _, n := range v.Elems {
		op, ok := lookupOp(string(n.Str))
		if !ok {
			t.Errorf("%s has no catalogue entry", n.Str)
		} else if op.Family != "cuckoo" {
			t.Errorf("%s is in family %s, want cuckoo", n.Str, op.Family)
		}
	}
}

// TestKeyViews_Module checks a Bloom filter key opens with the module viewer:
// the BF.INFO properties, the BF.CARD count and the raw encoding.
func TestKeyViews_Module(t *testing.T) {
	e := newConsoleEnv(t)
	e.must(t, "BF.RESERVE", "bf", "0.01", "100")
	e.must(t, "BF.MADD", "bf", "a", "b", "c")
	body := e.openKey(t, "bf")
	for _, want := range []string{
		`data-viewer="module"`, "MBbloom--", "Bloom filter", "BF.INFO",
		"Capacity", "Number of items inserted", "<dd>3</dd>", "<dd>raw</dd>",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("key page lacks %q", want)
		}
	}
	if strings.Contains(body, "coming soon") {
		t.Error("module key shows the placeholder viewer")
	}
}

// TestKeyList_Module checks the key list shows a Bloom filter key with its
// type.
func TestKeyList_Module(t *testing.T) {
	e := newConsoleEnv(t)
	e.must(t, "BF.ADD", "bf", "x")
	body := getBody(e, "/keys")
	if !strings.Contains(body, "MBbloom--") {
		t.Fatalf("key list lacks the bloom type: %s", body)
	}
}

// TestSnapshot_ModuleDiff checks the explorer captures a module key through
// its info command and diffs it property by property.
func TestSnapshot_ModuleDiff(t *testing.T) {
	e := newConsoleEnv(t)
	db := e.c.srv.NewSession()
	defer db.Close()
	if _, err := db.Exec("BF.RESERVE", "bf", "0.01", "100"); err != nil {
		t.Fatal(err)
	}
	before, err := snapshotKey(db, "bf", "")
	if err != nil {
		t.Fatal(err)
	}
	if before.Type != "MBbloom--" || len(before.Fields) != 5 || before.Fields[0].Field != "Capacity" || before.Fields[0].Value != "100" {
		t.Fatalf("snapshot = %+v", before)
	}
	if _, err := db.Exec("BF.ADD", "bf", "x"); err != nil {
		t.Fatal(err)
	}
	after, err := snapshotKey(db, "bf", "")
	if err != nil {
		t.Fatal(err)
	}
	d := diffSnap(before, after)
	if d.Empty() || len(d.Items) != 1 || d.Items[0].Label != "Number of items inserted" || d.Items[0].Old != "0" || d.Items[0].New != "1" {
		t.Fatalf("diff = %+v", d)
	}
	side := sideView(after, before, "", d, true)
	if side.Kind != "table" || len(side.Tables) != 1 || side.Tables[0].Title != "BF.INFO" {
		t.Fatalf("side view = %+v", side)
	}
}
