// Tests for the explorer runner: namespace safety, edited-step rules, key
// tracking, TTLs and cleanup.

package web

import (
	"errors"
	"math/rand"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/rabbicse/distcache/src/internal/resp"
)

// runOp registers a one-example demo entry and returns it.
func runOp(t *testing.T, name string, ex opExample) *opEntry {
	t.Helper()
	resetOps(t)
	registerOps(opEntry{Name: name, Family: "string", Kind: kindDemo, Examples: []opExample{ex}})
	op, _ := lookupOp(name)
	return op
}

// dataDo runs a command on the session's data session.
func dataDo(t *testing.T, s *session, args ...string) resp.Value {
	t.Helper()
	v, err := s.do(args...)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func zincrbyOp(t *testing.T) *opEntry {
	return runOp(t, "ZINCRBY", opExample{
		Setup: []string{"ZADD $scores 1 alice 2 bob 3 carol"},
		Steps: []opStep{{Line: "ZINCRBY $scores 10 alice"}},
		Watch: []string{"$scores"},
	})
}

func TestRun_ZincrbyChanges(t *testing.T) {
	e := newConsoleEnv(t)
	op := zincrbyOp(t)
	res, err := e.c.runExample(e.s, op, 0, "")
	if err != nil || res.Failed != "" {
		t.Fatalf("err=%v failed=%q", err, res.Failed)
	}
	if len(res.Steps) != 1 || res.Steps[0].Reply.Text != "11" {
		t.Fatalf("steps = %+v", res.Steps)
	}
	if len(res.Diffs) != 1 || res.Diffs[0].Empty() || !strings.Contains(res.Diffs[0].Summary, "alice") {
		t.Fatalf("diffs = %+v", res.Diffs)
	}
	if len(e.s.exKeys) == 0 {
		t.Fatal("no tracked keys")
	}
	for ref := range e.s.exKeys {
		v := dataDo(t, e.s, "PTTL", ref.Key)
		if v.Int <= 0 || v.Int > 900000 {
			t.Errorf("PTTL %s = %d", ref.Key, v.Int)
		}
	}
}

func TestRun_EditedOutsideNamespaceRefused(t *testing.T) {
	e := newConsoleEnv(t)
	k := "ex:" + e.s.exTag + ":k"
	cases := []struct{ name, setup, step, edit string }{
		{"ZINCRBY", "ZADD $k 1 alice", "ZINCRBY $k 1 alice", "ZINCRBY user:1 10 alice"},
		{"RENAME", "SET $k 1", "RENAME $k $k2", "RENAME " + k + " user:1"},
		{"COPY", "SET $k 1", "COPY $k $k2", "COPY " + k + " user:1"},
		{"SORT", "RPUSH $k 1 2", "SORT $k", "SORT " + k + " STORE user:1"},
	}
	for _, c := range cases {
		op := runOp(t, c.name, opExample{Setup: []string{c.setup}, Steps: []opStep{{Line: c.step}}, Watch: []string{"$k"}})
		dataDo(t, e.s, "SET", "user:1", "x")
		if _, err := e.c.runExample(e.s, op, 0, c.edit); !errors.Is(err, errOutsideNamespace) {
			t.Errorf("%s: err = %v", c.name, err)
		}
		if v := dataDo(t, e.s, "GET", "user:1"); string(v.Str) != "x" {
			t.Errorf("%s: user:1 = %q", c.name, v.Str)
		}
	}
}

func TestRun_NotDemoRefused(t *testing.T) {
	e := newConsoleEnv(t)
	resetOps(t)
	registerOps(opEntry{Name: "FLUSHALL", Family: "keyspace", Kind: kindConsole,
		Examples: []opExample{{Steps: []opStep{{Line: "FLUSHALL"}}}}})
	op, _ := lookupOp("FLUSHALL")
	dataDo(t, e.s, "SET", "keep", "1")
	if _, err := e.c.runExample(e.s, op, 0, ""); !errors.Is(err, errNotDemo) {
		t.Errorf("err = %v", err)
	}
	if v := dataDo(t, e.s, "EXISTS", "keep"); v.Int != 1 {
		t.Error("keep deleted")
	}
}

func TestRun_StepErrorDoesNotEndRun(t *testing.T) {
	e := newConsoleEnv(t)
	// A wrong-arity line is refused up front by the key check, so the error
	// reply comes from a type clash instead.
	op := runOp(t, "LPUSH", opExample{
		Steps: []opStep{{Line: "SET $k 1"}, {Line: "LPUSH $k a"}, {Line: "GET $k"}},
		Watch: []string{"$k"},
	})
	res, err := e.c.runExample(e.s, op, 0, "")
	if err != nil || res.Failed != "" || len(res.Steps) != 3 {
		t.Fatalf("err=%v failed=%q steps=%d", err, res.Failed, len(res.Steps))
	}
	if res.Steps[1].Reply.Kind != "error" || res.Steps[2].Reply.Text != "1" || len(res.Diffs) != 1 {
		t.Errorf("steps=%+v", res.Steps)
	}
	// An error reply inside MULTI surfaces at EXEC and is recorded too.
	m := runOp(t, "MULTI", opExample{
		Steps: []opStep{{Line: "MULTI"}, {Line: "SET $k 1"}, {Line: "LPUSH $k a"}, {Line: "EXEC"}},
		Watch: []string{"$k"},
	})
	res, err = e.c.runExample(e.s, m, 0, "")
	if err != nil || res.Failed != "" || len(res.Steps) != 4 || res.Steps[3].Reply.Kind != "array" {
		t.Errorf("multi: err=%v failed=%q steps=%+v", err, res.Failed, res.Steps)
	}
}

func TestRun_RefreshesAllTrackedTTLs(t *testing.T) {
	e := newConsoleEnv(t)
	a := runOp(t, "ZINCRBY", opExample{Setup: []string{"ZADD $a 1 x"}, Steps: []opStep{{Line: "ZINCRBY $a 1 x"}}, Watch: []string{"$a"}})
	if _, err := e.c.runExample(e.s, a, 0, ""); err != nil {
		t.Fatal(err)
	}
	ka := "ex:" + e.s.exTag + ":a"
	dataDo(t, e.s, "PEXPIRE", ka, "1000")
	b := runOp(t, "SET", opExample{Steps: []opStep{{Line: "SET $b 1"}}, Watch: []string{"$b"}})
	if _, err := e.c.runExample(e.s, b, 0, ""); err != nil {
		t.Fatal(err)
	}
	if v := dataDo(t, e.s, "PTTL", ka); v.Int <= 1000 || v.Int > 900000 {
		t.Errorf("PTTL a = %d", v.Int)
	}
}

func TestRun_EditedCommandMustMatch(t *testing.T) {
	e := newConsoleEnv(t)
	op := zincrbyOp(t)
	dataDo(t, e.s, "SET", "user:1", "x")
	for _, line := range []string{"FLUSHALL", "FLUSHDB", "CONFIG SET maxmemory 1", "ZADD $scores 1 z", "SWAPDB 0 1"} {
		_, err := e.c.runExample(e.s, op, 0, line)
		if err == nil || err.Error() != "The explorer runs this example's command; use the Console for others." {
			t.Errorf("%q: err = %v", line, err)
		}
	}
	if v := dataDo(t, e.s, "DBSIZE"); v.Int != 1 {
		t.Errorf("DBSIZE = %d", v.Int)
	}
	// An edit of the same command is accepted.
	if _, err := e.c.runExample(e.s, op, 0, "ZINCRBY $scores 5 bob"); err != nil {
		t.Errorf("same command: %v", err)
	}
}

func TestRun_EditedSubcommandMustMatch(t *testing.T) {
	e := newConsoleEnv(t)
	op := runOp(t, "OBJECT", opExample{
		Setup: []string{"SET $k 1"},
		Steps: []opStep{{Line: "OBJECT ENCODING $k"}},
		Watch: []string{"$k"},
	})
	if _, err := e.c.runExample(e.s, op, 0, "OBJECT FREQ $k"); err == nil {
		t.Error("subcommand change accepted")
	}
	if _, err := e.c.runExample(e.s, op, 0, "OBJECT ENCODING $k"); err != nil {
		t.Errorf("same subcommand: %v", err)
	}
}

func TestRun_SortPatterns(t *testing.T) {
	e := newConsoleEnv(t)
	op := runOp(t, "SORT", opExample{
		Setup: []string{"RPUSH $l 1 2"},
		Steps: []opStep{{Line: "SORT $l"}},
		Watch: []string{"$l"},
	})
	for _, line := range []string{"SORT $l BY w_*", "SORT $l GET user:*", "SORT $l BY w_*->f"} {
		if _, err := e.c.runExample(e.s, op, 0, line); !errors.Is(err, errOutsideNamespace) {
			t.Errorf("%q: err = %v", line, err)
		}
	}
	tag := e.s.exTag
	for _, line := range []string{"SORT $l BY nosort", "SORT $l GET #", "SORT $l BY ex:" + tag + ":w_* GET ex:" + tag + ":w_* LIMIT 0 1"} {
		if _, err := e.c.runExample(e.s, op, 0, line); err != nil {
			t.Errorf("%q: err = %v", line, err)
		}
	}
	bad := runOp(t, "SORT", opExample{
		Setup: []string{"RPUSH $l 1 2"},
		Steps: []opStep{{Line: "SORT $l BY w_*"}},
	})
	if _, err := e.c.runExample(e.s, bad, 0, ""); !errors.Is(err, errOutsideNamespace) {
		t.Errorf("catalogue line: err = %v", err)
	}
}

func TestRun_LockedStep(t *testing.T) {
	e := newConsoleEnv(t)
	op := runOp(t, "EVAL", opExample{
		Steps: []opStep{{Line: `EVAL "return redis.call('SET', KEYS[1], 1)" 1 $k`}},
		Watch: []string{"$k"},
	})
	orig := `EVAL "return redis.call('SET', KEYS[1], 1)" 1 ex:` + e.s.exTag + `:k`
	if _, err := e.c.runExample(e.s, op, 0, strings.Replace(orig, "1)", "2)", 1)); !errors.Is(err, errLockedStep) {
		t.Errorf("changed: err = %v", err)
	}
	res, err := e.c.runExample(e.s, op, 0, orig)
	if err != nil || res.Failed != "" {
		t.Errorf("identical: err=%v failed=%q", err, res.Failed)
	}
}

func TestRun_BlockingTimeout(t *testing.T) {
	e := newConsoleEnv(t)
	op := runOp(t, "BLPOP", opExample{
		Setup: []string{"RPUSH $q a"},
		Steps: []opStep{{Line: "BLPOP $q 0.5"}},
		Watch: []string{"$q"},
	})
	for _, line := range []string{"BLPOP $q 0", "BLPOP $q 5"} {
		if _, err := e.c.runExample(e.s, op, 0, line); !errors.Is(err, errBlockingTimeout) {
			t.Errorf("%q: err = %v", line, err)
		}
	}
	res, err := e.c.runExample(e.s, op, 0, "BLPOP $q 0.5")
	if err != nil || res.Failed != "" || len(res.Steps) != 1 || res.Steps[0].Reply.Kind != "array" {
		t.Errorf("err=%v res=%+v", err, res)
	}
}

func TestRun_OtherClientWatch(t *testing.T) {
	e := newConsoleEnv(t)
	op := runOp(t, "WATCH", opExample{
		Steps: []opStep{
			{Line: "WATCH $k"}, {Line: "SET $k 2", Other: true},
			{Line: "MULTI"}, {Line: "SET $k 3"}, {Line: "EXEC"},
		},
		Watch: []string{"$k"},
	})
	res, err := e.c.runExample(e.s, op, 0, "")
	if err != nil || res.Failed != "" {
		t.Fatalf("err=%v failed=%q", err, res.Failed)
	}
	if last := res.Steps[len(res.Steps)-1]; last.Reply.Kind != "nil" {
		t.Errorf("EXEC reply = %+v", last.Reply)
	}
	if !res.Steps[1].Other {
		t.Error("step 2 not marked Other")
	}
	if v := dataDo(t, e.s, "GET", "ex:"+e.s.exTag+":k"); string(v.Str) != "2" {
		t.Errorf("k = %q", v.Str)
	}
}

func TestRun_TwoSessionsIsolated(t *testing.T) {
	e := newConsoleEnv(t)
	op := zincrbyOp(t)
	s2 := e.c.newSession(defaultUser, false, "")
	if s2.exTag == e.s.exTag {
		t.Fatal("same tag")
	}
	var wg sync.WaitGroup
	results := make([]runResult, 2)
	for i, s := range []*session{e.s, s2} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := e.c.runExample(s, op, 0, "")
			if err != nil {
				t.Error(err)
			}
			results[i] = res
		}()
	}
	wg.Wait()
	for i, s := range []*session{e.s, s2} {
		if len(results[i].Diffs) != 1 || !strings.Contains(results[i].Diffs[0].Summary, "alice") {
			t.Errorf("session %d diffs = %+v", i, results[i].Diffs)
		}
		for ref := range s.exKeys {
			if !strings.HasPrefix(ref.Key, "ex:"+s.exTag+":") {
				t.Errorf("session %d tracked %q", i, ref.Key)
			}
		}
	}
	if v := dataDo(t, e.s, "KEYS", "ex:*"); len(v.Elems) != 2 {
		t.Errorf("keys = %d, want 2", len(v.Elems))
	}
}

