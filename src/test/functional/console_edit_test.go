// This file holds the functional stories of editing keys through the web
// console while an application uses the same server over RESP.

package functional_test

import (
	"net/url"
	"strings"
	"testing"

	"github.com/rabbicse/distcache/src/internal/testutil"
)

// conflictText is what a failed guard tells the developer.
const conflictText = "changed since you opened it, reload"

// TestConsoleEdit_DeveloperFixesBadKey: the app wrote bad data, and a
// developer repairs it through the console; the app then sees the repairs.
func TestConsoleEdit_DeveloperFixesBadKey(t *testing.T) {
	_, addr, web := startConsole(t)
	app := testutil.MustDial(t, addr)
	expect(t, app, ":1", "HSET", "session:42", "email", "wrong@x")
	expect(t, app, "+OK", "SET", "stray:1", "x")
	expect(t, app, "+OK", "SET", "old:name", "y")

	_, sum := web.loadField("session:42", "email")
	web.saveAndConfirm("session:42", url.Values{"kind": {"hash-set"}, "field": {"email"}, "value": {"right@x"}, "oldsum": {sum}})
	web.saveAndConfirm("session:42", url.Values{"kind": {"ttl-set"}, "oldttl": {"persistent"}, "seconds": {"3600"}})
	web.saveAndConfirm("old:name", url.Values{"kind": {"rename"}, "newname": {"new:name"}})
	web.saveAndConfirm("stray:1", url.Values{"kind": {"delete"}, "oldtype": {"string"}})

	expect(t, app, `"right@x"`, "HGET", "session:42", "email")
	if ttl := integer(t, app, "TTL", "session:42"); ttl < 3590 || ttl > 3600 {
		t.Fatalf("TTL = %d, want 3590..3600", ttl)
	}
	expect(t, app, ":1", "EXISTS", "new:name")
	expect(t, app, ":0", "EXISTS", "stray:1", "old:name")
}

// TestConsoleEdit_TwoDevelopersOneField: the second developer's save is
// refused because the first already changed the field.
func TestConsoleEdit_TwoDevelopersOneField(t *testing.T) {
	_, addr, a := startConsole(t)
	b := a.another()
	app := testutil.MustDial(t, addr)
	expect(t, app, ":1", "HSET", "h", "f", "start")

	_, sumA := a.loadField("h", "f")
	_, sumB := b.loadField("h", "f")
	a.saveAndConfirm("h", url.Values{"kind": {"hash-set"}, "field": {"f"}, "value": {"from-a"}, "oldsum": {sumA}})

	_, idB := b.save("h", url.Values{"kind": {"hash-set"}, "field": {"f"}, "value": {"from-b"}, "oldsum": {sumB}})
	if _, body := b.confirm(idB); !strings.Contains(body, conflictText) {
		t.Fatalf("B's confirm = %s, want %q", body, conflictText)
	}
	expect(t, app, `"from-a"`, "HGET", "h", "f")

	form, _ := b.loadField("h", "f")
	if !strings.Contains(form, "from-a</textarea>") {
		t.Fatalf("B's reloaded form lacks A's value: %s", form)
	}
}

// TestConsoleEdit_AppWritesDuringEdit: the app changes the field between
// Save and Confirm, so the edit is refused and the app's value stays.
func TestConsoleEdit_AppWritesDuringEdit(t *testing.T) {
	_, addr, b := startConsole(t)
	app := testutil.MustDial(t, addr)
	expect(t, app, ":1", "HSET", "counter", "n", "1")

	_, sum := b.loadField("counter", "n")
	_, id := b.save("counter", url.Values{"kind": {"hash-set"}, "field": {"n"}, "value": {"100"}, "oldsum": {sum}})
	expect(t, app, ":2", "HINCRBY", "counter", "n", "1")
	if _, body := b.confirm(id); !strings.Contains(body, conflictText) {
		t.Fatalf("confirm = %s, want %q", body, conflictText)
	}
	expect(t, app, `"2"`, "HGET", "counter", "n")
}
