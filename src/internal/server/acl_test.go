// Integration tests for ACL users: rules and their checks on commands,
// subcommands, keys, channels, scripts and transactions; AUTH and HELLO;
// the ACL subcommands' replies; connections of changed and deleted users;
// the aclfile, config user lines, masteruser and DISTCACHE_USERNAME.
package server_test

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rabbicse/distcache/src/internal/config"
	"github.com/rabbicse/distcache/src/internal/server"
	"github.com/rabbicse/distcache/src/internal/testutil"
)

// sha returns the SHA-256 of pw in hex, as ACL LIST shows passwords.
func sha(pw string) string {
	s := sha256.Sum256([]byte(pw))
	return hex.EncodeToString(s[:])
}

// asUser dials addr and authenticates as user with password pw.
func asUser(t *testing.T, addr, user, pw string) *testutil.Client {
	t.Helper()
	c := testutil.MustDial(t, addr)
	if got := c.DoS("AUTH", user, pw); got != "+OK" {
		t.Fatalf("AUTH %s = %s", user, got)
	}
	return c
}

// mustDo runs a command and fails unless the reply is want.
func mustDo(t *testing.T, c *testutil.Client, want string, args ...string) {
	t.Helper()
	if got := c.DoS(args...); got != want {
		t.Fatalf("%q = %s, want %s", args, got, want)
	}
}

func TestACLUserCommandsKeysChannels(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	admin := testutil.MustDial(t, addr)
	testutil.RunScript(t, admin, []testutil.Step{
		testutil.S("+OK", "ACL", "SETUSER", "alice", "on", ">pw", "+get", "+set", "+client|id", "+publish",
			"+subscribe", "+acl|whoami", "%R~r:*", "%W~w:*", "~rw:*", "&news.*", "+select|0"),
		testutil.S("+OK", "SET", "r:1", "v"),
	})
	alice := asUser(t, addr, "alice", "pw")
	testutil.RunScript(t, alice, []testutil.Step{
		testutil.S(`"alice"`, "ACL", "WHOAMI"),
		testutil.S(`"v"`, "GET", "r:1"),
		testutil.S("-NOPERM No permissions to access a key", "GET", "w:1"),
		testutil.S("+OK", "SET", "w:1", "v"),
		testutil.S("-NOPERM No permissions to access a key", "SET", "r:1", "v"),
		testutil.S("+OK", "SET", "rw:1", "v"),
		testutil.S("-NOPERM No permissions to access a key", "SET", "w:1", "v", "GET"),
		testutil.S("-NOPERM User alice has no permissions to run the 'del' command", "DEL", "rw:1"),
		testutil.S("-NOPERM User alice has no permissions to run the 'client|kill' command", "CLIENT", "KILL", "ID", "1"),
		testutil.S("+OK", "SELECT", "0"),
		testutil.S("-NOPERM User alice has no permissions to run the 'select' command", "SELECT", "1"),
		testutil.S(":0", "PUBLISH", "news.a", "m"),
		testutil.S("-NOPERM No permissions to access a channel", "PUBLISH", "sports", "m"),
	})
	if got := alice.DoS("PING"); got != "-NOPERM User alice has no permissions to run the 'ping' command" {
		t.Fatalf("PING = %s", got)
	}
	if got := alice.DoS("CLIENT", "ID"); !strings.HasPrefix(got, ":") {
		t.Fatalf("CLIENT ID = %s", got)
	}
	// The default user is unaffected.
	mustDo(t, admin, ":1", "DEL", "rw:1")

	// ACL LOG holds the denials, newest first; the object is the command,
	// key or channel.
	log := admin.DoS("ACL", "LOG", "3")
	for _, want := range []string{`"reason", "channel"`, `"object", "sports"`, `"username", "alice"`, `"context", "toplevel"`} {
		if !strings.Contains(log, want) {
			t.Fatalf("ACL LOG lacks %s:\n%s", want, log)
		}
	}
	info := admin.DoS("INFO", "stats")
	for _, want := range []string{"acl_access_denied_cmd:4", "acl_access_denied_key:3", "acl_access_denied_channel:1"} {
		if !strings.Contains(info, want) {
			t.Fatalf("INFO stats lacks %s:\n%s", want, info)
		}
	}
	mustDo(t, admin, "+OK", "CONFIG", "RESETSTAT")
	if info := admin.DoS("INFO", "stats"); !strings.Contains(info, "acl_access_denied_cmd:4") {
		t.Fatal("RESETSTAT reset the ACL counters")
	}
	mustDo(t, admin, "+OK", "ACL", "LOG", "RESET")
	mustDo(t, admin, "*[]", "ACL", "LOG")
}