func TestRun_ConsoleMultiUnaffected(t *testing.T) {
	e := newConsoleEnv(t)
	op := zincrbyOp(t)
	if out := e.exec(t, "MULTI"); !strings.Contains(out, "OK") {
		t.Fatalf("MULTI: %s", out)
	}
	if _, err := e.c.runExample(e.s, op, 0, ""); err != nil {
		t.Fatal(err)
	}
	v, err := e.s.console.Exec("EXEC")
	if err != nil || v.Type != '*' || len(v.Elems) != 0 {
		t.Errorf("EXEC = %+v, %v", v, err)
	}
}

func TestRun_ReadOnlyReplica(t *testing.T) {
	e := newConsoleEnv(t)
	op := zincrbyOp(t)
	if v, err := e.srv.NewSession().Exec("REPLICAOF", "127.0.0.1", "1"); err != nil || v.Type == '-' {
		t.Skipf("cannot become replica: %v %s", err, v.Str)
	}
	t.Cleanup(func() { _, _ = e.srv.NewSession().Exec("REPLICAOF", "NO", "ONE") })
	if _, err := e.c.runExample(e.s, op, 0, ""); !errors.Is(err, errReadOnlyReplica) {
		t.Errorf("err = %v", err)
	}
}

func TestRun_OOM(t *testing.T) {
	e := newConsoleEnv(t)
	op := zincrbyOp(t)
	db := e.srv.NewSession()
	// The server rejects writes only once used memory exceeds the limit.
	dataDo(t, e.s, "SET", "filler", strings.Repeat("x", 1000))
	for _, kv := range [][2]string{{"maxmemory-policy", "noeviction"}, {"maxmemory", "1"}} {
		if v, err := db.Exec("CONFIG", "SET", kv[0], kv[1]); err != nil || v.Type == '-' {
			t.Fatalf("CONFIG SET %s: %v %s", kv[0], err, v.Str)
		}
	}
	res, err := e.c.runExample(e.s, op, 0, "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(res.Failed, "setup step 1:") || !strings.Contains(res.Failed, "OOM") {
		t.Errorf("Failed = %q", res.Failed)
	}
}

