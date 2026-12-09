// The ACL command (Redis 8.4 aclCommand): users, rules, the ACL log and the
// aclfile.

package server

import (
	"crypto/rand"
	"encoding/hex"
	"strconv"
	"strings"
	"time"

	"github.com/rabbicse/distcache/src/internal/acl"
)

// aclHelp is ACL HELP's text, as Redis 8.4 gives it.
var aclHelp = []string{
	"CAT [<category>]",
	"    List all commands that belong to <category>, or all command categories",
	"    when no category is specified.",
	"DELUSER <username> [<username> ...]",
	"    Delete a list of users.",
	"DRYRUN <username> <command> [<arg> ...]",
	"    Returns whether the user can execute the given command without executing the command.",
	"GETUSER <username>",
	"    Get the user's details.",
	"GENPASS [<bits>]",
	"    Generate a secure 256-bit user password. The optional `bits` argument can",
	"    be used to specify a different size.",
	"LIST",
	"    Show users details in config file format.",
	"LOAD",
	"    Reload users from the ACL file.",
	"LOG [<count> | RESET]",
	"    Show the ACL log entries.",
	"SAVE",
	"    Save the current config to the ACL file.",
	"SETUSER <username> <attribute> [<attribute> ...]",
	"    Create or modify a user with the specified attributes.",
	"USERS",
	"    List all the registered usernames.",
	"WHOAMI",
	"    Return the current connection username.",
}

// errNoACLFile is ACL LOAD and SAVE's reply without an aclfile.
const errNoACLFile = "ERR This Redis instance is not configured to use an ACL file. You may want to specify users " +
	"via the ACL SETUSER command and then issue a CONFIG REWRITE (assuming you have a Redis configuration file " +
	"set) in order to store users in the Redis configuration."

// genpassMaxBits is the largest ACL GENPASS size.
const genpassMaxBits = 4096

// cmdACL implements ACL and its subcommands. Unknown subcommands and wrong
// subcommand arities are refused first, as Redis's dispatcher does for
// container commands.
func cmdACL(c *Ctx) {
	sub := strings.ToLower(c.Arg(1))
	ac := c.Cmd.acl.Subs[sub]
	if ac == nil {
		c.UnknownSub()
		return
	}
	if ac.Arity > 0 && len(c.Args) != ac.Arity || ac.Arity < 0 && len(c.Args) < -ac.Arity {
		c.WrongSubArgs()
		return
	}
	s := c.server
	switch sub {
	case "setuser":
		aclSetUser(c)
	case "deluser":
		aclDelUser(c)
	case "getuser":
		aclGetUser(c)
	case "list", "users":
		s.acl.mu.RLock()
		users := s.aclUsersLocked()
		s.acl.mu.RUnlock()
		c.W.WriteArrayLen(len(users))
		for _, u := range users {
			if sub == "users" {
				c.W.WriteBulkString(u.Name())
			} else {
				c.W.WriteBulkString("user " + u.Name() + " " + u.Describe())
			}
		}
	case "whoami":
		c.W.WriteBulkString(c.client.userName())
	case "load":
		if s.cfg.ACLFile() == "" {
			c.Err(errNoACLFile)
			return
		}
		s.configSetMu.Lock()
		s.acl.mu.Lock()
		errs := s.aclLoadFileLocked(c.client)
		if errs == "" {
			s.warnNoPassUsersLocked(nil)
		}
		s.aclUnlock()
		s.configSetMu.Unlock()
		if errs != "" {
			c.Err("ERR " + errs)
			return
		}
		c.W.WriteOK()
	case "save":
		if s.cfg.ACLFile() == "" {
			c.Err(errNoACLFile)
			return
		}
		if err := s.aclSaveFile(); err != nil {
			s.log.Warn("Saving ACL file: " + err.Error())
			c.Err("ERR There was an error trying to save the ACLs. Please check the server logs for more information")
			return
		}
		c.W.WriteOK()
	case "cat":
		aclCat(c)
	case "genpass":
		if len(c.Args) > 3 {
			aclSyntaxErr(c)
			return
		}
		bits := int64(256)
		if len(c.Args) == 3 {
			n, ok := c.Int(2)
			if !ok {
				return
			}
			bits = n
		}
		if bits <= 0 || bits > genpassMaxBits {
			c.Err("ERR ACL GENPASS argument must be the number of bits for the output password, a positive number up to " +
				strconv.Itoa(genpassMaxBits))
			return
		}
		var b [genpassMaxBits / 8]byte
		_, _ = rand.Read(b[:]) // crypto/rand never fails on supported systems
		c.W.WriteBulkString(hex.EncodeToString(b[:])[:(bits+3)/4])
	case "log":
		aclLogCmd(c)
	case "dryrun":
		aclDryRun(c)
	case "help":
		if len(c.Args) != 2 {
			aclSyntaxErr(c)
			return
		}
		c.writeHelp("ACL", aclHelp)
	}
}

