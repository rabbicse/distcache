package acl

import (
	"fmt"
	"strings"
)

// User flags (Redis's USER_FLAG_*), in the order ACL LIST shows them.
const (
	flagOn uint8 = 1 << iota
	flagOff
	flagNoPass
	flagSkipSanitize
	flagSanitize
)

// userFlagNames lists the user flags in Redis's display order.
var userFlagNames = []struct {
	name string
	bit  uint8
}{{"on", flagOn}, {"off", flagOff}, {"nopass", flagNoPass},
	{"skip-sanitize-payload", flagSkipSanitize}, {"sanitize-payload", flagSanitize}}

// Env is what rules need besides the user: the command table, and whether
// acl-pubsub-default is allchannels (new users and selectors then start
// with access to every channel).
type Env struct {
	Table       *Table
	AllChannels bool
}

// User is an ACL user. A User is immutable once published: change one by
// cloning it, applying rules to the clone and publishing that.
type User struct {
	name      string
	flags     uint8
	passwords []string
	// selectors[0] is the root selector.
	selectors []*Selector
	// open caches that the root selector allows every command, key and
	// channel, so checks for such a user cost one branch.
	open  bool
	descr string
}

// NewUser returns a user as ACL SETUSER creates it: off, no passwords and
// no permissions (channels per acl-pubsub-default).
func NewUser(env Env, name string) *User {
	u := &User{name: name, flags: flagOff | flagSanitize}
	u.selectors = []*Selector{newSelector(env.Table, selRoot, env.AllChannels)}
	u.freeze()
	return u
}

// NewDefaultUser returns the built-in default user: on, nopass, all
// commands, keys and channels.
func NewDefaultUser(env Env) *User {
	u := NewUser(env, "default").Clone()
	for _, op := range []string{"+@all", "~*", "&*", "on", "nopass"} {
		_ = u.apply(env, op)
	}
	u.freeze()
	return u
}

// Clone returns an unpublished copy that rules may change.
func (u *User) Clone() *User {
	c := &User{name: u.name, flags: u.flags, passwords: append([]string(nil), u.passwords...)}
	c.selectors = make([]*Selector, len(u.selectors))
	for i, s := range u.selectors {
		c.selectors[i] = s.clone()
	}
	return c
}

// Rename returns a copy of u under another name.
func (u *User) Rename(name string) *User {
	c := u.Clone()
	c.name = name
	c.freeze()
	return c
}

// freeze computes the cached fields once the rules are applied.
func (u *User) freeze() {
	r := u.selectors[0]
	u.open = r.flags&(selAllCommands|selAllKeys|selAllChannels) == selAllCommands|selAllKeys|selAllChannels
	u.descr = u.describe()
}

// Name returns the username.
func (u *User) Name() string { return u.name }

// Enabled reports whether the user is on.
func (u *User) Enabled() bool { return u.flags&flagOn != 0 }

// NoPass reports whether any password authenticates the user.
func (u *User) NoPass() bool { return u.flags&flagNoPass != 0 }

// Unrestricted reports whether the root selector allows every command, key
// and channel, so no check can deny this user anything.
func (u *User) Unrestricted() bool { return u.open }

// Flags returns the user flags in Redis's order (ACL GETUSER flags).
func (u *User) Flags() []string {
	var out []string
	for _, f := range userFlagNames {
		if u.flags&f.bit != 0 {
			out = append(out, f.name)
		}
	}
	return out
}

// Passwords returns the password hashes.
func (u *User) Passwords() []string { return append([]string(nil), u.passwords...) }

// CheckPassword reports whether pass authenticates the user: the user is on
// and either nopass or pass hashes to one of its passwords. Every stored hash
// is compared in constant time, so the reply time does not depend on which
// one matched or how much of it.
func (u *User) CheckPassword(pass string) bool {
	if u.flags&flagOff != 0 {
		return false
	}
	if u.flags&flagNoPass != 0 {
		return true
	}
	h := HashPassword(pass)
	ok := false
	for _, p := range u.passwords {
		if equalHash(h, p) {
			ok = true
		}
	}
	return ok
}

// ApplyRules returns a copy of u with rules applied, or an error naming the
// first rule that failed in Redis's words, in which case nothing changes.
// Selector rules split over several arguments are merged first.
func (u *User) ApplyRules(env Env, rules []string) (*User, error) {
	merged, bad := MergeSelectorArgs(rules)
	if bad >= 0 {
		return nil, fmt.Errorf("Unmatched parenthesis in acl selector starting at '%s'.", rules[bad])
	}
	c := u.Clone()
	for _, r := range merged {
		if err := c.apply(env, r); err != nil {
			return nil, fmt.Errorf("Error in ACL SETUSER modifier '%s': %v", r, err)
		}
	}
	c.freeze()
	return c, nil
}