func TestResetExplorer(t *testing.T) {
	e := newConsoleEnv(t)
	op := zincrbyOp(t)
	dataDo(t, e.s, "SET", "keep", "1")
	if _, err := e.c.runExample(e.s, op, 0, ""); err != nil {
		t.Fatal(err)
	}
	n, err := e.c.resetExplorer(e.s)
	if err != nil || n != 1 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if v := dataDo(t, e.s, "KEYS", "*"); len(v.Elems) != 1 || string(v.Elems[0].Str) != "keep" {
		t.Errorf("keys = %+v", v.Elems)
	}
	if len(e.s.exKeys) != 0 {
		t.Error("exKeys not cleared")
	}
}

func TestCloseSessionUnlinksExplorerKeys(t *testing.T) {
	e := newConsoleEnv(t)
	op := zincrbyOp(t)
	s2 := e.c.newSession(defaultUser, false, "")
	if _, err := e.c.runExample(s2, op, 0, ""); err != nil {
		t.Fatal(err)
	}
	dataDo(t, e.s, "SET", "keep", "1")
	if v := dataDo(t, e.s, "EXISTS", "ex:"+s2.exTag+":scores"); v.Int != 1 {
		t.Fatal("key missing before close")
	}
	closeSession(s2)
	if v := dataDo(t, e.s, "EXISTS", "ex:"+s2.exTag+":scores", "keep"); v.Int != 1 {
		t.Errorf("EXISTS = %d, want only keep", v.Int)
	}
}

