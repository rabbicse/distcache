// Unit tests for users, rules, selectors, permission checks, the aclfile
// format and the ACL log.
package acl

import (
	"strings"
	"testing"
)

// testEnv returns an environment with a few Redis commands.
func testEnv(t testing.TB) Env {
	t.Helper()
	tab := NewTable()
	for _, n := range []string{"get", "set", "del", "select", "client", "config", "publish", "subscribe",
		"psubscribe", "ssubscribe", "unsubscribe", "sort", "lmove", "eval", "auth", "debug", "mset", "object"} {
		if tab.Add(n, Def{}, nil) == nil {
			t.Fatalf("add %s", n)
		}
	}
	return Env{Table: tab}
}

// user builds a user called name from rules, failing the test on an error.
func user(t testing.TB, env Env, name string, rules ...string) *User {
	t.Helper()
	u, err := NewUser(env, name).ApplyRules(env, rules)
	if err != nil {
		t.Fatalf("rules %q: %v", rules, err)
	}
	return u
}

// argv turns words into command arguments.
func argv(words ...string) [][]byte {
	out := make([][]byte, len(words))
	for i, w := range words {
		out[i] = []byte(w)
	}
	return out
}

func TestDescribe(t *testing.T) {
	env := testEnv(t)
	h := HashPassword("pw")
	cases := []struct {
		rules []string
		want  string
	}{
		{nil, "off sanitize-payload resetchannels -@all"},
		{[]string{"on", ">pw", "~cached:*", "+get"}, "on sanitize-payload #" + h + " ~cached:* resetchannels -@all +get"},
		{[]string{"+@all", "-debug"}, "off sanitize-payload resetchannels +@all -debug"},
		{[]string{"+client|id"}, "off sanitize-payload resetchannels -@all +client|id"},
		{[]string{"+select|0"}, "off sanitize-payload resetchannels -@all +select|0"},
		{[]string{"%R~read:*", "%W~write:*", "%RW~both:*"}, "off sanitize-payload %R~read:* %W~write:* ~both:* resetchannels -@all"},
		{[]string{"allkeys", "allchannels", "allcommands"}, "off sanitize-payload ~* &* +@all"},
		{[]string{"&news.*"}, "off sanitize-payload resetchannels &news.* -@all"},
		{[]string{"nopass", "on"}, "on nopass sanitize-payload resetchannels -@all"},
		{[]string{"(~x:* +get)"}, "off sanitize-payload resetchannels -@all (~x:* resetchannels -@all +get)"},
		{[]string{"(~x:*", "+get)"}, "off sanitize-payload resetchannels -@all (~x:* resetchannels -@all +get)"},
		{[]string{"+@all", "~*", "on", ">pw", "reset"}, "off sanitize-payload resetchannels -@all"},
	}
	for _, tc := range cases {
		u := user(t, env, "u", tc.rules...)
		if got := u.Describe(); got != tc.want {
			t.Errorf("%q: Describe() = %q, want %q", tc.rules, got, tc.want)
		}
	}
	if got := NewDefaultUser(env).Describe(); got != "on nopass sanitize-payload ~* &* +@all" {
		t.Fatalf("default user = %q", got)
	}
}

func TestRuleErrors(t *testing.T) {
	env := testEnv(t)
	cases := []struct {
		rules []string
		want  string
	}{
		{[]string{"+nosuchcmd"}, "Error in ACL SETUSER modifier '+nosuchcmd': Unknown command or category name in ACL"},
		{[]string{"+@nosuchcat"}, "Error in ACL SETUSER modifier '+@nosuchcat': Unknown command or category name in ACL"},
		{[]string{"allkeys", "~foo"}, "Error in ACL SETUSER modifier '~foo': " + ErrPatternAfterAllKeys.Error()},
		{[]string{"allchannels", "&foo"}, "Error in ACL SETUSER modifier '&foo': " + ErrPatternAfterAllChannels.Error()},
		{[]string{"<nosuch"}, "Error in ACL SETUSER modifier '<nosuch': " + ErrNoSuchPassword.Error()},
		{[]string{"#abc"}, "Error in ACL SETUSER modifier '#abc': " + ErrBadHash.Error()},
		{[]string{"bogus"}, "Error in ACL SETUSER modifier 'bogus': Syntax error"},
		{[]string{"(~x:*"}, "Unmatched parenthesis in acl selector starting at '(~x:*'."},
	}
	for _, tc := range cases {
		_, err := NewUser(env, "u").ApplyRules(env, tc.rules)
		if err == nil {
			t.Errorf("%q: no error", tc.rules)
			continue
		}
		if err.Error() != tc.want {
			t.Errorf("%q: error %q, want %q", tc.rules, err, tc.want)
		}
	}
}

