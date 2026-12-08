// ACL configuration: user directives, aclfile, acl-pubsub-default,
// acllog-max-len and masteruser.

package config

import (
	"errors"
	"math"
	"strings"

	"github.com/rabbicse/distcache/src/internal/acl"
)

// registerACLParams registers the ACL parameters. "user" is not a CONFIG
// parameter (CONFIG GET and SET do not know it); applyDirective collects it.
func (c *Config) registerACLParams() {
	c.ACLLogMaxLen.Store(128)
	c.strParam("aclfile", false, &c.aclFile)
	c.intParam("acllog-max-len", &c.ACLLogMaxLen, 0, math.MaxInt64)
	c.add("acl-pubsub-default", true, func(c *Config) string {
		if c.ACLPubsubAllChannels.Load() {
			return "allchannels"
		}
		return "resetchannels"
	}, func(c *Config, v string) error {
		switch strings.ToLower(v) {
		case "allchannels":
			c.ACLPubsubAllChannels.Store(true)
		case "resetchannels":
			c.ACLPubsubAllChannels.Store(false)
		default:
			return errors.New("argument(s) must be one of the following: allchannels, resetchannels")
		}
		return nil
	})
	c.strParam("masteruser", true, &c.masterUser)
}

// addUserDirective records a "user <name> <rules...>" line. A user may be
// declared only once, and its rules are checked here, as Redis's
// ACLAppendUserForLoading does; command names are not known yet, so a rule
// naming an unknown command is left for the server to report when it loads
// the users. The error names the rule at fault (Redis prints an argument
// picked by the merged-rule index instead), with a password redacted.
func (c *Config) addUserDirective(args []string) error {
	if len(args) < 2 {
		return errors.New("wrong number of arguments")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, u := range c.users {
		if u[0] == args[1] {
			return errors.New("Error in user declaration '" + args[1] +
				"': Duplicate user found. A user can only be defined once in config files")
		}
	}
	if rule, err := acl.ValidateRules(acl.Env{Table: acl.NewTable()}, args[2:]); err != nil {
		if strings.HasPrefix(rule, ">") || strings.HasPrefix(rule, "<") {
			rule = "(redacted)"
		}
		return errors.New("Error in user declaration '" + rule + "': " + err.Error())
	}
	c.users = append(c.users, append([]string(nil), args[1:]...))
	return nil
}

// UserDirectives returns the "user" lines of the configuration, each as the
// username followed by its rules.
func (c *Config) UserDirectives() [][]string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([][]string, len(c.users))
	for i, u := range c.users {
		out[i] = append([]string(nil), u...)
	}
	return out
}

// ACLFile returns aclfile: the file ACL LOAD and ACL SAVE use, "" for none.
func (c *Config) ACLFile() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.aclFile
}

// MasterUser returns masteruser: the user a replica authenticates as.
func (c *Config) MasterUser() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.masterUser
}

// Username returns DISTCACHE_USERNAME when it names a user other than
// default: the server then gives that user the configured password and full
// access, and turns the password-less default user off.
func (c *Config) Username() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.username
}

// rewriteUsers sets lines["user"] for CONFIG REWRITE: every user line, or ""
// (drop the file's user lines) when an aclfile holds the users, as Redis's
// rewriteConfigUserOption does. It reports whether "user" is managed.
func (c *Config) rewriteUsers(lines map[string]string) bool {
	c.mu.RLock()
	fn := c.userRewriter
	c.mu.RUnlock()
	if fn == nil {
		return false
	}
	users, manage := fn()
	if !manage {
		lines["user"] = ""
		return true
	}
	lines["user"] = strings.Join(users, "\n")
	return true
}

// SetUserRewriter sets how CONFIG REWRITE writes users: fn returns the
// "user ..." lines, and manage false when the lines must be left out (an
// aclfile holds the users). The server sets it once at startup.
func (c *Config) SetUserRewriter(fn func() (lines []string, manage bool)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.userRewriter = fn
}