func TestNewSessionRerollsTag(t *testing.T) {
	e := newConsoleEnv(t)
	old := exploreTagFn
	t.Cleanup(func() { exploreTagFn = old })
	seq := []string{e.s.exTag, e.s.exTag, "beef"}
	exploreTagFn = func() string {
		tag := seq[0]
		if len(seq) > 1 {
			seq = seq[1:]
		}
		return tag
	}
	s2 := e.c.newSession(defaultUser, false, "")
	if s2.exTag != "beef" {
		t.Errorf("tag = %q", s2.exTag)
	}
}

// TestQuoteLine_RoundTrip checks that parseCommandLine reads back whatever
// quoteLine writes, for arbitrary byte strings.
func TestQuoteLine_RoundTrip(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	specials := []byte("\v\f\x00\x7f\xff\xc3\xa9 \t\r\n\"'\\$*abc")
	for n := 0; n < 3000; n++ {
		args := make([]string, 1+rng.Intn(4))
		for i := range args {
			b := make([]byte, rng.Intn(12))
			for j := range b {
				if rng.Intn(3) == 0 {
					b[j] = byte(rng.Intn(256))
				} else {
					b[j] = specials[rng.Intn(len(specials))]
				}
			}
			args[i] = string(b)
		}
		line := quoteLine(args)
		got, err := parseCommandLine(line)
		if err != nil || !reflect.DeepEqual(got, args) {
			t.Fatalf("args %q: line %q parsed to %q, %v", args, line, got, err)
		}
	}
	for _, a := range []string{"\v", "\f", "é", " ", "\xff", "\x00"} {
		if got, err := parseCommandLine(quoteLine([]string{a})); err != nil || len(got) != 1 || got[0] != a {
			t.Errorf("%q round-tripped to %q, %v", a, got, err)
		}
	}
}