func TestACLListGetUserAndErrors(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	h := sha("pw")
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S("+OK", "ACL", "SETUSER", "bob", "on", ">pw", "~k:*", "&ch", "+@string", "-set", "(+get ~x:*)"),
		testutil.S(`*["user bob on sanitize-payload #`+h+` ~k:* resetchannels &ch -@all +@string -set (~x:* resetchannels -@all +get)", `+
			`"user default on nopass sanitize-payload ~* &* +@all"]`, "ACL", "LIST"),
		testutil.S(`*["bob", "default"]`, "ACL", "USERS"),
		testutil.S(`*["flags", *["on", "sanitize-payload"], "passwords", *["`+h+`"], "commands", "-@all +@string -set", `+
			`"keys", "~k:*", "channels", "&ch", "selectors", *[*["commands", "-@all +get", "keys", "~x:*", "channels", ""]]]`,
			"ACL", "GETUSER", "bob"),
		testutil.S("(nil)", "ACL", "GETUSER", "nobody"),
		testutil.S("-ERR Error in ACL SETUSER modifier '+nosuch': Unknown command or category name in ACL", "ACL", "SETUSER", "bob", "+nosuch"),
		testutil.S("-ERR Usernames can't contain spaces or null characters", "ACL", "SETUSER", "a b"),
		testutil.S("-ERR Unmatched parenthesis in acl selector starting at '(+get'.", "ACL", "SETUSER", "bob", "(+get"),
		testutil.S("-ERR The 'default' user cannot be removed", "ACL", "DELUSER", "bob", "default"),
		testutil.S(":1", "ACL", "DELUSER", "bob", "nobody"),
		testutil.S("-ERR Unknown category 'nosuch'", "ACL", "CAT", "nosuch"),
		testutil.S("-ERR unknown subcommand 'FOO'. Try ACL HELP.", "ACL", "FOO"),
		testutil.S("-ERR wrong number of arguments for 'acl|setuser' command", "ACL", "SETUSER"),
		testutil.S("-ERR wrong number of arguments for 'acl|whoami' command", "ACL", "WHOAMI", "x"),
		testutil.S("-ERR This Redis instance is not configured to use an ACL file. You may want to specify users via the "+
			"ACL SETUSER command and then issue a CONFIG REWRITE (assuming you have a Redis configuration file set) in "+
			"order to store users in the Redis configuration.", "ACL", "LOAD"),
		testutil.S("-ERR ACL GENPASS argument must be the number of bits for the output password, a positive number up to 4096",
			"ACL", "GENPASS", "0"),
		testutil.S("-ERR No such user 'nobody'", "CLIENT", "KILL", "USER", "nobody"),
		testutil.S(":0", "CLIENT", "KILL", "USER", "default", "SKIPME", "yes"),
	})
	if got := c.DoS("ACL", "GENPASS"); len(got) != 66 {
		t.Fatalf("GENPASS = %s", got)
	}
	if got := c.DoS("ACL", "GENPASS", "5"); len(got) != 4 {
		t.Fatalf("GENPASS 5 = %s", got)
	}
	cats := c.DoS("ACL", "CAT")
	if !strings.HasPrefix(cats, `*["keyspace", "read", "write", "set", "sortedset"`) || !strings.Contains(cats, `"scripting", "bloom"`) {
		t.Fatalf("ACL CAT = %s", cats)
	}
	if got := c.DoS("ACL", "CAT", "dangerous"); !strings.Contains(got, `"flushall"`) || !strings.Contains(got, `"acl|setuser"`) ||
		strings.Contains(got, `"get"`) {
		t.Fatalf("ACL CAT dangerous = %s", got)
	}
	// COMMAND INFO reports Redis's categories in Redis's order.
	if got := c.DoS("COMMAND", "INFO", "get"); !strings.Contains(got, "*[+@read, +@string, +@fast]") {
		t.Fatalf("COMMAND INFO get = %s", got)
	}
	if got := c.DoS("COMMAND", "INFO", "acl"); !strings.Contains(got, `"acl|setuser", :-3`) {
		t.Fatalf("COMMAND INFO acl = %s", got)
	}
}

func TestACLDryRun(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S("+OK", "ACL", "SETUSER", "u", "+get", "~k:*", "&c"),
		testutil.S("+OK", "ACL", "DRYRUN", "u", "GET", "k:1"),
		testutil.S(`"User u has no permissions to access the 'x' key"`, "ACL", "DRYRUN", "u", "GET", "x"),
		testutil.S(`"User u has no permissions to run the 'set' command"`, "ACL", "DRYRUN", "u", "SET", "k:1", "v"),
		testutil.S("-ERR User 'nobody' not found", "ACL", "DRYRUN", "nobody", "GET", "k"),
		testutil.S("-ERR Command 'nosuch' not found", "ACL", "DRYRUN", "u", "nosuch"),
		testutil.S("-ERR Command 'client' not found", "ACL", "DRYRUN", "u", "client", "nosuch"),
		testutil.S("-ERR wrong number of arguments for 'get' command", "ACL", "DRYRUN", "u", "GET"),
	})
}

func TestACLAuthAndHello(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	admin := testutil.MustDial(t, addr)
	mustDo(t, admin, "+OK", "ACL", "SETUSER", "alice", "on", ">pw", "+@all", "~*")
	mustDo(t, admin, "+OK", "ACL", "SETUSER", "carol", "off", ">pw", "+@all", "~*")
	c := testutil.MustDial(t, addr)
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S("-WRONGPASS invalid username-password pair or user is disabled.", "AUTH", "alice", "nope"),
		testutil.S("-WRONGPASS invalid username-password pair or user is disabled.", "AUTH", "carol", "pw"),
		testutil.S("-WRONGPASS invalid username-password pair or user is disabled.", "AUTH", "nobody", "pw"),
		testutil.S("-ERR AUTH <password> called without any password configured for the default user. "+
			"Are you sure your configuration is correct?", "AUTH", "pw"),
		testutil.S(`"default"`, "ACL", "WHOAMI"),
	})
	if got := c.DoS("HELLO", "3", "AUTH", "alice", "pw"); !strings.HasPrefix(got, "%[") {
		t.Fatalf("HELLO AUTH = %s", got)
	}
	mustDo(t, c, `"alice"`, "ACL", "WHOAMI")
	if got := admin.DoS("CLIENT", "LIST"); !strings.Contains(got, "user=alice") {
		t.Fatalf("CLIENT LIST = %s", got)
	}
	// RESET goes back to the default user.
	mustDo(t, c, "+RESET", "RESET")
	mustDo(t, c, `"default"`, "ACL", "WHOAMI")
	log := admin.DoS("ACL", "LOG")
	for _, want := range []string{`"reason", "auth"`, `"object", "AUTH"`, `"username", "nobody"`} {
		if !strings.Contains(log, want) {
			t.Fatalf("ACL LOG lacks %s:\n%s", want, log)
		}
	}
	if info := admin.DoS("INFO", "stats"); !strings.Contains(info, "acl_access_denied_auth:3") {
		t.Fatalf("INFO stats: %s", info)
	}
}

