package acl

import (
	"strings"

	"github.com/rabbicse/distcache/src/internal/ds"
)

// Check reports whether u may run cmd, the command args invoke (already
// resolved to its subcommand), as Redis's ACLCheckAllUserCommandPerm: some
// selector must allow the command, every key it names and every channel it
// publishes or subscribes to. On a denial it returns the reason and the
// index in args of the key or channel at fault (0 for the command itself);
// across selectors it keeps the most specific reason, then the last index.
func (u *User) Check(cmd *Command, args [][]byte) (Result, int) {
	if u.open {
		return OK, 0
	}
	worst, at := DeniedCmd, 0
	// The keys are found once, for the first selector that needs them;
	// most commands name a few, which the array keeps off the heap.
	var keyBuf [4]KeyRef
	var keys []KeyRef
	keysDone := false
	for _, s := range u.selectors {
		r, idx := s.checkCommand(cmd, args)
		if r == OK && s.flags&selAllKeys == 0 && cmd.hasKeys {
			if !keysDone {
				keys = cmd.Keys(args, keyBuf[:0])
				keysDone = true
			}
			r, idx = s.checkKeys(args, keys)
		}
		if r == OK {
			r, idx = s.checkChannels(cmd, args)
		}
		if r == OK {
			return OK, 0
		}
		if r > worst || (r == worst && idx > at) {
			worst, at = r, idx
		}
	}
	return worst, at
}

// checkCommand is the command part of ACLSelectorCheckCmd: the command bit,
// or an allowed first argument.
func (s *Selector) checkCommand(cmd *Command, args [][]byte) (Result, int) {
	if s.flags&selAllCommands != 0 || cmd.NoAuth || s.bit(cmd.ID) {
		return OK, 0
	}
	allowed := s.firstArgs[cmd.ID]
	idx := 1
	if cmd.Parent != nil {
		idx = 2
	}
	if len(args) < 2 || allowed == nil || idx >= len(args) {
		return DeniedCmd, 0
	}
	for _, a := range allowed {
		if strings.EqualFold(a, string(args[idx])) {
			return OK, 0
		}
	}
	return DeniedCmd, 0
}

// checkKeys checks every key of the command against the key patterns.
func (s *Selector) checkKeys(args [][]byte, keys []KeyRef) (Result, int) {
	for _, k := range keys {
		if !s.keyAllowed(string(args[k.Pos]), keyPerms(k.Flags)) {
			return DeniedKey, k.Pos
		}
	}
	return OK, 0
}

// checkChannels checks the channels a publish or subscribe command names.
func (s *Selector) checkChannels(cmd *Command, args [][]byte) (Result, int) {
	if s.flags&selAllChannels != 0 || !cmd.hasCheckedChannels() {
		return OK, 0
	}
	sp := cmd.channels
	stop := len(args)
	if sp.count >= 0 && sp.start+sp.count < stop {
		stop = sp.start + sp.count
	}
	for i := sp.start; i < stop; i++ {
		if !channelAllowed(s.channels, string(args[i]), sp.flags&chanPattern != 0) {
			return DeniedChannel, i
		}
	}
	return OK, 0
}

// keyAllowed reports whether some key pattern granting perm matches key
// (ACLSelectorCheckKey).
func (s *Selector) keyAllowed(key string, perm uint8) bool {
	if s.flags&selAllKeys != 0 {
		return true
	}
	for _, p := range s.patterns {
		if p.Perm&perm != perm {
			continue
		}
		if ds.Match(p.Pattern, key, false) {
			return true
		}
	}
	return false
}

// channelAllowed checks a channel against channel patterns. A channel name
// (PUBLISH, SUBSCRIBE) is matched as a glob; a pattern given to PSUBSCRIBE
// must equal one of the patterns literally (ACLCheckChannelAgainstList).
func channelAllowed(patterns []string, ch string, isPattern bool) bool {
	for _, p := range patterns {
		if isPattern {
			if p == ch {
				return true
			}
		} else if ds.Match(p, ch, false) {
			return true
		}
	}
	return false
}

// ChannelAllowedByList reports whether a subscription survives a change of
// channel permissions to the patterns in list (ACLShouldKillPubsubClient
// for one subscription).
func ChannelAllowedByList(list []string, ch string, isPattern bool) bool {
	return channelAllowed(list, ch, isPattern)
}

// ErrorMessage returns the NOPERM text for a denial (getAclErrorMessage).
// verbose names the key or channel, as ACL DRYRUN does; the dispatcher
// does not, so a denial does not tell which keys exist in the rules.
func ErrorMessage(r Result, user string, cmd *Command, arg string, verbose bool) string {
	switch r {
	case DeniedCmd:
		return "User " + user + " has no permissions to run the '" + cmd.FullName + "' command"
	case DeniedKey:
		if verbose {
			return "User " + user + " has no permissions to access the '" + arg + "' key"
		}
		return "No permissions to access a key"
	case DeniedChannel:
		if verbose {
			return "User " + user + " has no permissions to access the '" + arg + "' channel"
		}
		return "No permissions to access a channel"
	}
	return ""
}

// CheckKey reports whether some selector of u grants perm on key, whatever
// the command (ACLUserCheckKeyPerm). Module commands ask it for keys their
// key positions do not name.
func (u *User) CheckKey(key string, perm uint8) bool {
	if u.open {
		return true
	}
	for _, s := range u.selectors {
		if s.flags&selAllKeys != 0 || s.keyAllowed(key, perm) {
			return true
		}
	}
	return false
}

// CheckUnrestrictedKeys reports whether u may run cmd with args and, through
// the same selector, has perm access to every key in the keyspace
// (ACLUserCheckCmdWithUnrestrictedKeyAccess). SORT asks it before it
// follows BY and GET patterns, whose keys the command's key spec does not
// name.
func (u *User) CheckUnrestrictedKeys(cmd *Command, args [][]byte, perm uint8) bool {
	if u.open {
		return true
	}
	var keyBuf [4]KeyRef
	var keys []KeyRef
	keysDone := false
	for _, s := range u.selectors {
		if !s.unrestrictedKeys(perm) {
			continue
		}
		r, _ := s.checkCommand(cmd, args)
		if r == OK && s.flags&selAllKeys == 0 && cmd.hasKeys {
			if !keysDone {
				keys = cmd.Keys(args, keyBuf[:0])
				keysDone = true
			}
			r, _ = s.checkKeys(args, keys)
		}
		if r == OK {
			r, _ = s.checkChannels(cmd, args)
		}
		if r == OK {
			return true
		}
	}
	return false
}

// unrestrictedKeys reports whether the selector grants perm on every key:
// allkeys, or a "*" pattern with that access
// (ACLSelectorHasUnrestrictedKeyAccess).
func (s *Selector) unrestrictedKeys(perm uint8) bool {
	if s.flags&selAllKeys != 0 {
		return true
	}
	for _, p := range s.patterns {
		if p.Perm&perm == perm && p.Pattern == "*" {
			return true
		}
	}
	return false
}