// aclSyntaxErr is Redis's addReplySubcommandSyntaxError.
func aclSyntaxErr(c *Ctx) {
	c.Err("ERR unknown subcommand or wrong number of arguments for '" + truncate(c.Arg(1), 128) + "'. Try ACL HELP.")
}

// aclHandle returns the registry entry of a user, or nil.
func (s *Server) aclHandle(name string) *aclHandle {
	s.acl.mu.RLock()
	defer s.acl.mu.RUnlock()
	return s.acl.users[name]
}

// aclSetUser is ACL SETUSER: all rules apply or none (ACLStringSetUser).
// A change that leaves the default user on without a password while the
// server is reachable from other hosts and allow-no-auth is off is refused.
func aclSetUser(c *Ctx) {
	s := c.server
	name := c.Arg(2)
	if acl.HasSpaces(name) {
		c.Err("ERR Usernames can't contain spaces or null characters")
		return
	}
	rules := argStrings(c.Args[3:])
	s.configSetMu.Lock()
	defer s.configSetMu.Unlock()
	s.acl.mu.Lock()
	defer s.aclUnlock()
	env := s.aclEnv()
	base := acl.NewUser(env, name)
	if h := s.acl.users[name]; h != nil {
		base = h.user.Load()
	}
	nu, err := base.ApplyRules(env, rules)
	if err != nil {
		c.Err("ERR " + err.Error())
		return
	}
	if name == "default" && nu.Enabled() && nu.NoPass() && s.wouldOpen(func(v *authView) { v.hasPassword = false }) {
		c.Err(errACLOpen)
		return
	}
	s.aclSetLocked(name, nu, c.client)
	s.warnNoPassUsersLocked([]string{name})
	c.W.WriteOK()
}

// aclDelUser is ACL DELUSER: it removes the users and closes their
// connections (ACLFreeUserAndKillClients).
func aclDelUser(c *Ctx) {
	s := c.server
	for _, a := range c.Args[2:] {
		if string(a) == "default" {
			c.Err("ERR The 'default' user cannot be removed")
			return
		}
	}
	s.acl.mu.Lock()
	defer s.aclUnlock()
	deleted := map[*aclHandle]bool{}
	for _, a := range c.Args[2:] {
		if h := s.acl.users[string(a)]; h != nil {
			delete(s.acl.users, string(a))
			delete(s.acl.derived, string(a))
			deleted[h] = true
		}
	}
	if len(deleted) > 0 {
		var victims []*Client
		s.forEachClient(func(o *Client) {
			if deleted[o.userRef.Load()] {
				victims = append(victims, o)
			}
		})
		for _, o := range victims {
			s.revokeClient(o, c.client)
		}
	}
	c.W.WriteInt(int64(len(deleted)))
}

// aclGetUser is ACL GETUSER: flags, passwords, the root selector's
// commands, keys and channels, then the other selectors.
func aclGetUser(c *Ctx) {
	h := c.server.aclHandle(c.Arg(2))
	if h == nil {
		c.W.WriteNull()
		return
	}
	u := h.user.Load()
	sels := u.Selectors()
	w := c.W
	w.WriteMapLen(6)
	w.WriteBulkString("flags")
	flags := u.Flags()
	w.WriteSetLen(len(flags))
	for _, f := range flags {
		w.WriteBulkString(f)
	}
	w.WriteBulkString("passwords")
	w.WriteStrings(u.Passwords())
	writeSelector := func(si acl.SelectorInfo) {
		w.WriteBulkString("commands")
		w.WriteBulkString(si.Commands)
		w.WriteBulkString("keys")
		w.WriteBulkString(si.Keys)
		w.WriteBulkString("channels")
		w.WriteBulkString(si.Channels)
	}
	writeSelector(sels[0])
	w.WriteBulkString("selectors")
	w.WriteArrayLen(len(sels) - 1)
	for _, si := range sels[1:] {
		w.WriteMapLen(3)
		writeSelector(si)
	}
}