func TestACLRequirePassIsDefaultPassword(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	mustDo(t, c, "+OK", "CONFIG", "SET", "requirepass", "secret")
	mustDo(t, c, `*["user default on sanitize-payload #`+sha("secret")+` ~* &* +@all"]`, "ACL", "LIST")
	n := testutil.MustDial(t, addr)
	mustDo(t, n, "-NOAUTH Authentication required.", "GET", "k")
	mustDo(t, n, "+OK", "AUTH", "secret")
	mustDo(t, n, "+OK", "AUTH", "default", "secret")
	// ACL SETUSER default can add a password; both now work.
	mustDo(t, c, "+OK", "ACL", "SETUSER", "default", ">other")
	asUser(t, addr, "default", "other")
	mustDo(t, c, "+OK", "CONFIG", "SET", "requirepass", "")
	mustDo(t, testutil.MustDial(t, addr), "(nil)", "GET", "k")
}

func TestACLDefaultUserRestricted(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	other := testutil.MustDial(t, addr)
	mustDo(t, other, "(nil)", "GET", "k")
	mustDo(t, c, "+OK", "ACL", "SETUSER", "default", "-get")
	// Connections of the default user see the change at once.
	mustDo(t, other, "-NOPERM User default has no permissions to run the 'get' command", "GET", "k")
	mustDo(t, testutil.MustDial(t, addr), "-NOPERM User default has no permissions to run the 'get' command", "GET", "k")
	mustDo(t, c, "+OK", "ACL", "SETUSER", "default", "+get")
	mustDo(t, other, "(nil)", "GET", "k")
}

func TestACLScripts(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	admin := testutil.MustDial(t, addr)
	mustDo(t, admin, "+OK", "ACL", "SETUSER", "s", "on", ">pw", "+eval", "+get", "~ok:*")
	c := asUser(t, addr, "s", "pw")
	mustDo(t, c, "(nil)", "EVAL", "return redis.call('get', KEYS[1])", "1", "ok:1")
	got := c.DoS("EVAL", "return redis.call('get', 'no:1')", "0")
	if !strings.HasPrefix(got, "-ERR ACL failure in script: No permissions to access a key") {
		t.Fatalf("EVAL denied key = %s", got)
	}
	got = c.DoS("EVAL", "return redis.call('set', 'ok:1', 'v')", "0")
	if !strings.HasPrefix(got, "-ERR ACL failure in script: User s has no permissions to run the 'set' command") {
		t.Fatalf("EVAL denied command = %s", got)
	}
	mustDo(t, c, "*[:1, :0]", "EVAL", "return {redis.acl_check_cmd('get', 'ok:1') and 1 or 0, "+
		"redis.acl_check_cmd('set', 'ok:1', 'v') and 1 or 0}", "0")
	if got := admin.DoS("ACL", "LOG", "1"); !strings.Contains(got, `"context", "lua"`) {
		t.Fatalf("ACL LOG = %s", got)
	}
	// A pcall sees the error as a table instead of aborting the script.
	got = c.DoS("EVAL", "local r = redis.pcall('set', 'ok:1', 'v'); return r['err']", "0")
	if !strings.Contains(got, "ACL failure in script") {
		t.Fatalf("pcall = %s", got)
	}
}