func TestPasswords(t *testing.T) {
	env := testEnv(t)
	u := user(t, env, "u", "on", ">one", ">two")
	if !u.CheckPassword("one") || !u.CheckPassword("two") || u.CheckPassword("three") {
		t.Fatal("password check")
	}
	u2, err := u.ApplyRules(env, []string{"<one"})
	if err != nil || u2.CheckPassword("one") || !u2.CheckPassword("two") {
		t.Fatalf("<one: %v", err)
	}
	if u.CheckPassword("two") == false {
		t.Fatal("ApplyRules changed the original user")
	}
	off, _ := u.ApplyRules(env, []string{"off"})
	if off.CheckPassword("one") {
		t.Fatal("an off user authenticated")
	}
	np := user(t, env, "u", "on", "nopass")
	if !np.CheckPassword("anything") {
		t.Fatal("nopass user refused")
	}
	if got, want := HashPassword("foobar"), "c3ab8ff13720e8ad9047dd39466b3c8974e592c2fa383d4a3960714caef0c4f2"; got != want {
		t.Fatalf("HashPassword = %s", got)
	}
	byHash := user(t, env, "u", "on", "#"+HashPassword("x"))
	if !byHash.CheckPassword("x") {
		t.Fatal("#hash rule")
	}
	rm, err := byHash.ApplyRules(env, []string{"!" + HashPassword("x")})
	if err != nil || rm.CheckPassword("x") {
		t.Fatalf("!hash rule: %v", err)
	}
}

func TestCheck(t *testing.T) {
	env := testEnv(t)
	tab := env.Table
	get, set, sel := tab.Lookup("get"), tab.Lookup("set"), tab.Lookup("select")
	if u := NewDefaultUser(env); !u.Unrestricted() {
		t.Fatal("default user is restricted")
	}
	u := user(t, env, "u", "on", "+get", "+set", "%R~r:*", "%W~w:*", "~rw:*", "+select|0")
	if u.Unrestricted() {
		t.Fatal("restricted user reported unrestricted")
	}
	cases := []struct {
		cmd  *Command
		args []string
		r    Result
		idx  int
	}{
		{get, []string{"get", "r:1"}, OK, 0},
		{get, []string{"get", "w:1"}, DeniedKey, 1},
		{set, []string{"set", "w:1", "v"}, OK, 0},
		{set, []string{"set", "r:1", "v"}, DeniedKey, 1},
		{set, []string{"set", "rw:1", "v"}, OK, 0},
		{set, []string{"set", "w:1", "v", "GET"}, DeniedKey, 1}, // SET ... GET also reads
		{get, []string{"get", "other"}, DeniedKey, 1},
		{tab.Lookup("del"), []string{"del", "rw:1"}, DeniedCmd, 0},
		{sel, []string{"select", "0"}, OK, 0},
		{sel, []string{"select", "1"}, DeniedCmd, 0},
		{tab.Lookup("auth"), []string{"auth", "x"}, OK, 0}, // no_auth commands are always allowed
	}
	for _, tc := range cases {
		r, idx := u.Check(tc.cmd.Resolve(argv(tc.args...)), argv(tc.args...))
		if r != tc.r || idx != tc.idx {
			t.Errorf("%q: Check = %v,%d want %v,%d", tc.args, r, idx, tc.r, tc.idx)
		}
	}
}

