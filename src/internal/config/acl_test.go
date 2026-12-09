// Tests for the ACL parameters: user lines, aclfile, acl-pubsub-default,
// acllog-max-len, masteruser and the CONFIG REWRITE of users.
package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestACLParams(t *testing.T) {
	c := Default()
	if c.ACLLogMaxLen.Load() != 128 || c.ACLPubsubAllChannels.Load() {
		t.Fatal("defaults")
	}
	if err := c.ParseArgs([]string{"--user", "app", "on", ">pw", "~*", "--user", "ro", "+get",
		"--acl-pubsub-default", "allchannels", "--acllog-max-len", "5", "--masteruser", "repl"}); err != nil {
		t.Fatal(err)
	}
	users := c.UserDirectives()
	if len(users) != 2 || strings.Join(users[0], " ") != "app on >pw ~*" || strings.Join(users[1], " ") != "ro +get" {
		t.Fatalf("UserDirectives = %q", users)
	}
	if !c.ACLPubsubAllChannels.Load() || c.ACLLogMaxLen.Load() != 5 || c.MasterUser() != "repl" {
		t.Fatal("params not applied")
	}
	if got := c.Get("acl-pubsub-default"); len(got) != 1 || got[0][1] != "allchannels" {
		t.Fatalf("CONFIG GET acl-pubsub-default = %q", got)
	}
	if err := c.Set("acl-pubsub-default", "nope", false); err == nil {
		t.Fatal("bad acl-pubsub-default accepted")
	}
	if err := c.Set("aclfile", "x.acl", false); err == nil {
		t.Fatal("aclfile changed at runtime")
	}
	if err := c.Set("masteruser", "other", false); err != nil || c.MasterUser() != "other" {
		t.Fatalf("masteruser at runtime: %v", err)
	}
	err := Default().ParseArgs([]string{"--user", "a", "on", "--user", "a", "off"})
	if err == nil || !strings.Contains(err.Error(), "Error in user declaration 'a': Duplicate user found") {
		t.Fatalf("duplicate user: %v", err)
	}
}

// TestUserDirectiveValidated checks that a user line's rules are checked
// while the config is read, as Redis's ACLAppendUserForLoading does: a bad
// rule is an error naming it only when it cannot hold a secret (a flag word,
// a command, category, key or channel rule), an unknown command is left for
// startup.
func TestUserDirectiveValidated(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--user", "a", "on", "topsecret"}, "Error in user declaration '(redacted)': Syntax error"},
		{[]string{"--user", "a", "on", "#topsecret2"}, "Error in user declaration '(redacted)': "},
		{[]string{"--user", "a", "on", "!topsecret2"}, "Error in user declaration '(redacted)': "},
		{[]string{"--user", "a", "on", "(~x >topsecret)"}, "Error in user declaration '(redacted)': "},
		{[]string{"--user", "a", "on", "(~x", ">topsecret)"}, "Error in user declaration '(redacted)': "},
		{[]string{"--user", "a", "on", "(>topsecret"}, "Error in user declaration '(redacted)': Unmatched parenthesis"},
		{[]string{"--user", "a", ">secret", "%Q~x"}, "Error in user declaration '%Q~x': "},
		{[]string{"--user", "a", "on", "<secret"}, "Error in user declaration '(redacted)': "},
		{[]string{"--user", "a", "on", "(~x", "+get"}, "Error in user declaration '(redacted)': Unmatched parenthesis"},
	} {
		err := Default().ParseArgs(tc.args)
		if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "secret") {
			t.Errorf("%q: %v, want %q", tc.args, err, tc.want)
		}
	}
	if err := Default().ParseArgs([]string{"--user", "a", "on", "+nosuchcommand", ">pw"}); err != nil {
		t.Errorf("unknown command refused while reading: %v", err)
	}
}

func TestRewriteUsers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "distcache.conf")
	if err := os.WriteFile(path, []byte("user old on\nport 6379\nuser older on\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := Default()
	c.ConfigFile = path
	c.SetUserRewriter(func() ([]string, bool) { return []string{"user a on", "user b off"}, true })
	if err := c.Rewrite(); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	if !strings.HasPrefix(string(data), "user a on\nuser b off\nport ") || strings.Contains(string(data), "older") {
		t.Fatalf("rewritten:\n%s", data)
	}
	// With an aclfile the users live there: the user lines go away.
	c.SetUserRewriter(func() ([]string, bool) { return nil, false })
	if err := c.Rewrite(); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(path); strings.Contains(string(data), "user ") {
		t.Fatalf("user lines kept:\n%s", data)
	}
}