// apply runs one user rule (ACLSetUser).
func (u *User) apply(env Env, op string) error {
	switch {
	case op == "":
	case strings.EqualFold(op, "on"):
		u.flags |= flagOn
		u.flags &^= flagOff
	case strings.EqualFold(op, "off"):
		u.flags |= flagOff
		u.flags &^= flagOn
	case strings.EqualFold(op, "skip-sanitize-payload"):
		u.flags |= flagSkipSanitize
		u.flags &^= flagSanitize
	case strings.EqualFold(op, "sanitize-payload"):
		u.flags |= flagSanitize
		u.flags &^= flagSkipSanitize
	case strings.EqualFold(op, "nopass"):
		u.flags |= flagNoPass
		u.passwords = nil
	case strings.EqualFold(op, "resetpass"):
		u.flags &^= flagNoPass
		u.passwords = nil
	case op[0] == '>' || op[0] == '#':
		h := op[1:]
		if op[0] == '>' {
			h = HashPassword(op[1:])
		} else if !validHash(h) {
			return ErrBadHash
		}
		found := false
		for _, p := range u.passwords {
			if p == h {
				found = true
			}
		}
		if !found {
			u.passwords = append(u.passwords, h)
		}
		u.flags &^= flagNoPass
	case op[0] == '<' || op[0] == '!':
		h := op[1:]
		if op[0] == '<' {
			h = HashPassword(op[1:])
		} else if !validHash(h) {
			return ErrBadHash
		}
		for i, p := range u.passwords {
			if p == h {
				u.passwords = append(u.passwords[:i:i], u.passwords[i+1:]...)
				return nil
			}
		}
		return ErrNoSuchPassword
	case op[0] == '(' && op[len(op)-1] == ')':
		s, err := newSelectorFromOps(env.Table, op, env.AllChannels)
		if err != nil {
			return err
		}
		u.selectors = append(u.selectors, s)
	case strings.EqualFold(op, "clearselectors"):
		u.selectors = u.selectors[:1]
	case strings.EqualFold(op, "reset"):
		for _, r := range []string{"resetpass", "resetkeys", "resetchannels"} {
			_ = u.apply(env, r)
		}
		if env.AllChannels {
			_ = u.apply(env, "allchannels")
		}
		for _, r := range []string{"off", "sanitize-payload", "clearselectors", "-@all"} {
			_ = u.apply(env, r)
		}
	default:
		return u.selectors[0].apply(env.Table, op)
	}
	return nil
}

// MergeSelectorArgs joins selector rules split over several arguments, such
// as "(~key" "+get)", into one "(~key +get)" (ACLMergeSelectorArguments). It
// returns the merged rules, and the index of the argument opening an
// unterminated selector, or -1.
func MergeSelectorArgs(args []string) ([]string, int) {
	out := make([]string, 0, len(args))
	open := -1
	var sel strings.Builder
	for i, op := range args {
		if open == -1 && len(op) > 0 && op[0] == '(' && op[len(op)-1] != ')' {
			sel.Reset()
			sel.WriteString(op)
			open = i
			continue
		}
		if open != -1 {
			sel.WriteByte(' ')
			sel.WriteString(op)
			if len(op) > 0 && op[len(op)-1] == ')' {
				open = -1
				out = append(out, sel.String())
			}
			continue
		}
		out = append(out, op)
	}
	if open != -1 {
		return nil, open
	}
	return out, -1
}

// describe renders the user as ACL LIST shows it after "user <name> "
// (ACLDescribeUser).
func (u *User) describe() string {
	var b strings.Builder
	for _, f := range userFlagNames {
		if u.flags&f.bit != 0 {
			b.WriteString(f.name)
			b.WriteByte(' ')
		}
	}
	for _, p := range u.passwords {
		b.WriteString("#" + p + " ")
	}
	for i, s := range u.selectors {
		if i == 0 {
			b.WriteString(s.describe())
		} else {
			b.WriteString(" (" + s.describe() + ")")
		}
	}
	return b.String()
}

// Describe returns the ACL LIST line of the user, without the leading
// "user <name> ".
func (u *User) Describe() string { return u.descr }

// SelectorInfo is one selector as ACL GETUSER shows it.
type SelectorInfo struct {
	Commands, Keys, Channels string
}

// Selectors returns the root selector and then the others, for ACL GETUSER.
func (u *User) Selectors() []SelectorInfo {
	out := make([]SelectorInfo, len(u.selectors))
	for i, s := range u.selectors {
		out[i] = SelectorInfo{Commands: s.describeCommands(), Keys: s.describeKeys(), Channels: s.describeChannels()}
	}
	return out
}

// AllChannelsAllowed reports whether some selector allows every channel.
func (u *User) allChannelsAllowed() bool {
	for _, s := range u.selectors {
		if s.flags&selAllChannels != 0 {
			return true
		}
	}
	return false
}

// channelList returns the channel patterns of every selector.
func (u *User) channelList() []string {
	var out []string
	for _, s := range u.selectors {
		out = append(out, s.channels...)
	}
	return out
}

// ChannelsRevoked reports whether next can no longer access some channel
// patterns that prev could, so subscribers must be checked; it returns the
// patterns next allows (Redis's getUpcomingChannelList), or nil with false
// when next allows at least everything prev did.
func ChannelsRevoked(next, prev *User) ([]string, bool) {
	if next.allChannelsAllowed() {
		return nil, false
	}
	upcoming := next.channelList()
	have := make(map[string]bool, len(upcoming))
	for _, c := range upcoming {
		have[c] = true
	}
	for _, s := range prev.selectors {
		if s.flags&selAllChannels != 0 {
			return upcoming, true
		}
		for _, c := range s.channels {
			if !have[c] {
				return upcoming, true
			}
		}
	}
	return nil, false
}