func TestCheckSubcommands(t *testing.T) {
	env := testEnv(t)
	client := env.Table.Lookup("client")
	u := user(t, env, "u", "on", "+client|id", "+config|get")
	for _, tc := range []struct {
		cmd  *Command
		args []string
		ok   bool
	}{
		{client, []string{"client", "id"}, true},
		{client, []string{"CLIENT", "ID"}, true},
		{client, []string{"client", "kill", "id", "1"}, false},
		{env.Table.Lookup("config"), []string{"config", "get", "x"}, true},
		{env.Table.Lookup("config"), []string{"config", "set", "x", "y"}, false},
	} {
		a := argv(tc.args...)
		r, _ := u.Check(tc.cmd.Resolve(a), a)
		if (r == OK) != tc.ok {
			t.Errorf("%q: %v", tc.args, r)
		}
	}
	// +client allows every subcommand; -client|kill then removes one.
	u = user(t, env, "u", "on", "+client", "-client|kill")
	if r, _ := u.Check(client.Resolve(argv("client", "kill")), argv("client", "kill")); r != DeniedCmd {
		t.Fatalf("client kill = %v", r)
	}
	if r, _ := u.Check(client.Resolve(argv("client", "list")), argv("client", "list")); r != OK {
		t.Fatalf("client list = %v", r)
	}
	if got := u.Describe(); !strings.HasSuffix(got, "-@all +client -client|kill") {
		t.Fatalf("Describe() = %q", got)
	}
}

func TestCheckChannels(t *testing.T) {
	env := testEnv(t)
	tab := env.Table
	u := user(t, env, "u", "on", "+@all", "allkeys", "&news.*", "&exact")
	for _, tc := range []struct {
		args []string
		r    Result
		idx  int
	}{
		{[]string{"publish", "news.a", "m"}, OK, 0},
		{[]string{"publish", "sports", "m"}, DeniedChannel, 1},
		{[]string{"subscribe", "news.a", "exact"}, OK, 0},
		{[]string{"subscribe", "news.a", "other"}, DeniedChannel, 2},
		{[]string{"psubscribe", "news.*"}, OK, 0},
		{[]string{"psubscribe", "news.a*"}, DeniedChannel, 1}, // patterns match literally
		{[]string{"ssubscribe", "exact"}, OK, 0},
		{[]string{"unsubscribe", "other"}, OK, 0},
	} {
		a := argv(tc.args...)
		r, idx := u.Check(tab.Lookup(tc.args[0]), a)
		if r != tc.r || idx != tc.idx {
			t.Errorf("%q: %v,%d want %v,%d", tc.args, r, idx, tc.r, tc.idx)
		}
	}
	allowed, revoked := ChannelsRevoked(user(t, env, "u", "&news.*"), u)
	if !revoked || len(allowed) != 1 || allowed[0] != "news.*" {
		t.Fatalf("ChannelsRevoked = %q, %v", allowed, revoked)
	}
	if _, revoked := ChannelsRevoked(u, user(t, env, "u", "&news.*")); revoked {
		t.Fatal("a superset was reported as revoking")
	}
	if _, revoked := ChannelsRevoked(user(t, env, "u", "allchannels"), u); revoked {
		t.Fatal("allchannels was reported as revoking")
	}
}

func TestCheckSelectors(t *testing.T) {
	env := testEnv(t)
	get, set := env.Table.Lookup("get"), env.Table.Lookup("set")
	u := user(t, env, "u", "on", "+get", "~a:*", "(+set ~b:*)")
	if r, _ := u.Check(get, argv("get", "a:1")); r != OK {
		t.Fatalf("root selector: %v", r)
	}
	if r, _ := u.Check(set, argv("set", "b:1", "v")); r != OK {
		t.Fatalf("second selector: %v", r)
	}
	// The most specific denial wins: the selector allowing SET reports
	// the key rather than the root's command denial.
	if r, idx := u.Check(set, argv("set", "a:1", "v")); r != DeniedKey || idx != 1 {
		t.Fatalf("set a:1 = %v,%d", r, idx)
	}
	cleared, err := u.ApplyRules(env, []string{"clearselectors"})
	if err != nil {
		t.Fatal(err)
	}
	if r, _ := cleared.Check(set, argv("set", "b:1", "v")); r != DeniedCmd {
		t.Fatalf("after clearselectors: %v", r)
	}
	if len(u.Selectors()) != 2 || u.Selectors()[1].Commands != "-@all +set" || u.Selectors()[1].Keys != "~b:*" {
		t.Fatalf("Selectors() = %+v", u.Selectors())
	}
}