// TestACLScriptSeesLiveRules checks that redis.call checks the caller's
// current rules, as Redis's scriptCall reads the user on every call: a key
// pattern revoked while the script runs denies its later calls.
func TestACLScriptSeesLiveRules(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	admin := testutil.MustDial(t, addr)
	mustDo(t, admin, "+OK", "ACL", "SETUSER", "s", "on", ">pw", "+eval", "+get", "+time", "~k*")
	c := asUser(t, addr, "s", "pw")
	const script = `local t0 = tonumber(redis.call('time')[1])
local i = 0
while true do
  i = i + 1
  local r = redis.pcall('get', KEYS[1])
  if type(r) == 'table' and r['err'] then return i end
  if tonumber(redis.call('time')[1]) - t0 >= 3 then return 0 end
end`
	if err := c.Send("EVAL", script, "1", "k1"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	mustDo(t, admin, "+OK", "ACL", "SETUSER", "s", "resetkeys")
	v, err := c.Read()
	if err != nil || v.Type != ':' || v.Int == 0 {
		t.Fatalf("EVAL = %v %s, want the iteration that was denied", err, testutil.Render(v, false))
	}
}

func TestACLMultiExec(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	admin := testutil.MustDial(t, addr)
	mustDo(t, admin, "+OK", "ACL", "SETUSER", "m", "on", ">pw", "+multi", "+exec", "+get", "+set", "~*")
	c := asUser(t, addr, "m", "pw")
	testutil.RunScript(t, c, []testutil.Step{
		testutil.S("+OK", "MULTI"),
		testutil.S("-NOPERM User m has no permissions to run the 'del' command", "DEL", "k"),
		testutil.S("-EXECABORT Transaction discarded because of previous errors.", "EXEC"),
		testutil.S("+OK", "MULTI"),
		testutil.S("+QUEUED", "SET", "k", "v"),
		testutil.S("+QUEUED", "GET", "k"),
	})
	// The rules change between queueing and EXEC.
	mustDo(t, admin, "+OK", "ACL", "SETUSER", "m", "-set")
	mustDo(t, c, `*[-NOPERM ACLs rules changed between the moment the transaction was accumulated and the EXEC call. `+
		`This command is no longer allowed for the following reason: no permission to execute the command or subcommand, (nil)]`, "EXEC")
	if got := admin.DoS("ACL", "LOG"); !strings.Contains(got, `"context", "multi"`) {
		t.Fatalf("ACL LOG = %s", got)
	}
}

// waitClosed reports whether the server closed c within a second.
func waitClosed(c *testutil.Client) bool {
	_ = c.Conn.SetReadDeadline(time.Now().Add(time.Second))
	for {
		if _, err := c.Read(); err != nil {
			return !strings.Contains(err.Error(), "timeout")
		}
	}
}

func TestACLDelUserClosesConnections(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	admin := testutil.MustDial(t, addr)
	mustDo(t, admin, "+OK", "ACL", "SETUSER", "d", "on", ">pw", "+@all", "~*")
	c := asUser(t, addr, "d", "pw")
	keep := asUser(t, addr, "default", "")
	mustDo(t, admin, ":1", "ACL", "DELUSER", "d")
	if !waitClosed(c) {
		t.Fatal("the deleted user's connection is still open")
	}
	mustDo(t, keep, "+PONG", "PING")
	// A user deleting itself gets its reply, then the connection closes.
	mustDo(t, admin, "+OK", "ACL", "SETUSER", "self", "on", ">pw", "+@all", "~*")
	self := asUser(t, addr, "self", "pw")
	mustDo(t, self, ":1", "ACL", "DELUSER", "self")
	if !waitClosed(self) {
		t.Fatal("the connection that deleted its own user is still open")
	}
}

func TestACLChannelRevocationKillsSubscribers(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	admin := testutil.MustDial(t, addr)
	mustDo(t, admin, "+OK", "ACL", "SETUSER", "p", "on", ">pw", "+@all", "~*", "&news.*", "&sports")
	sub := asUser(t, addr, "p", "pw")
	mustDo(t, sub, `*["subscribe", "news.a", :1]`, "SUBSCRIBE", "news.a")
	other := asUser(t, addr, "p", "pw")
	mustDo(t, other, `*["subscribe", "sports", :1]`, "SUBSCRIBE", "sports")
	// Dropping sports keeps news.a's subscriber and closes sports'.
	mustDo(t, admin, "+OK", "ACL", "SETUSER", "p", "resetchannels", "&news.*")
	if !waitClosed(other) {
		t.Fatal("the subscriber of a revoked channel is still connected")
	}
	mustDo(t, admin, ":1", "PUBLISH", "news.a", "hello")
	if got, err := sub.Read(); err != nil || testutil.Render(got, false) != `*["message", "news.a", "hello"]` {
		t.Fatalf("news.a subscriber: %v %s", err, testutil.Render(got, false))
	}
}

// TestACLLogMaxLenTrimsOnNextEntry checks that lowering acllog-max-len
// keeps the entries until the next one is added, as Redis trims only in
// addACLLogEntry.
func TestACLLogMaxLenTrimsOnNextEntry(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	admin := testutil.MustDial(t, addr)
	mustDo(t, admin, "+OK", "ACL", "SETUSER", "u", "on", ">pw", "+get", "~a")
	u := asUser(t, addr, "u", "pw")
	for _, k := range []string{"b", "c", "d"} {
		mustDo(t, u, "-NOPERM No permissions to access a key", "GET", k)
	}
	count := func() int {
		v, err := admin.Do("ACL", "LOG")
		if err != nil {
			t.Fatal(err)
		}
		return len(v.Elems)
	}
	mustDo(t, admin, "+OK", "CONFIG", "SET", "acllog-max-len", "1")
	if n := count(); n != 3 {
		t.Fatalf("ACL LOG after lowering the limit: %d entries, want 3", n)
	}
	mustDo(t, u, "-NOPERM No permissions to access a key", "GET", "e")
	if n := count(); n != 1 {
		t.Fatalf("ACL LOG after the next denial: %d entries, want 1", n)
	}
}

// TestACLRevokedSession checks that an in-process session revoked by a
// channel revocation reports it: Revoked, and ReadPush fails with
// ErrSessionRevoked, as a network connection would be closed.
func TestACLRevokedSession(t *testing.T) {
	srv, _ := testutil.StartServer(t, nil)
	ss := srv.NewSession()
	defer ss.Close()
	if v, err := ss.Exec("SUBSCRIBE", "news"); err != nil || v.Type == '-' {
		t.Fatalf("SUBSCRIBE: %v %s", err, v.Str)
	}
	if v, err := srv.Exec("ACL", "SETUSER", "default", "resetchannels"); err != nil || string(v.Str) != "OK" {
		t.Fatalf("ACL SETUSER: %v %s", err, v.Str)
	}
	if !ss.Revoked() {
		t.Fatal("the subscribed session is not revoked")
	}
	if _, err := ss.ReadPush(50 * time.Millisecond); !errors.Is(err, server.ErrSessionRevoked) {
		t.Fatalf("ReadPush = %v, want ErrSessionRevoked", err)
	}
}

func TestACLPubsubDefault(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	mustDo(t, c, `*["acl-pubsub-default", "resetchannels"]`, "CONFIG", "GET", "acl-pubsub-default")
	mustDo(t, c, "+OK", "CONFIG", "SET", "acl-pubsub-default", "allchannels")
	mustDo(t, c, "+OK", "ACL", "SETUSER", "n")
	mustDo(t, c, `*["user default on nopass sanitize-payload ~* &* +@all", "user n off sanitize-payload &* -@all"]`, "ACL", "LIST")
	mustDo(t, c, "+OK", "CONFIG", "SET", "acllog-max-len", "1")
	mustDo(t, c, `*["acllog-max-len", "1"]`, "CONFIG", "GET", "acllog-max-len")
}

func TestACLFileLoadSave(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "users.acl")
	if err := os.WriteFile(file, []byte("user alice on >pw ~* &* +@all\nuser bob on >pw +get ~b:*\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, addr := testutil.StartServer(t, func(c *config.Config) {
		if err := c.Set("aclfile", file, true); err != nil {
			t.Fatal(err)
		}
	})
	admin := testutil.MustDial(t, addr)
	mustDo(t, admin, `*["alice", "bob", "default"]`, "ACL", "USERS")
	bob := asUser(t, addr, "bob", "pw")
	alice := asUser(t, addr, "alice", "pw")
	mustDo(t, admin, "+OK", "ACL", "SETUSER", "carol", "on", ">pw")
	mustDo(t, admin, "+OK", "ACL", "SAVE")
	data, err := os.ReadFile(file)
	if err != nil || !strings.Contains(string(data), "user carol on sanitize-payload #"+sha("pw")) {
		t.Fatalf("saved file: %v\n%s", err, data)
	}
	if fi, _ := os.Stat(file); testutil.FileModes && fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode().Perm())
	}
	// A broken file changes nothing.
	if err := os.WriteFile(file, []byte("user bob on +nosuch\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got := admin.DoS("ACL", "LOAD")
	if !strings.HasPrefix(got, "-ERR "+file+":1: Error in applying operation '+nosuch'") {
		t.Fatalf("ACL LOAD = %s", got)
	}
	mustDo(t, admin, `*["alice", "bob", "carol", "default"]`, "ACL", "USERS")
	// Reloading without alice closes her connection and moves bob's to
	// his new rules.
	if err := os.WriteFile(file, []byte("user bob on >pw +get +set ~b:*\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mustDo(t, admin, "+OK", "ACL", "LOAD")
	mustDo(t, admin, `*["bob", "default"]`, "ACL", "USERS")
	if !waitClosed(alice) {
		t.Fatal("removed user's connection still open")
	}
	mustDo(t, bob, "+OK", "SET", "b:1", "v")
	mustDo(t, admin, `"v"`, "GET", "b:1")
}

func TestACLConfigUserLines(t *testing.T) {
	_, addr := testutil.StartServer(t, func(c *config.Config) {
		if err := c.ParseArgs([]string{"--user", "worker", "on", ">pw", "+get", "~jobs:*"}); err != nil {
			t.Fatal(err)
		}
	})
	w := asUser(t, addr, "worker", "pw")
	mustDo(t, w, "(nil)", "GET", "jobs:1")
	mustDo(t, w, "-NOPERM No permissions to access a key", "GET", "other")

	// Users in the config file and an aclfile are refused together.
	err := testutil.StartServerErr(t, testutil.Options{Mutate: func(c *config.Config) {
		_ = c.ParseArgs([]string{"--user", "x", "on", "--aclfile", "users.acl"})
	}})
	if err == nil || !strings.Contains(err.Error(), "define either an ACL file or declare users directly") {
		t.Fatalf("start with both: %v", err)
	}
	err = testutil.StartServerErr(t, testutil.Options{Mutate: func(c *config.Config) {
		_ = c.ParseArgs([]string{"--user", "x", "+nosuch"})
	}})
	if err == nil || !strings.Contains(err.Error(), "Error loading ACL rule '+nosuch' for the user named 'x'") {
		t.Fatalf("start with a bad rule: %v", err)
	}
	err = testutil.StartServerErr(t, testutil.Options{Mutate: func(c *config.Config) {
		_ = c.ParseArgs([]string{"--user", "x", "on", "--user", "x", "off"})
	}})
	_ = err // the duplicate is refused by ParseArgs itself (checked below)
	if err := config.Default().ParseArgs([]string{"--user", "x", "on", "--user", "x", "off"}); err == nil ||
		!strings.Contains(err.Error(), "Duplicate user found") {
		t.Fatalf("duplicate user line: %v", err)
	}
}

func TestACLConfigRewriteUsers(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, "distcache.conf")
	if err := os.WriteFile(conf, []byte("port 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, addr := testutil.StartServer(t, func(c *config.Config) {
		c.ConfigFile = conf
		_ = c.Set("requirepass", "secret", true)
	})
	c := asUser(t, addr, "default", "secret")
	mustDo(t, c, "+OK", "ACL", "SETUSER", "w", "on", ">pw", "+get", "~*")
	mustDo(t, c, "+OK", "CONFIG", "REWRITE")
	data, _ := os.ReadFile(conf)
	if !strings.Contains(string(data), "user w on sanitize-payload #"+sha("pw")+" ~* resetchannels -@all +get\n") {
		t.Fatalf("rewritten config lacks user w:\n%s", data)
	}
	// The default user is requirepass's: not written as a user line.
	if strings.Contains(string(data), "user default") {
		t.Fatalf("rewritten config has the default user:\n%s", data)
	}
}

// envServer starts a server whose environment is env, with aclfile file.
func envServer(t *testing.T, file string, env map[string]string) string {
	t.Helper()
	_, addr := testutil.StartServer(t, func(c *config.Config) {
		if err := c.ParseArgsEnv([]string{"--aclfile", file}, func(k string) (string, bool) { v, ok := env[k]; return v, ok }); err != nil {
			t.Fatal(err)
		}
	})
	return addr
}

// readFile returns the content of path, failing the test on an error.
func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// TestACLEnvironmentPasswordBeatsACLFile checks the precedence of the
// environment over the aclfile for DISTCACHE_USERNAME: ACL SAVE does not
// write the environment's password, a restart with a changed
// DISTCACHE_PASSWORD takes the new one, ACL LOAD keeps the user, a user the
// file defines gets the environment's password over its own, and the
// default user stays off.
func TestACLEnvironmentPasswordBeatsACLFile(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "users.acl")
	if err := os.WriteFile(file, []byte("user worker on >wpw +get ~jobs:*\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	addr := envServer(t, file, map[string]string{"DISTCACHE_USERNAME": "app", "DISTCACHE_PASSWORD": "old"})
	admin := asUser(t, addr, "app", "old")
	mustDo(t, admin, `*["app", "default", "worker"]`, "ACL", "USERS")
	mustDo(t, admin, "+OK", "ACL", "SETUSER", "extra", "on", ">epw")
	mustDo(t, admin, "+OK", "ACL", "SAVE")
	saved := readFile(t, file)
	if strings.Contains(saved, sha("old")) || strings.Contains(saved, "user app ") || !strings.Contains(saved, "user extra on") {
		t.Fatalf("ACL SAVE wrote the environment's user or password:\n%s", saved)
	}
	// ACL LOAD keeps the user DISTCACHE_USERNAME created, and its
	// connections, and the default user stays off.
	mustDo(t, admin, "+OK", "ACL", "LOAD")
	mustDo(t, admin, `*["app", "default", "extra", "worker"]`, "ACL", "USERS")
	mustDo(t, admin, `"app"`, "ACL", "WHOAMI")
	if got := admin.DoS("ACL", "GETUSER", "default"); !strings.Contains(got, `"off"`) {
		t.Fatalf("default after ACL LOAD: %s", got)
	}

	// A restart with a new password: the new one works, the old one fails.
	addr = envServer(t, file, map[string]string{"DISTCACHE_USERNAME": "app", "DISTCACHE_PASSWORD": "new"})
	c := testutil.MustDial(t, addr)
	mustDo(t, c, "-WRONGPASS invalid username-password pair or user is disabled.", "AUTH", "app", "old")
	mustDo(t, c, "+OK", "AUTH", "app", "new")
	mustDo(t, c, "+OK", "AUTH", "extra", "epw")
	mustDo(t, c, "-WRONGPASS invalid username-password pair or user is disabled.", "AUTH", "default", "")

	// A user the file defines keeps its rules and gets the environment's
	// password instead of its own; ACL SAVE writes the file's version.
	if err := os.WriteFile(file, []byte("user app on >filepw ~app:* +get\nuser root on >rootpw ~* &* +@all\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	addr = envServer(t, file, map[string]string{"DISTCACHE_USERNAME": "app", "DISTCACHE_PASSWORD": "new"})
	c = testutil.MustDial(t, addr)
	mustDo(t, c, "-WRONGPASS invalid username-password pair or user is disabled.", "AUTH", "app", "filepw")
	mustDo(t, c, "+OK", "AUTH", "app", "new")
	mustDo(t, c, "-NOPERM No permissions to access a key", "GET", "other")
	root := asUser(t, addr, "root", "rootpw")
	mustDo(t, root, "+OK", "ACL", "SAVE")
	if saved := readFile(t, file); strings.Contains(saved, sha("new")) ||
		!strings.Contains(saved, "user app on sanitize-payload #"+sha("filepw")+" ~app:* resetchannels -@all +get\n") {
		t.Fatalf("ACL SAVE of the unchanged file user:\n%s", saved)
	}
	// Once changed with ACL SETUSER, the user is written as it is, less the
	// environment's password.
	mustDo(t, root, "+OK", "ACL", "SETUSER", "app", "+set")
	mustDo(t, root, "+OK", "ACL", "SAVE")
	if saved := readFile(t, file); strings.Contains(saved, sha("new")) ||
		!strings.Contains(saved, "user app on sanitize-payload ~app:* resetchannels -@all +get +set\n") {
		t.Fatalf("ACL SAVE of the changed file user:\n%s", saved)
	}
}

// TestACLRuntimePasswordSaved checks that ACL SAVE writes a default user
// whose password CONFIG SET requirepass changed, as Redis writes every
// user: after a restart the new password works and the old one fails.
// With DISTCACHE_PASSWORD set, the runtime password is saved too, but the
// environment's password takes precedence again at the restart.
func TestACLRuntimePasswordSaved(t *testing.T) {
	file := filepath.Join(t.TempDir(), "users.acl")
	if err := os.WriteFile(file, []byte("user default on >old ~* &* +@all\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	addr := envServer(t, file, nil)
	c := asUser(t, addr, "default", "old")
	mustDo(t, c, "+OK", "CONFIG", "SET", "requirepass", "new")
	mustDo(t, c, "+OK", "ACL", "SAVE")
	if saved := readFile(t, file); !strings.Contains(saved, "user default on sanitize-payload #"+sha("new")) {
		t.Fatalf("ACL SAVE after CONFIG SET requirepass:\n%s", saved)
	}
	addr = envServer(t, file, nil)
	c = testutil.MustDial(t, addr)
	mustDo(t, c, "-WRONGPASS invalid username-password pair or user is disabled.", "AUTH", "old")
	mustDo(t, c, "+OK", "AUTH", "new")

	// Over a password from the environment.
	env := map[string]string{"DISTCACHE_PASSWORD": "envpw"}
	addr = envServer(t, file, env)
	c = asUser(t, addr, "default", "envpw")
	mustDo(t, c, "+OK", "CONFIG", "SET", "requirepass", "rt")
	mustDo(t, c, "+OK", "ACL", "SAVE")
	saved := readFile(t, file)
	if strings.Contains(saved, sha("envpw")) || !strings.Contains(saved, "#"+sha("rt")) {
		t.Fatalf("ACL SAVE of a runtime password over the environment's:\n%s", saved)
	}
	addr = envServer(t, file, env)
	c = testutil.MustDial(t, addr)
	mustDo(t, c, "-WRONGPASS invalid username-password pair or user is disabled.", "AUTH", "rt")
	mustDo(t, c, "+OK", "AUTH", "envpw")
	addr = envServer(t, file, nil)
	c = testutil.MustDial(t, addr)
	mustDo(t, c, "+OK", "AUTH", "rt")
}

// TestACLEnvironmentRequirePassBeatsACLFile checks that DISTCACHE_PASSWORD
// replaces the password of the aclfile's default user, keeping its rules,
// and that ACL SAVE writes the file's own password, not the environment's.
func TestACLEnvironmentRequirePassBeatsACLFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "users.acl")
	if err := os.WriteFile(file, []byte("user default on >filepw ~* &* +@all -flushall\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	addr := envServer(t, file, map[string]string{"DISTCACHE_PASSWORD": "envpw"})
	c := testutil.MustDial(t, addr)
	mustDo(t, c, "-WRONGPASS invalid username-password pair or user is disabled.", "AUTH", "filepw")
	mustDo(t, c, "+OK", "AUTH", "envpw")
	mustDo(t, c, "-NOPERM User default has no permissions to run the 'flushall' command", "FLUSHALL")
	mustDo(t, c, "+OK", "ACL", "SAVE")
	saved := readFile(t, file)
	if strings.Contains(saved, sha("envpw")) || !strings.Contains(saved, "#"+sha("filepw")) {
		t.Fatalf("ACL SAVE:\n%s", saved)
	}
	// ACL LOAD applies the environment's password again.
	mustDo(t, c, "+OK", "ACL", "LOAD")
	c2 := testutil.MustDial(t, addr)
	mustDo(t, c2, "-WRONGPASS invalid username-password pair or user is disabled.", "AUTH", "filepw")
	mustDo(t, c2, "+OK", "AUTH", "envpw")
}

func TestACLUsernameFromEnvironment(t *testing.T) {
	_, addr := testutil.StartServer(t, func(c *config.Config) {
		env := map[string]string{"DISTCACHE_USERNAME": "app", "DISTCACHE_PASSWORD": "pw"}
		if err := c.ParseArgsEnv(nil, func(k string) (string, bool) { v, ok := env[k]; return v, ok }); err != nil {
			t.Fatal(err)
		}
	})
	c := testutil.MustDial(t, addr)
	mustDo(t, c, "-NOAUTH Authentication required.", "GET", "k")
	mustDo(t, c, "-WRONGPASS invalid username-password pair or user is disabled.", "AUTH", "pw")
	mustDo(t, c, "+OK", "AUTH", "app", "pw")
	mustDo(t, c, `*["user app on sanitize-payload #`+sha("pw")+` ~* &* +@all", "user default off sanitize-payload ~* &* +@all"]`, "ACL", "LIST")
	err := testutil.StartServerErr(t, testutil.Options{Mutate: func(c *config.Config) {
		_ = c.ParseArgsEnv(nil, func(k string) (string, bool) {
			if k == "DISTCACHE_USERNAME" {
				return "app", true
			}
			return "", false
		})
	}})
	if err == nil || !strings.Contains(err.Error(), "needs a password") {
		t.Fatalf("username without a password: %v", err)
	}
}

func TestACLMasterUser(t *testing.T) {
	_, masterAddr := testutil.StartServer(t, func(c *config.Config) {
		_ = c.Set("requirepass", "adminpw", true)
	})
	m := asUser(t, masterAddr, "default", "adminpw")
	mustDo(t, m, "+OK", "ACL", "SETUSER", "repl", "on", ">replpw", "+psync", "+replconf", "+ping", "+sync")
	mustDo(t, m, "+OK", "SET", "k", "v")
	_, replicaAddr := testutil.StartServer(t, func(c *config.Config) {
		_ = c.Set("masteruser", "repl", true)
		_ = c.Set("masterauth", "replpw", true)
	})
	r := testutil.MustDial(t, replicaAddr)
	host, port, _ := strings.Cut(masterAddr, ":")
	mustDo(t, r, "+OK", "REPLICAOF", host, port)
	waitInfoField(t, r, "replication", "master_link_status:up")
	waitFor(t, "the key to replicate", func() bool { return r.DoS("GET", "k") == `"v"` })
	if got := m.DoS("CLIENT", "LIST"); !strings.Contains(got, "user=repl") {
		t.Fatalf("master CLIENT LIST = %s", got)
	}
	mustDo(t, r, `*["masteruser", "repl"]`, "CONFIG", "GET", "masteruser")
}

func TestACLMonitorAndSlowlogRedaction(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	mustDo(t, c, "+OK", "CONFIG", "SET", "slowlog-log-slower-than", "0")
	mustDo(t, c, "+OK", "ACL", "SETUSER", "z", "on", ">topsecret")
	got := c.DoS("SLOWLOG", "GET", "10")
	if strings.Contains(got, "topsecret") || !strings.Contains(got, `"(redacted)"`) {
		t.Fatalf("SLOWLOG = %s", got)
	}
}

// TestACLSortPatterns checks that SORT and SORT_RO refuse BY and GET
// patterns to a user without read access to every key (sort.c), at top
// level, in MULTI and from a script, since the patterns name keys the key
// spec does not.
func TestACLSortPatterns(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	admin := testutil.MustDial(t, addr)
	testutil.RunScript(t, admin, []testutil.Step{
		testutil.S(":2", "RPUSH", "pub:list", "1", "2"),
		testutil.S("+OK", "SET", "secret:1", "TOPSECRET"),
		testutil.S("+OK", "SET", "w_1", "2"),
		testutil.S("+OK", "ACL", "SETUSER", "eve", "on", ">pw", "~pub:*", "+sort", "+sort_ro", "+get",
			"+multi", "+exec", "+eval"),
		testutil.S("+OK", "ACL", "SETUSER", "all", "on", ">pw", "%R~*", "~pub:*", "+sort", "+sort_ro"),
	})
	const byErr = "-ERR BY option of SORT denied due to insufficient ACL permissions."
	const getErr = "-ERR GET option of SORT denied due to insufficient ACL permissions."
	eve := asUser(t, addr, "eve", "pw")
	testutil.RunScript(t, eve, []testutil.Step{
		testutil.S(getErr, "SORT", "pub:list", "BY", "nosort", "GET", "secret:*"),
		testutil.S(getErr, "SORT_RO", "pub:list", "GET", "secret:*"),
		testutil.S(getErr, "SORT_RO", "pub:list", "GET", "#"),
		testutil.S(byErr, "SORT", "pub:list", "BY", "w_*"),
		testutil.S(byErr, "SORT_RO", "pub:list", "BY", "w_*", "GET", "secret:*"),
		// A constant BY pattern does not look up keys.
		testutil.S(`*["1", "2"]`, "SORT", "pub:list", "BY", "nosort"),
		testutil.S(`*["1", "2"]`, "SORT_RO", "pub:list"),
		testutil.S("+OK", "MULTI"),
		testutil.S("+QUEUED", "SORT_RO", "pub:list", "GET", "secret:*"),
		testutil.S("*["+getErr+"]", "EXEC"),
	})
	got := eve.DoS("EVAL", "return redis.call('sort_ro', KEYS[1], 'GET', 'secret:*')", "1", "pub:list")
	if !strings.Contains(got, "GET option of SORT denied due to insufficient ACL permissions.") {
		t.Fatalf("EVAL SORT_RO GET = %s", got)
	}
	// Read access to every key through %R~* allows the patterns.
	all := asUser(t, addr, "all", "pw")
	mustDo(t, all, `*["TOPSECRET", (nil)]`, "SORT_RO", "pub:list", "GET", "secret:*")
	// The denial is a plain error, not an ACL LOG entry, as in Redis.
	mustDo(t, admin, "*[]", "ACL", "LOG")
}

// TestCommandListFilterByACLCat checks that COMMAND LIST FILTERBY ACLCAT
// filters by ACL category, subcommands included, as Redis's
// commandListWithFilter does, and PATTERN matches subcommand full names.
func TestCommandListFilterByACLCat(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	c := testutil.MustDial(t, addr)
	list := func(args ...string) []string {
		t.Helper()
		v, err := c.Do(append([]string{"COMMAND", "LIST", "FILTERBY"}, args...)...)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, e := range v.Elems {
			out = append(out, string(e.Str))
		}
		return out
	}
	has := func(names []string, n string) bool {
		for _, x := range names {
			if x == n {
				return true
			}
		}
		return false
	}
	read := list("ACLCAT", "read")
	for _, want := range []string{"get", "lrange", "sort_ro", "object|encoding"} {
		if !has(read, want) {
			t.Errorf("ACLCAT read lacks %s: %v", want, read)
		}
	}
	if has(read, "set") {
		t.Errorf("ACLCAT read has set")
	}
	dangerous := list("ACLCAT", "DANGEROUS")
	for _, want := range []string{"flushall", "keys", "config|set", "client|kill"} {
		if !has(dangerous, want) {
			t.Errorf("ACLCAT dangerous lacks %s: %v", want, dangerous)
		}
	}
	if has(dangerous, "client|id") || has(dangerous, "get") {
		t.Errorf("ACLCAT dangerous = %v", dangerous)
	}
	// keyspace is the ACL category, not the server's command group.
	if ks := list("ACLCAT", "keyspace"); !has(ks, "del") || !has(ks, "object|freq") || has(ks, "get") {
		t.Errorf("ACLCAT keyspace = %v", ks)
	}
	// An unknown category, or a name with "@", lists nothing.
	if got := list("ACLCAT", "@read"); len(got) != 0 {
		t.Errorf("ACLCAT @read = %v", got)
	}
	if got := list("ACLCAT", "nosuch"); len(got) != 0 {
		t.Errorf("ACLCAT nosuch = %v", got)
	}
	if got := list("PATTERN", "config|*"); !has(got, "config|get") || has(got, "config") {
		t.Errorf("PATTERN config|* = %v", got)
	}
}

// TestACLBlockedRecheck checks that a blocked command is checked again when
// it wakes, as Redis re-runs it through processCommand (blocked.c): a
// client whose key permission was revoked while it waited gets NOPERM and
// pops nothing; the element stays for the next waiter.
func TestACLBlockedRecheck(t *testing.T) {
	_, addr := testutil.StartServer(t, nil)
	admin := testutil.MustDial(t, addr)
	mustDo(t, admin, "+OK", "ACL", "SETUSER", "eve", "on", ">pw", "~pub:*", "+blpop")
	eve := asUser(t, addr, "eve", "pw")
	if err := eve.Send("BLPOP", "pub:q", "0"); err != nil {
		t.Fatal(err)
	}
	waitBlockedClients(t, admin, "1")
	mustDo(t, admin, "+OK", "ACL", "SETUSER", "eve", "resetkeys", "~other:*")
	mustDo(t, admin, ":1", "LPUSH", "pub:q", "secretpayload")
	got, err := eve.Read()
	if err != nil || testutil.Render(got, false) != "-NOPERM No permissions to access a key" {
		t.Fatalf("BLPOP after the revocation: %v %s", err, testutil.Render(got, false))
	}
	mustDo(t, admin, ":1", "LLEN", "pub:q")
	log := admin.DoS("ACL", "LOG", "1")
	for _, want := range []string{`"reason", "key"`, `"object", "pub:q"`, `"context", "toplevel"`} {
		if !strings.Contains(log, want) {
			t.Fatalf("ACL LOG lacks %s:\n%s", want, log)
		}
	}

	// The element goes to the next waiter that may read it.
	mustDo(t, admin, "+OK", "ACL", "SETUSER", "bob", "on", ">pw", "~pub:*", "+blpop")
	bob := asUser(t, addr, "bob", "pw")
	mustDo(t, admin, "+OK", "ACL", "SETUSER", "eve", "~pub:*")
	if err := eve.Send("BLPOP", "pub:q2", "0"); err != nil {
		t.Fatal(err)
	}
	waitBlockedClients(t, admin, "1")
	if err := bob.Send("BLPOP", "pub:q2", "0"); err != nil {
		t.Fatal(err)
	}
	waitBlockedClients(t, admin, "2")
	mustDo(t, admin, "+OK", "ACL", "SETUSER", "eve", "resetkeys")
	mustDo(t, admin, ":1", "LPUSH", "pub:q2", "v")
	if got, err := eve.Read(); err != nil || testutil.Render(got, false) != "-NOPERM No permissions to access a key" {
		t.Fatalf("eve: %v %s", err, testutil.Render(got, false))
	}
	if got, err := bob.Read(); err != nil || testutil.Render(got, false) != `*["pub:q2", "v"]` {
		t.Fatalf("bob: %v %s", err, testutil.Render(got, false))
	}
}