// libCode returns the code of the named library through the data session, or
// "" when it is not loaded.
func libCode(t *testing.T, s *session, name string) string {
	t.Helper()
	v := dataDo(t, s, "FUNCTION", "LIST", "LIBRARYNAME", name, "WITHCODE")
	if len(v.Elems) == 0 {
		return ""
	}
	f := v.Elems[0].Elems
	for i := 0; i+1 < len(f); i += 2 {
		if string(f[i].Str) == "library_code" {
			return string(f[i+1].Str)
		}
	}
	return ""
}

// TestRun_FcallLibrary checks the FCALL demos load their own library once,
// leave a user's library named "explorer" alone, and refuse to run over a
// library of the same name with other code.
func TestRun_FcallLibrary(t *testing.T) {
	e := newConsoleEnv(t)
	user := "#!lua name=explorer\nredis.register_function('bump', function() return 7 end)"
	if v := dataDo(t, e.s, "FUNCTION", "LOAD", user); v.Type == '-' {
		t.Fatalf("user library: %s", v.Str)
	}
	for _, name := range []string{"FCALL", "FCALL_RO", "FCALL"} {
		op, _ := lookupOp(name)
		res, err := e.c.runExample(e.s, op, 0, "")
		if err != nil || res.Failed != "" {
			t.Fatalf("%s: err=%v failed=%q", name, err, res.Failed)
		}
	}
	if got := libCode(t, e.s, "explorer"); got != user {
		t.Errorf("user library changed to %q", got)
	}
	if got := libCode(t, e.s, explorerLibraryName); got != explorerLibrary {
		t.Errorf("explorer library = %q", got)
	}
	// Another library with the explorer's name and other code is not replaced.
	dataDo(t, e.s, "FUNCTION", "DELETE", explorerLibraryName)
	other := "#!lua name=" + explorerLibraryName + "\nredis.register_function('mine', function() return 1 end)"
	dataDo(t, e.s, "FUNCTION", "LOAD", other)
	if _, err := e.c.resetExplorer(e.s); err != nil {
		t.Fatal(err)
	}
	op, _ := lookupOp("FCALL")
	res, err := e.c.runExample(e.s, op, 0, "")
	if !errors.Is(err, errLibraryConflict) {
		t.Fatalf("err = %v, res = %+v, want errLibraryConflict", err, res)
	}
	if got := libCode(t, e.s, explorerLibraryName); got != other {
		t.Errorf("conflicting library replaced: %q", got)
	}
	if n := len(e.s.exKeys); n != 0 {
		t.Errorf("refused run tracked %d keys", n)
	}
	if !strings.Contains(refusalText(err), explorerLibraryName) {
		t.Errorf("refusal text %q", refusalText(err))
	}
}

// TestRun_AfterSessionClosedLeavesNothing covers a request that passed
// authentication just before its session ended: it must get the
// session-expired answer and create no keys.
func TestRun_AfterSessionClosedLeavesNothing(t *testing.T) {
	e := newConsoleEnv(t)
	closeSession(e.s)
	rec := e.post(t, "/explore/run", url.Values{"name": {"SET"}, "ex": {"0"}})
	if rec.Code != http.StatusUnauthorized || rec.Header().Get("HX-Redirect") != "/login" {
		t.Fatalf("got %d %q, want 401 with HX-Redirect /login", rec.Code, rec.Header().Get("HX-Redirect"))
	}
	if _, err := e.s.do("PING"); !errors.Is(err, errSessionClosed) {
		t.Fatalf("do after close: err = %v, want errSessionClosed", err)
	}
	chk := e.srv.NewSession()
	defer chk.Close()
	if v, _ := chk.Exec("KEYS", "ex:*"); len(v.Elems) != 0 {
		t.Fatalf("%d explorer keys left behind", len(v.Elems))
	}
}