func TestCheckUnrestrictedKeys(t *testing.T) {
	env := testEnv(t)
	sort := env.Table.Lookup("sort")
	args := argv("sort", "l")
	for _, tc := range []struct {
		rules []string
		want  bool
	}{
		{[]string{"on", "+sort", "~pub:*"}, false},
		{[]string{"on", "+sort", "~*"}, true},
		{[]string{"on", "+sort", "allkeys"}, true},
		{[]string{"on", "+sort", "%R~*"}, true},
		{[]string{"on", "+sort", "%W~*"}, false},
		// The selector with every key must also allow the command.
		{[]string{"on", "+sort", "~pub:*", "(~* +get)"}, false},
		{[]string{"on", "+get", "~pub:*", "(~* +sort)"}, true},
	} {
		u := user(t, env, "u", tc.rules...)
		if got := u.CheckUnrestrictedKeys(sort, args, PermRead); got != tc.want {
			t.Errorf("%q: %v, want %v", tc.rules, got, tc.want)
		}
	}
	if !NewDefaultUser(env).CheckUnrestrictedKeys(sort, args, PermRead) {
		t.Error("the default user lacks unrestricted keys")
	}
}

func TestErrorMessage(t *testing.T) {
	env := testEnv(t)
	get := env.Table.Lookup("get")
	sub := env.Table.Lookup("client").Subs["kill"]
	for _, tc := range []struct {
		r       Result
		cmd     *Command
		verbose bool
		want    string
	}{
		{DeniedCmd, get, false, "User u has no permissions to run the 'get' command"},
		{DeniedCmd, sub, false, "User u has no permissions to run the 'client|kill' command"},
		{DeniedKey, get, false, "No permissions to access a key"},
		{DeniedKey, get, true, "User u has no permissions to access the 'k' key"},
		{DeniedChannel, get, false, "No permissions to access a channel"},
		{DeniedChannel, get, true, "User u has no permissions to access the 'k' channel"},
	} {
		if got := ErrorMessage(tc.r, "u", tc.cmd, "k", tc.verbose); got != tc.want {
			t.Errorf("%v: %q, want %q", tc.r, got, tc.want)
		}
	}
}

// TestSafeRule checks that only rules that cannot hold a secret are echoed:
// flag words and command, category, key and channel rules.
func TestSafeRule(t *testing.T) {
	for _, r := range []string{"on", "OFF", "nopass", "resetpass", "allkeys", "clearselectors", "+get", "-@all",
		"+config|get", "~app:*", "%R~x", "%RW~x", "&news.*"} {
		if got := SafeRule(r); got != r {
			t.Errorf("SafeRule(%q) = %q", r, got)
		}
	}
	for _, r := range []string{">pw", "<pw", "#abc", "!abc", "(~x >pw)", "(~x", "topsecret", ""} {
		if got := SafeRule(r); got != "(redacted)" {
			t.Errorf("SafeRule(%q) = %q, want (redacted)", r, got)
		}
	}
	env := testEnv(t)
	_, err := FromConfig(env, "a", []string{"on", "(+nosuch >topsecret)"})
	if err == nil || strings.Contains(err.Error(), "topsecret") || !strings.Contains(err.Error(), "Error loading ACL rule '(redacted)' for the user named 'a'") {
		t.Fatalf("FromConfig error: %v", err)
	}
	_, err = FromConfig(env, "a", []string{"on", "(>topsecret"})
	if err == nil || strings.Contains(err.Error(), "topsecret") {
		t.Fatalf("FromConfig unmatched: %v", err)
	}
}

func TestParseUsers(t *testing.T) {
	env := testEnv(t)
	users, err := ParseUsers(env, "users.acl", "user alice on >pw ~* +get\n\nuser default on nopass ~* &* +@all\n")
	if err != nil {
		t.Fatal(err)
	}
	if len(users) != 2 || users[0].Name() != "alice" || !users[0].CheckPassword("pw") {
		t.Fatalf("users = %v", users)
	}
	content := FileContents(users)
	if !strings.HasPrefix(content, "user alice on sanitize-payload #") || !strings.Contains(content, "\nuser default on nopass") {
		t.Fatalf("FileContents = %q", content)
	}
	again, err := ParseUsers(env, "users.acl", content)
	if err != nil || FileContents(again) != content {
		t.Fatalf("round trip: %v\n%q", err, FileContents(again))
	}
	for _, tc := range []struct{ data, want string }{
		{"# comment\n", "users.acl:1 should start with user keyword followed by the username. "},
		{"user alice +nosuch\n", "users.acl:1: Error in applying operation '+nosuch': Unknown command or category name in ACL. "},
		{"user a on\nuser a off\n", "WARNING: Duplicate user 'a' found on line 2. "},
		{"user alice bogus\n", "users.acl:1: Syntax error. "},
	} {
		_, err := ParseUsers(env, "users.acl", tc.data)
		if err == nil || !strings.HasPrefix(err.Error(), tc.want) ||
			!strings.HasSuffix(err.Error(), "WARNING: ACL errors detected, no change to the previously active ACL rules was performed") {
			t.Errorf("%q: %v", tc.data, err)
		}
	}
}