// aclCat is ACL CAT [category]: the categories, or the commands and
// subcommands in one.
func aclCat(c *Ctx) {
	if len(c.Args) == 2 {
		c.W.WriteArrayLen(len(acl.Categories))
		for _, cat := range acl.Categories {
			c.W.WriteBulkString(cat.Name)
		}
		return
	}
	if len(c.Args) != 3 {
		aclSyntaxErr(c)
		return
	}
	bit := acl.CategoryByName(c.Arg(2))
	if bit == 0 {
		c.Err("ERR Unknown category '" + truncate(c.Arg(2), 128) + "'")
		return
	}
	var names []string
	for _, cmd := range c.server.acl.table.All() {
		if cmd.Categories&bit != 0 {
			names = append(names, cmd.FullName)
		}
	}
	c.W.WriteStrings(names)
}

// aclLogCmd is ACL LOG [count | RESET].
func aclLogCmd(c *Ctx) {
	if len(c.Args) > 3 {
		aclSyntaxErr(c)
		return
	}
	s := c.server
	count := int64(10)
	if len(c.Args) == 3 {
		if c.Is(2, "reset") {
			s.acl.log.Reset()
			c.W.WriteOK()
			return
		}
		n, ok := c.Int(2)
		if !ok {
			return
		}
		count = max(n, 0)
	}
	entries := s.acl.log.Entries(int(min(count, int64(^uint(0)>>1))))
	now := time.Now().UnixMilli()
	w := c.W
	w.WriteArrayLen(len(entries))
	for _, e := range entries {
		w.WriteMapLen(10)
		w.WriteBulkString("count")
		w.WriteInt(e.Count)
		w.WriteBulkString("reason")
		w.WriteBulkString(e.ReasonName())
		w.WriteBulkString("context")
		w.WriteBulkString(e.ContextName())
		w.WriteBulkString("object")
		w.WriteBulkString(e.Object)
		w.WriteBulkString("username")
		w.WriteBulkString(e.Username)
		w.WriteBulkString("age-seconds")
		w.WriteDouble(float64(now-e.Updated) / 1000)
		w.WriteBulkString("client-info")
		w.WriteBulkString(e.ClientInfo)
		w.WriteBulkString("entry-id")
		w.WriteInt(e.ID)
		w.WriteBulkString("timestamp-created")
		w.WriteInt(e.Created)
		w.WriteBulkString("timestamp-last-updated")
		w.WriteInt(e.Updated)
	}
}

// aclDryRun is ACL DRYRUN user command [arg ...]: +OK, or the reason the
// user may not run it as a bulk string naming the key or channel.
func aclDryRun(c *Ctx) {
	s := c.server
	h := s.aclHandle(c.Arg(2))
	if h == nil {
		c.Err("ERR User '" + c.Arg(2) + "' not found")
		return
	}
	args := c.Args[3:]
	cmd := s.lookupCommand(args[0])
	var ac *acl.Command
	if cmd != nil {
		ac = cmd.acl.Resolve(args)
	}
	if ac == nil {
		c.Err("ERR Command '" + c.Arg(3) + "' not found")
		return
	}
	if ac.Arity > 0 && ac.Arity != len(args) || len(args) < -ac.Arity {
		c.Err("ERR wrong number of arguments for '" + ac.FullName + "' command")
		return
	}
	u := h.user.Load()
	if r, idx := u.Check(ac, args); r != acl.OK {
		c.W.WriteBulkString(acl.ErrorMessage(r, u.Name(), ac, string(args[idx]), true))
		return
	}
	c.W.WriteOK()
}
