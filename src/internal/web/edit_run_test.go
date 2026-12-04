// Tests for pending edit plans and the guarded WATCH/MULTI run.

package web

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/web/edit"
)

// hashSetPlan builds the plan that sets field f of hash h to nv when it
// still holds old.
func hashSetPlan(t *testing.T, old, nv string) edit.Plan {
	t.Helper()
	p, err := edit.Build(edit.Change{Kind: edit.KindHashSet, Key: "h",
		Args: map[string]string{"field": "f", "value": nv}, Old: edit.Sum([]byte(old))})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// hget returns HGET key field as a string.
func hget(t *testing.T, s *session, key, field string) string {
	t.Helper()
	return string(dataDo(t, s, "HGET", key, field).Str)
}

// TestPending_SingleUse checks that a pending plan can be taken once.
func TestPending_SingleUse(t *testing.T) {
	s := &session{}
	id := s.putPending(edit.Plan{Key: "k"}, 0, time.Now())
	if pp, ok := s.takePending(id, time.Now()); !ok || pp.plan.Key != "k" {
		t.Fatalf("first take = %+v, %v", pp, ok)
	}
	if _, ok := s.takePending(id, time.Now()); ok {
		t.Fatal("second take succeeded")
	}
}

// TestPending_Expires checks that a pending plan expires just after five
// minutes.
func TestPending_Expires(t *testing.T) {
	s := &session{}
	now := time.Now()
	id := s.putPending(edit.Plan{}, 0, now)
	if _, ok := s.takePending(id, now.Add(5*time.Minute+time.Nanosecond)); ok {
		t.Fatal("expired plan was returned")
	}
	id = s.putPending(edit.Plan{}, 0, now)
	if _, ok := s.takePending(id, now.Add(5*time.Minute)); !ok {
		t.Fatal("plan at exactly 5 minutes was refused")
	}
}

// TestPending_CapEvictsOldest checks that the 33rd pending plan evicts the
// oldest only.
func TestPending_CapEvictsOldest(t *testing.T) {
	s := &session{}
	now := time.Now()
	var ids []string
	for i := 0; i < 33; i++ {
		ids = append(ids, s.putPending(edit.Plan{}, 0, now))
	}
	if _, ok := s.takePending(ids[0], now); ok {
		t.Fatal("oldest plan survived")
	}
	if _, ok := s.takePending(ids[32], now); !ok {
		t.Fatal("newest plan missing")
	}
	if _, ok := s.takePending(ids[1], now); !ok {
		t.Fatal("second plan evicted too")
	}
}

// TestRunPlan_Applies checks that a plan whose guard holds runs.
func TestRunPlan_Applies(t *testing.T) {
	e := newConsoleEnv(t)
	dataDo(t, e.s, "HSET", "h", "f", "old")
	res, err := e.s.runPlan(pendingPlan{plan: hashSetPlan(t, "old", "new")})
	if err != nil || res.Conflict || res.ServerErr != "" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if got := hget(t, e.s, "h", "f"); got != "new" {
		t.Fatalf("f = %q", got)
	}
}

// TestRunPlan_GuardMismatch checks that a failed guard is a conflict and
// leaves no WATCH or MULTI behind.
func TestRunPlan_GuardMismatch(t *testing.T) {
	e := newConsoleEnv(t)
	dataDo(t, e.s, "HSET", "h", "f", "other")
	res, err := e.s.runPlan(pendingPlan{plan: hashSetPlan(t, "old", "new")})
	if err != nil || !res.Conflict {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if got := hget(t, e.s, "h", "f"); got != "other" {
		t.Fatalf("f = %q", got)
	}
	// The failed run must not leave the key watched or a MULTI open.
	if v := dataDo(t, e.s, "PING"); string(v.Str) != "PONG" {
		t.Fatalf("PING = %+v", v)
	}
}

// TestRunPlan_WriteBetweenWatchAndExec checks that a write landing after the
// guard read aborts the EXEC.
func TestRunPlan_WriteBetweenWatchAndExec(t *testing.T) {
	e := newConsoleEnv(t)
	dataDo(t, e.s, "HSET", "h", "f", "old")
	other := e.srv.NewSession()
	defer other.Close()
	afterGuardHook = func() {
		if _, err := other.Exec("HSET", "h", "g", "x"); err != nil {
			t.Error(err)
		}
	}
	defer func() { afterGuardHook = nil }()
	res, err := e.s.runPlan(pendingPlan{plan: hashSetPlan(t, "old", "new")})
	if err != nil || !res.Conflict {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if got := hget(t, e.s, "h", "f"); got != "old" {
		t.Fatalf("f = %q, plan ran despite the concurrent write", got)
	}
	if got := hget(t, e.s, "h", "g"); got != "x" {
		t.Fatalf("g = %q", got)
	}
}

// TestRunPlan_TypeChangedIsConflict checks that a key of another type is a
// conflict, not a WRONGTYPE error.
func TestRunPlan_TypeChangedIsConflict(t *testing.T) {
	e := newConsoleEnv(t)
	dataDo(t, e.s, "SET", "h", "x")
	res, err := e.s.runPlan(pendingPlan{plan: hashSetPlan(t, "old", "new")})
	if err != nil || !res.Conflict || strings.Contains(res.ServerErr, "WRONGTYPE") {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if got := string(dataDo(t, e.s, "GET", "h").Str); got != "x" {
		t.Fatalf("h = %q", got)
	}
}

// TestRunPlan_PinnedToPlanDB checks that a plan runs in its own database and
// leaves the selection alone.
func TestRunPlan_PinnedToPlanDB(t *testing.T) {
	e := newConsoleEnv(t)
	dataDo(t, e.s, "SELECT", "2")
	dataDo(t, e.s, "HSET", "h", "f", "old")
	e.s.selectedDB.Store(0)
	res, err := e.s.runPlan(pendingPlan{plan: hashSetPlan(t, "old", "new"), db: 2})
	if err != nil || res.Conflict || res.ServerErr != "" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if got := e.s.selectedDB.Load(); got != 0 {
		t.Fatalf("selectedDB = %d, want 0", got)
	}
	dataDo(t, e.s, "SELECT", "2")
	if got := hget(t, e.s, "h", "f"); got != "new" {
		t.Fatalf("db 2 f = %q", got)
	}
	e.s.selectedDB.Store(0)
	dataDo(t, e.s, "SELECT", "0")
	if v := dataDo(t, e.s, "EXISTS", "h"); v.Int != 0 {
		t.Fatal("write landed in db 0")
	}
}

// TestRunPlan_ServerErrorShown checks that an error reply such as OOM comes
// back as ServerErr.
func TestRunPlan_ServerErrorShown(t *testing.T) {
	e := newConsoleEnv(t)
	dataDo(t, e.s, "HSET", "h", "f", "old")
	dataDo(t, e.s, "CONFIG", "SET", "maxmemory-policy", "noeviction")
	dataDo(t, e.s, "CONFIG", "SET", "maxmemory", "1")
	res, err := e.s.runPlan(pendingPlan{plan: hashSetPlan(t, "old", "new")})
	dataDo(t, e.s, "CONFIG", "SET", "maxmemory", "0")
	if err != nil || res.Conflict || !strings.Contains(res.ServerErr, "OOM") {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if got := hget(t, e.s, "h", "f"); got != "old" {
		t.Fatalf("f = %q, want unchanged", got)
	}
	if v := dataDo(t, e.s, "PING"); string(v.Str) != "PONG" {
		t.Fatalf("session left in MULTI: %+v", v)
	}
}

// renamePlan builds a hash field rename of f to nf for a field holding old.
func renamePlan(t *testing.T, old, nf string) edit.Plan {
	t.Helper()
	p, err := edit.Build(edit.Change{Kind: edit.KindHashRenameField, Key: "h",
		Args: map[string]string{"field": "f", "newfield": nf}, Old: edit.Sum([]byte(old))})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// TestRunPlan_RenameFieldUsesGuardValue checks that a field rename writes the
// value the guard read.
func TestRunPlan_RenameFieldUsesGuardValue(t *testing.T) {
	e := newConsoleEnv(t)
	dataDo(t, e.s, "HSET", "h", "f", "val", "keep", "1")
	res, err := e.s.runPlan(pendingPlan{plan: renamePlan(t, "val", "g")})
	if err != nil || res.Conflict || res.ServerErr != "" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if got := hget(t, e.s, "h", "g"); got != "val" {
		t.Fatalf("g = %q", got)
	}
	if v := dataDo(t, e.s, "HEXISTS", "h", "f"); v.Int != 0 {
		t.Fatal("old field still present")
	}
}

// TestRunPlan_RenameKeepsLiteralPlaceholderName checks that a new field
// literally named <value> is not substituted.
func TestRunPlan_RenameKeepsLiteralPlaceholderName(t *testing.T) {
	e := newConsoleEnv(t)
	dataDo(t, e.s, "HSET", "h", "f", "val")
	res, err := e.s.runPlan(pendingPlan{plan: renamePlan(t, "val", "<value>")})
	if err != nil || res.Conflict || res.ServerErr != "" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if got := hget(t, e.s, "h", "<value>"); got != "val" {
		t.Fatalf("field <value> = %q, want val", got)
	}
}

// TestRunPlan_PlaceholderValueNotSubstitutedElsewhere checks that a typed
// value of <value> is written as is.
func TestRunPlan_PlaceholderValueNotSubstitutedElsewhere(t *testing.T) {
	e := newConsoleEnv(t)
	dataDo(t, e.s, "HSET", "h", "f", "<value>")
	p, err := edit.Build(edit.Change{Kind: edit.KindHashSet, Key: "h",
		Args: map[string]string{"field": "f", "value": "<value>"}, Old: edit.Sum([]byte("<value>"))})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.runPlan(pendingPlan{plan: p}); err != nil {
		t.Fatal(err)
	}
	if got := hget(t, e.s, "h", "f"); got != "<value>" {
		t.Fatalf("f = %q", got)
	}
}

// TestRunPlan_SessionClosed checks that a closed session refuses to run.
func TestRunPlan_SessionClosed(t *testing.T) {
	e := newConsoleEnv(t)
	closeSession(e.s)
	if _, err := e.s.runPlan(pendingPlan{plan: hashSetPlan(t, "old", "new")}); !errors.Is(err, errSessionClosed) {
		t.Fatalf("err = %v, want errSessionClosed", err)
	}
}

// TestCloseSession_ClearsPending checks that closing a session drops its
// pending plans.
func TestCloseSession_ClearsPending(t *testing.T) {
	e := newConsoleEnv(t)
	id := e.s.putPending(edit.Plan{}, 0, time.Now())
	closeSession(e.s)
	if _, ok := e.s.takePending(id, time.Now()); ok {
		t.Fatal("pending plan survived closeSession")
	}
}

// zsetRenamePlan builds a rename of member m to nm for a score printed as old.
func zsetRenamePlan(t *testing.T, old, nm string) edit.Plan {
	t.Helper()
	p, err := edit.Build(edit.Change{Kind: edit.KindZsetRename, Key: "z",
		Args: map[string]string{"member": "m", "newmember": nm}, Old: edit.Sum([]byte(old))})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// TestRunPlan_ZsetRenameKeepsScore checks that a member rename keeps the
// score the guard read.
func TestRunPlan_ZsetRenameKeepsScore(t *testing.T) {
	e := newConsoleEnv(t)
	dataDo(t, e.s, "ZADD", "z", "2.5", "m", "1", "other")
	res, err := e.s.runPlan(pendingPlan{plan: zsetRenamePlan(t, "2.5", "n")})
	if err != nil || res.Conflict || res.ServerErr != "" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if got := string(dataDo(t, e.s, "ZSCORE", "z", "n").Str); got != "2.5" {
		t.Fatalf("ZSCORE n = %q", got)
	}
	if v := dataDo(t, e.s, "ZSCORE", "z", "m"); !v.Null {
		t.Fatal("old member still present")
	}
}

// TestRunPlan_ZsetRenameKeepsLiteralPlaceholderName checks that a new member
// literally named <value> is not substituted.
func TestRunPlan_ZsetRenameKeepsLiteralPlaceholderName(t *testing.T) {
	e := newConsoleEnv(t)
	dataDo(t, e.s, "ZADD", "z", "7", "m")
	res, err := e.s.runPlan(pendingPlan{plan: zsetRenamePlan(t, "7", "<value>")})
	if err != nil || res.Conflict || res.ServerErr != "" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if got := string(dataDo(t, e.s, "ZSCORE", "z", "<value>").Str); got != "7" {
		t.Fatalf("score of member <value> = %q, want 7", got)
	}
	if n := dataDo(t, e.s, "ZCARD", "z").Int; n != 1 {
		t.Fatalf("ZCARD = %d", n)
	}
}