// TestParseUsersRedactsRules checks that an aclfile error quotes a rule
// only when it cannot hold a secret, also for a selector whose own quotes
// would end a quoted rule early.
func TestParseUsersRedactsRules(t *testing.T) {
	env := testEnv(t)
	for _, data := range []string{
		"user a on (~'a' +nosuchcmd >topsecret)\n",
		"user a on (+nosuchcmd >topsecret)\n",
	} {
		_, err := ParseUsers(env, "users.acl", data)
		if err == nil || strings.Contains(err.Error(), "topsecret") || !strings.Contains(err.Error(), "'(redacted)'") {
			t.Errorf("%q: %v", data, err)
		}
	}
}

func TestLog(t *testing.T) {
	var l Log
	l.Add(DeniedCmd, CtxToplevel, "get", "u", "id=1", 1000, 10)
	l.Add(DeniedCmd, CtxToplevel, "get", "u", "id=2", 2000, 10)
	l.Add(DeniedKey, CtxMulti, "k", "u", "id=3", 3000, 10)
	es := l.Entries(10)
	if len(es) != 2 || es[0].Object != "k" || es[1].Count != 2 || es[1].ClientInfo != "id=2" || es[1].Updated != 2000 {
		t.Fatalf("entries = %+v", es)
	}
	if es[0].ReasonName() != "key" || es[0].ContextName() != "multi" || es[1].ID != 0 || es[0].ID != 1 {
		t.Fatalf("names/ids = %+v", es)
	}
	// Past the 60 second window a new entry starts.
	l.Add(DeniedCmd, CtxToplevel, "get", "u", "id=4", 2000+61000, 10)
	if l.Len() != 3 {
		t.Fatalf("Len = %d", l.Len())
	}
	l.Trim(1)
	if l.Len() != 1 {
		t.Fatalf("Trim: Len = %d", l.Len())
	}
	l.Reset()
	l.Add(DeniedAuth, CtxToplevel, "AUTH", "x", "", 0, 10)
	if es := l.Entries(1); len(es) != 1 || es[0].ID != 3 || es[0].ReasonName() != "auth" {
		t.Fatalf("after Reset: %+v", es)
	}
}

// BenchmarkCheckUnrestricted measures the check of a user that may run
// everything; the dispatcher never calls it for such a user (it keeps nil
// perms), so this is the cost when it is called anyway.
func BenchmarkCheckUnrestricted(b *testing.B) {
	env := testEnv(b)
	u := NewDefaultUser(env)
	get := env.Table.Lookup("get")
	a := argv("get", "key:1")
	for b.Loop() {
		u.Check(get, a)
	}
}

// BenchmarkCheckKeyPattern measures a restricted user's check: command
// bitmap, key specs and one key pattern.
func BenchmarkCheckKeyPattern(b *testing.B) {
	env := testEnv(b)
	u := user(b, env, "u", "on", "+get", "~key:*")
	get := env.Table.Lookup("get")
	a := argv("get", "key:1")
	b.ReportAllocs()
	for b.Loop() {
		if r, _ := u.Check(get, a); r != OK {
			b.Fatal(r)
		}
	}
}

// BenchmarkCheckMSet measures a multi-key write: every key is matched.
func BenchmarkCheckMSet(b *testing.B) {
	env := testEnv(b)
	u := user(b, env, "u", "on", "+mset", "~a:*", "~key:*")
	mset := env.Table.Lookup("mset")
	a := argv("mset", "key:1", "v", "key:2", "v", "key:3", "v")
	b.ReportAllocs()
	for b.Loop() {
		if r, _ := u.Check(mset, a); r != OK {
			b.Fatal(r)
		}
	}
}
